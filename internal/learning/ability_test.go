package learning_test

import (
	"bytes"
	"math"
	"slices"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	learnermodel "github.com/altnovatrail/learner-model"
	v1 "github.com/altnovatrail/spec/contracts/novatrail/api/v1"
	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/protobuf/proto"

	"github.com/altnovatrail/api/internal/config"
	"github.com/altnovatrail/api/internal/learning"
	"github.com/altnovatrail/api/internal/packages/packagestest"
	"github.com/altnovatrail/api/internal/rpc"
)

// abilityProfile is the profile of abilities of the profile, by the action, in
// the time zone.
func (w *world) abilityProfile(l learner, profile string, action v1.Action, zone string) (*v1.GetAbilityProfileResponse, error) {
	return w.progress.GetAbilityProfile(l.ctx, &v1.GetAbilityProfileRequest{ProfileId: profile, Action: action, TimeZone: zone})
}

// abilitiesOf is the profile's abilities by the learner's action in UTC, by
// "area module".
func (w *world) abilitiesOf(t *testing.T, l learner, profile string) map[string]*v1.ModuleAbility {
	t.Helper()
	got, err := w.abilityProfile(l, profile, v1.Action_ACTION_LEARNING, "UTC")
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]*v1.ModuleAbility{}
	for _, a := range got.GetAbilities() {
		out[a.GetArea()+" "+a.GetModuleId()] = a
	}
	return out
}

// twoAreas is the module choices with comparing in the area logic, and adding
// in numbers, its subject's fallback; the trap first-seen is of both skills.
func twoAreas(path string, data []byte) []byte {
	switch path {
	case "skill-graph.yaml":
		data = bytes.Replace(data, []byte("    teaches: [core.multiplication-table]\n"),
			[]byte("    teaches: [core.multiplication-table]\n    area: logic\n"), 1)
	case "traps.yaml":
		data = bytes.Replace(data, []byte("    skills: [comparing]\n"), []byte("    skills: [comparing, adding]\n"), 1)
	}
	return data
}

// retiring is an edit for OwnEdited: the module of twoAreas at a major version
// that renames the skill adding summing and retires it.
func retiring(path string, data []byte) []byte {
	data = bytes.ReplaceAll(twoAreas(path, data), []byte("adding"), []byte("summing"))
	if path == "skill-graph.yaml" {
		data = append(data, "retired_skills:\n  adding:\n    replaced_by: [summing]\n"...)
	}
	return data
}

// areasWorld is the world of the module choices with two areas, current.
func areasWorld(t *testing.T) *world {
	t.Helper()
	pkg := packagestest.OwnEdited(t, "choices", "1.0.0", twoAreas)
	if pkg.View.SkillAreas["comparing"] != "logic" || pkg.View.SkillAreas["adding"] != "numbers" {
		t.Fatalf("the areas of the module = %v, want comparing in logic and adding in numbers", pkg.View.SkillAreas)
	}
	set := packagestest.Set(t, packagestest.Entry{Pkg: pkg, Release: "v0.2.0"})
	w := worldOn(t, set, gate(t, "", config.RungFull), nil)
	w.current, w.connected = pkg, []string{module}
	return w
}

// level is the levels of the skills of the module, by full ID, that read
// gives a level, weighed by their evidence, as the contract counts an
// ability's: the level and the ends of its band, and whether any skill has
// one.
func level(read learnermodel.Readout, skills ...string) (level, low, high int32, ok bool) {
	var sum, lo, hi, weight float64
	for _, m := range read.Modules {
		for _, sk := range m.Skills {
			lv, has := read.SkillLevel(module, sk.Skill)
			if !slices.Contains(skills, sk.Skill) || !has || sk.EvidenceCount == 0 {
				continue
			}
			w := float64(sk.EvidenceCount)
			sum, lo, hi, weight = sum+w*lv.Chance, lo+w*lv.Low, hi+w*lv.High, weight+w
		}
	}
	if weight == 0 {
		return 0, 0, 0, false
	}
	round := func(x float64) int32 { return int32(math.Floor(100*x/weight + 0.5)) }
	return round(sum), round(lo), round(hi), true
}

// The levels of an ability, comparing and adding.
const (
	comparing = module + "/skill/comparing"
	adding    = module + "/skill/adding"
)

// A profile has an ability for each area of a skill with a verdict in each
// module of the map, by the area's code: none with a level before its
// practice. Then each counts the tasks where a skill of its area is primary,
// those right at the first try and those that needed a hint; its level is
// learner-model's level of its skill, with the band of uncertainty around it;
// the hardest skill is the one with more than half its tasks missed, with the
// trap found in them, and the strongest a skill of three tasks that is not the
// hardest. The learner and the adult see the same.
func TestTheAbilityProfileIsEachAreaInEachModule(t *testing.T) {
	t.Parallel()

	w := areasWorld(t)
	l := w.learner(t)
	now := time.Now().UTC().Truncate(time.Second)
	w.clock.set(now)
	before := w.abilitiesOf(t, l, l.child)
	got, err := w.abilityProfile(l, l.child, v1.Action_ACTION_LEARNING, "UTC")
	if err != nil {
		t.Fatal(err)
	}
	var keys []string
	for _, a := range got.GetAbilities() {
		keys = append(keys, a.GetArea()+" "+a.GetModuleId())
	}
	if !slices.Equal(keys, []string{"logic " + module, "numbers " + module}) {
		t.Fatalf("the abilities = %v, want logic and numbers of the module", keys)
	}
	for key, a := range before {
		if a.GetSkillCount() != 1 || a.GetTaskCount() != 0 || a.Level != nil || a.LevelLow != nil || a.LevelHigh != nil ||
			a.GetPackageDigest() != string(w.current.Digest) || a.GetStrongestSkill() != "" || a.GetHardestSkill() != "" {
			t.Errorf("%s before practice = %v, want one skill, no task and no level", key, a)
		}
	}

	for range 4 {
		w.compare(t, l, l.child)
	}
	for range 3 {
		w.solve(t, l, l.child, "five")
	}
	w.solve(t, l, l.child)
	abilities := w.abilitiesOf(t, l, l.child)
	logic, numbers := abilities["logic "+module], abilities["numbers "+module]
	if logic.GetTaskCount() != 4 || logic.GetFirstTryTasks() != 4 || logic.GetHintedTasks() != 0 {
		t.Errorf("logic's tasks = %v, want the four comparisons right at the first try", logic)
	}
	if numbers.GetTaskCount() != 4 || numbers.GetFirstTryTasks() != 1 || numbers.GetHintedTasks() != 3 {
		t.Errorf("numbers' tasks = %v, want four, three after a wrong answer", numbers)
	}
	read, err := w.service.ReadModel(t.Context(), w.pool, l.child, now, []string{module}, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		a     *v1.ModuleAbility
		skill string
	}{{logic, comparing}, {numbers, adding}} {
		want, low, high, ok := level(read, c.skill)
		if !ok || c.a.Level == nil || c.a.GetLevel() != want || c.a.GetLevelLow() != low || c.a.GetLevelHigh() != high {
			t.Errorf("%s's level = %v [%v, %v], want %d [%d, %d] of learner-model", c.a.GetArea(), c.a.Level, c.a.LevelLow,
				c.a.LevelHigh, want, low, high)
		}
		if !(low <= want && want <= high) || low == high {
			t.Errorf("%s's band of uncertainty = [%d, %d] around %d", c.a.GetArea(), low, high, want)
		}
		if c.a.WindowStartLevel != nil || c.a.GetWindowStartTaskCount() != 0 {
			t.Errorf("%s of a profile created today has the start of the window %v, %d tasks", c.a.GetArea(),
				c.a.WindowStartLevel, c.a.GetWindowStartTaskCount())
		}
	}
	if logic.GetStrongestSkill() != comparing || logic.GetStrongestLevel() != logic.GetLevel() || logic.GetHardestSkill() != "" {
		t.Errorf("logic's strongest and hardest = %q %d, %q; want comparing at its level and none", logic.GetStrongestSkill(),
			logic.GetStrongestLevel(), logic.GetHardestSkill())
	}
	if numbers.GetHardestSkill() != adding || numbers.GetHardestMissed() != 3 || numbers.GetStrongestSkill() != "" ||
		numbers.GetStrongestLevel() != 0 {
		t.Errorf("numbers' hardest and strongest = %q %d, %q; want adding missed three times, and none the strongest",
			numbers.GetHardestSkill(), numbers.GetHardestMissed(), numbers.GetStrongestSkill())
	}
	if trap := numbers.GetHardestTrap(); trap.GetTrap() != module+"/trap/first-seen" ||
		trap.GetDescription() != "Chose the first number seen, not the greater one." {
		t.Errorf("the trap of the hardest = %v, want first-seen with its description", trap)
	}
	if logic.GetHardestTrap() != nil {
		t.Errorf("logic's trap = %v, with no hardest skill", logic.GetHardestTrap())
	}
	mastered := map[string]bool{}
	for _, m := range read.Modules {
		for _, sk := range m.Skills {
			mastered[sk.Skill] = sk.Mastered
		}
	}
	if logic.GetMasteredSkills() != map[bool]int32{true: 1}[mastered[comparing]] ||
		numbers.GetMasteredSkills() != map[bool]int32{true: 1}[mastered[adding]] {
		t.Errorf("the skills mastered = %d and %d, want those learner-model reads mastered: %v", logic.GetMasteredSkills(),
			numbers.GetMasteredSkills(), mastered)
	}
	learnerAnswer, err := w.abilityProfile(l, l.child, v1.Action_ACTION_LEARNING, "UTC")
	if err != nil {
		t.Fatal(err)
	}
	adult, err := w.abilityProfile(l, l.child, v1.Action_ACTION_ADULT, "Asia/Tokyo")
	if err != nil || !proto.Equal(adult, learnerAnswer) {
		t.Errorf("the adult's profile = %v, %v; want the learner's %v", adult, err, learnerAnswer)
	}
}

// An area's level is the mean of its skills' with evidence, each weighed by
// its evidence; the skills mastered and all count each skill of the area.
func TestAnAbilityLevelWeighsItsSkillsByTheirEvidence(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	l := w.learner(t)
	now := time.Now().UTC().Truncate(time.Second)
	w.clock.set(now)
	for range 3 {
		w.compare(t, l, l.child)
	}
	w.solve(t, l, l.child, "five")
	got, err := w.abilityProfile(l, l.child, v1.Action_ACTION_LEARNING, "UTC")
	if err != nil {
		t.Fatal(err)
	}
	if len(got.GetAbilities()) != 1 || got.GetAbilities()[0].GetArea() != "numbers" {
		t.Fatalf("the abilities = %v, want numbers alone", got.GetAbilities())
	}
	numbers := got.GetAbilities()[0]
	read, err := w.service.ReadModel(t.Context(), w.pool, l.child, now, []string{module}, false)
	if err != nil {
		t.Fatal(err)
	}
	want, low, high, _ := level(read, comparing, adding)
	if numbers.GetLevel() != want || numbers.GetLevelLow() != low || numbers.GetLevelHigh() != high {
		t.Errorf("the level = %d [%d, %d], want %d [%d, %d], weighed by the evidence", numbers.GetLevel(), numbers.GetLevelLow(),
			numbers.GetLevelHigh(), want, low, high)
	}
	if numbers.GetSkillCount() != 2 || numbers.GetTaskCount() != 4 || numbers.GetFirstTryTasks() != 3 || numbers.GetHintedTasks() != 1 {
		t.Errorf("numbers = %v, want two skills and four tasks, three at the first try and one hinted", numbers)
	}
}

// The start of the window is the level that the log replayed up to it gives,
// and the tasks begun before it: none of an area with no evidence then, and
// none of a profile created inside the window.
func TestAnAbilityAtTheWindowStartIsTheLogReplayed(t *testing.T) {
	t.Parallel()

	w := areasWorld(t)
	l := w.learner(t)
	now := time.Date(2026, 6, 10, 12, 0, 0, 0, time.UTC)
	w.exec(t, `UPDATE profiles SET created_at = $2 WHERE id = $1`, l.child, now.AddDate(0, 0, -60))
	w.clock.set(now.AddDate(0, 0, -40))
	for range 3 {
		w.compare(t, l, l.child)
	}
	w.clock.set(now)
	w.compare(t, l, l.child)
	w.solve(t, l, l.child)
	w.solve(t, l, l.child)
	abilities := w.abilitiesOf(t, l, l.child)
	logic, numbers := abilities["logic "+module], abilities["numbers "+module]
	then, err := w.service.ReadModel(t.Context(), w.pool, l.child, learning.WindowStart(now, time.UTC), []string{module}, true)
	if err != nil {
		t.Fatal(err)
	}
	want, _, _, _ := level(then, comparing)
	if logic.WindowStartLevel == nil || logic.GetWindowStartLevel() != want || logic.GetWindowStartTaskCount() != 3 ||
		logic.GetTaskCount() != 4 {
		t.Errorf("logic at the window's start = %v, %d tasks of %d; want %d, three of four", logic.WindowStartLevel,
			logic.GetWindowStartTaskCount(), logic.GetTaskCount(), want)
	}
	if numbers.WindowStartLevel != nil || numbers.GetWindowStartTaskCount() != 0 || numbers.Level == nil {
		t.Errorf("numbers at the window's start = %v, %d tasks; want none, practised in the window alone", numbers.WindowStartLevel,
			numbers.GetWindowStartTaskCount())
	}

	w.exec(t, `UPDATE profiles SET created_at = $2 WHERE id = $1`, l.child, now.AddDate(0, 0, -2))
	young := w.abilitiesOf(t, l, l.child)["logic "+module]
	if young.WindowStartLevel != nil || young.GetWindowStartTaskCount() != 0 {
		t.Errorf("logic of a profile created in the window = %v, %d tasks; want no start", young.WindowStartLevel,
			young.GetWindowStartTaskCount())
	}
}

// The tasks are the attempts the indicators count for the answers, the help
// and the first try counted as they count them, over the profile's life.
func TestAnAbilitysTasksAreTheIndicatorsAnswers(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	l := w.learner(t)
	now := time.Date(2026, 6, 10, 12, 0, 0, 0, time.UTC)
	w.clock.set(now)
	w.exec(t, `UPDATE profiles SET created_at = $2 WHERE id = $1`, l.child, now.AddDate(0, 0, -100))
	day := func(back int) time.Time { return now.AddDate(0, 0, -back) }
	for _, a := range []tried{
		{started: day(2), reason: "correct"},
		{started: day(2), reason: "correct", wrong: 1},
		{started: day(2), reason: "correct", techniques: true},
		{started: day(3), reason: "correct", leading: true},
		{started: day(3), reason: "left", wrong: 2},
		{started: day(3), reason: "left"},
		{started: day(4), reason: "unchecked", wrong: 1},
		{started: day(4), reason: "correct", grown: true},
		{started: day(4), task: "story", reason: "done"},
		{started: day(5), paper: true, reason: "done"},
		{started: day(5)},
	} {
		w.try(t, l.child, a)
	}
	indicators, err := w.indicators(l, l.child, v1.Action_ACTION_LEARNING, "UTC")
	if err != nil {
		t.Fatal(err)
	}
	numbers := w.abilitiesOf(t, l, l.child)["numbers "+module]
	counts := indicators.GetCurrent()
	if numbers.GetTaskCount() != counts.GetAnsweredAttempts() || numbers.GetFirstTryTasks() != counts.GetFirstTryAttempts() ||
		numbers.GetHintedTasks() != counts.GetHintedAttempts() || numbers.GetTaskCount() != 5 {
		t.Errorf("the ability's tasks = %d, %d at the first try, %d hinted; the indicators' %v, want five", numbers.GetTaskCount(),
			numbers.GetFirstTryTasks(), numbers.GetHintedTasks(), answers(counts))
	}
}

// The profile is of a learning action with can_learn or of an adult's with
// can_view, as the map: the learner's refused for the consent and the age, an
// adult's whatever the consent; a time zone that is none is refused, and a
// profile with no module on the map has no ability.
func TestTheAbilityProfileIsByTheRightsTheConsentAndTheZone(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	l := w.learner(t)
	_, err := w.abilityProfile(l, l.child, v1.Action_ACTION_UNSPECIFIED, "UTC")
	refusedAs(t, err, connect.CodeInvalidArgument, v1.Cause_CAUSE_UNSPECIFIED)
	w.denyLearn.Store(true)
	if _, err := w.abilityProfile(l, l.child, v1.Action_ACTION_ADULT, "UTC"); err != nil {
		t.Errorf("a viewer's profile = %v", err)
	}
	_, err = w.abilityProfile(l, l.child, v1.Action_ACTION_LEARNING, "UTC")
	refusedAs(t, err, connect.CodePermissionDenied, v1.Cause_CAUSE_UNSPECIFIED)
	w.denyLearn.Store(false)
	w.denyView.Store(true)
	_, err = w.abilityProfile(l, l.child, v1.Action_ACTION_ADULT, "UTC")
	refusedAs(t, err, connect.CodePermissionDenied, v1.Cause_CAUSE_UNSPECIFIED)
	w.denyView.Store(false)

	unconsented := w.child(t, l, "under_13", false)
	teen := w.child(t, l, "from_consent_to_18", true)
	w.exec(t, `UPDATE profiles SET country = 'AT' WHERE id = $1`, teen)
	w.exec(t, `UPDATE consents SET applied = 13 WHERE profile_id = $1`, teen)
	_, err = w.abilityProfile(l, unconsented, v1.Action_ACTION_LEARNING, "UTC")
	refusedAs(t, err, connect.CodeFailedPrecondition, v1.Cause_CAUSE_NO_CONSENT)
	_, err = w.abilityProfile(l, teen, v1.Action_ACTION_LEARNING, "UTC")
	refusedAs(t, err, connect.CodeFailedPrecondition, v1.Cause_CAUSE_AGE_NEEDED)
	for _, profile := range []string{unconsented, teen} {
		if _, err := w.abilityProfile(l, profile, v1.Action_ACTION_ADULT, "UTC"); err != nil {
			t.Errorf("the adult's profile of a profile with no consent or its age to give = %v", err)
		}
	}
	for _, zone := range []string{"", "Local", "Mars/Olympus_Mons", "europe/berlin"} {
		_, err := w.abilityProfile(l, l.child, v1.Action_ACTION_LEARNING, zone)
		refusedAs(t, err, connect.CodeInvalidArgument, v1.Cause_CAUSE_UNSPECIFIED)
	}

	w.exec(t, `DELETE FROM connected_modules WHERE profile_id = $1`, l.child)
	empty, err := w.abilityProfile(l, l.child, v1.Action_ACTION_LEARNING, "UTC")
	if err != nil || len(empty.GetAbilities()) != 0 {
		t.Errorf("the profile of no module = %v, %v; want no ability", empty, err)
	}
}

// The profile writes nothing — no evidence, no choice, no attempt and no
// cache —, though an attempt owes its evidence, which it counts.
func TestTheAbilityProfileWritesNothing(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	l := w.learner(t)
	w.exec(t, `UPDATE profiles SET created_at = now() - interval '60 days' WHERE id = $1`, l.child)
	w.compare(t, l, l.child)
	owed := w.begin(t, l, l.child, "pick")
	if _, err := w.submit(l, l.child, owed.GetAttemptId(), tap(1, 1, "five")); err != nil {
		t.Fatal(err)
	}
	w.exec(t, `UPDATE attempts SET close_reason = 'abandoned', closed_at = now() WHERE id = $1`, owed.GetAttemptId())
	state := w.stateOf(t, l.child)
	if numbers := w.abilitiesOf(t, l, l.child)["numbers "+module]; numbers.GetTaskCount() != 2 || numbers.GetHintedTasks() != 1 {
		t.Errorf("numbers = %v, want the attempt that owes its evidence among its two tasks", numbers)
	}
	if after := w.stateOf(t, l.child); after != state {
		t.Errorf("the profile wrote:\nbefore\n%s\nafter\n%s", state, after)
	}
}

// A profile on a database that fails is unavailable, at each step.
func TestAnAbilityProfileOnADatabaseThatFailsIsUnavailable(t *testing.T) {
	t.Parallel()

	for _, failOn := range []string{"FROM connected_modules", "FROM skill_states WHERE", "a.kind = 'module'",
		"SELECT created_at FROM profiles", "e.seq > $2", "LEFT JOIN lesson_runs"} {
		t.Run(failOn, func(t *testing.T) {
			t.Parallel()

			w := newWorld(t, func(p *pgxpool.Pool) rpc.DB { return &failing{Pool: p, failOn: failOn} })
			l := w.learner(t)
			w.exec(t, `UPDATE profiles SET created_at = now() - interval '60 days' WHERE id = $1`, l.child)
			_, err := w.abilityProfile(l, l.child, v1.Action_ACTION_ADULT, "UTC")
			if connect.CodeOf(err) != connect.CodeUnavailable {
				t.Errorf("the profile = %v, want unavailable", err)
			}
		})
	}
}

// A level rests on tasks: evidence of an attempt closed "unchecked", which no
// count takes, gives the ability no level, now or at the window's start.
func TestAnAbilityWithNoTaskHasNoLevel(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	l := w.learner(t)
	now := time.Date(2026, 6, 10, 12, 0, 0, 0, time.UTC)
	w.exec(t, `UPDATE profiles SET created_at = $2 WHERE id = $1`, l.child, now.AddDate(0, 0, -100))
	// A wrong answer, then the attempt closed "unchecked", before the window.
	w.clock.set(now.AddDate(0, 0, -40))
	a := w.begin(t, l, l.child, "pick").GetAttemptId()
	if _, err := w.submit(l, l.child, a, tap(1, 1, "five")); err != nil {
		t.Fatal(err)
	}
	w.exec(t, `UPDATE attempts SET close_reason = 'unchecked', closed_at = last_action_at WHERE id = $1`, a)
	w.clock.set(now)
	read, err := w.service.ReadModel(t.Context(), w.pool, l.child, now, []string{module}, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, ok := level(read, adding); !ok {
		t.Fatal("the attempt closed unchecked gives adding no evidence")
	}
	numbers := w.abilitiesOf(t, l, l.child)["numbers "+module]
	if numbers.GetTaskCount() != 0 || numbers.Level != nil || numbers.LevelLow != nil || numbers.LevelHigh != nil ||
		numbers.WindowStartLevel != nil || numbers.GetWindowStartTaskCount() != 0 {
		t.Errorf("numbers with no task = %v, want no level", numbers)
	}
}

// The skills mastered and all of them are one count in the three reads of the
// cognitive map's tabs — the pairs of the profile of abilities added up, the
// states of the map, and the indicators —, the skill of an area with no task
// counted too, and one with a rubric in none.
func TestTheSkillsMasteredOfAllAreOneCountInEveryRead(t *testing.T) {
	t.Parallel()

	pkg := packagestest.OwnEdited(t, "choices", "1.0.0", func(path string, data []byte) []byte {
		return twoAreas(path, threeBands(path, data))
	})
	set := packagestest.Set(t, packagestest.Entry{Pkg: pkg, Release: "v0.2.0"})
	w := worldOn(t, set, gate(t, "", config.RungFull), nil)
	w.current, w.connected = pkg, []string{module}
	l := w.learner(t)
	w.exec(t, `UPDATE profiles SET grade = 6, created_at = now() - interval '60 days' WHERE id = $1`, l.child)
	for _, band := range []string{"grades-1-2", "grades-3-4", "grades-5-6"} {
		if _, err := w.progress.SetModuleLevel(l.ctx, &v1.SetModuleLevelRequest{ProfileId: l.child, ModuleId: module, Band: band}); err != nil {
			t.Fatal(err)
		}
	}
	// Comparing, of logic, is mastered; adding, of numbers, has no task.
	for range 5 {
		w.compare(t, l, l.child)
	}

	var skills, mastered, untried int32
	for key, a := range w.abilitiesOf(t, l, l.child) {
		skills, mastered = skills+a.GetSkillCount(), mastered+a.GetMasteredSkills()
		if a.GetTaskCount() == 0 {
			untried += a.GetSkillCount()
		} else if key != "logic "+module {
			t.Errorf("%s has %d tasks, want tasks of logic alone", key, a.GetTaskCount())
		}
	}
	m, err := w.cognitiveMap(l, l.child, v1.Action_ACTION_LEARNING, "UTC")
	if err != nil {
		t.Fatal(err)
	}
	var onMap, masteredOnMap int32
	for _, states := range m.GetModules() {
		for _, s := range states.GetSkills() {
			onMap++
			if s.GetMasteryBand() != "" {
				masteredOnMap++
			}
		}
	}
	indicators, err := w.indicators(l, l.child, v1.Action_ACTION_LEARNING, "UTC")
	if err != nil {
		t.Fatal(err)
	}
	if untried != 1 {
		t.Fatalf("the areas with no task have %d skills, want adding alone", untried)
	}
	if skills != 2 || onMap != skills {
		t.Errorf("the profile counts %d skills and the map %d, want the two with a verdict in both", skills, onMap)
	}
	if counted := indicators.GetCurrent().GetMastered(); mastered != 1 || masteredOnMap != mastered || counted != mastered {
		t.Errorf("mastered: %d by the profile, %d on the map, %d by the indicators; want comparing alone in each", mastered,
			masteredOnMap, counted)
	}
}
