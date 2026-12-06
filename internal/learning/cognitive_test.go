package learning_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	v1 "github.com/altnovatrail/spec/contracts/novatrail/api/v1"
	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/protobuf/proto"

	"github.com/altnovatrail/api/internal/learning"
	"github.com/altnovatrail/api/internal/packages/packagestest"
	"github.com/altnovatrail/api/internal/rpc"
)

// cognitiveMap is the cognitive map of the profile, by the action, in the time
// zone.
func (w *world) cognitiveMap(l learner, profile string, action v1.Action, zone string) (*v1.GetCognitiveMapResponse, error) {
	return w.progress.GetCognitiveMap(l.ctx, &v1.GetCognitiveMapRequest{ProfileId: profile, Action: action, TimeZone: zone})
}

// modulesOf is the IDs of the modules of a cognitive map, in its order.
func modulesOf(m *v1.GetCognitiveMapResponse) []string {
	var out []string
	for _, module := range m.GetModules() {
		out = append(out, module.GetModuleId())
	}
	return out
}

// The cognitive map gives each module of the engine with the digest of its
// current version and the state of its skills as the skill map gives it — how
// many tasks a skill has and how many of them the learner solved among it —, the
// skill with a rubric without one, to the learner and to the adult alike.
func TestTheCognitiveMapIsTheSkillMapOfEveryModule(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	l := w.learner(t)
	// One moment for both maps: the retention is read at the request.
	w.clock.set(time.Now())
	w.compare(t, l, l.child)
	got, err := w.cognitiveMap(l, l.child, v1.Action_ACTION_LEARNING, "Europe/Berlin")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(modulesOf(got), []string{module}) || got.GetModules()[0].GetPackageDigest() != string(w.current.Digest) {
		t.Fatalf("the cognitive map = %v, want the module choices at its current version", got)
	}
	skillMap, err := w.progress.GetSkillMap(l.ctx, &v1.GetSkillMapRequest{ProfileId: l.child, ModuleId: module, Action: v1.Action_ACTION_LEARNING})
	if err != nil {
		t.Fatal(err)
	}
	skills := got.GetModules()[0].GetSkills()
	if len(skills) != 2 || skills[0].GetSkill() != "adding" || skills[1].GetSkill() != "comparing" || skills[1].GetEvidenceCount() != 1 {
		t.Errorf("the skills = %v, want adding and comparing, telling with its rubric left out", skills)
	}
	if tasksOf(skills[0]) != [2]int32{1, 0} || tasksOf(skills[1]) != [2]int32{2, 1} {
		t.Errorf("the tasks of the skills = %v, want none of adding's one solved and one of comparing's two", skills)
	}
	for i, s := range skills {
		if !proto.Equal(s, skillMap.GetSkills()[i]) {
			t.Errorf("the cognitive map's %v, the skill map's %v", s, skillMap.GetSkills()[i])
		}
	}
	adult, err := w.cognitiveMap(l, l.child, v1.Action_ACTION_ADULT, "America/New_York")
	if err != nil || !proto.Equal(adult.GetModules()[0], got.GetModules()[0]) {
		t.Errorf("the adult's map = %v, %v; want the learner's", adult, err)
	}
	if got.GetWindowStart() != nil {
		t.Errorf("a profile created today has the start of the window %v", got.GetWindowStart())
	}
}

// A module the learner has no current version of, or solved on the sheet, is
// not on the map; a profile with none has an empty map, and no error.
func TestTheCognitiveMapLeavesOutWhatGivesNoEvidence(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	l := w.learner(t)
	w.exec(t, `INSERT INTO connected_modules (profile_id, module_id) VALUES ($1, 'example/none')`, l.child)
	got, err := w.cognitiveMap(l, l.child, v1.Action_ACTION_LEARNING, "UTC")
	if err != nil || !slices.Equal(modulesOf(got), []string{module}) {
		t.Errorf("the map with a module of no current version = %v, %v", modulesOf(got), err)
	}
	w.exec(t, `DELETE FROM connected_modules WHERE profile_id = $1`, l.child)
	empty, err := w.cognitiveMap(l, l.child, v1.Action_ACTION_LEARNING, "UTC")
	if err != nil || len(empty.GetModules()) != 0 || empty.GetWindowStart() != nil {
		t.Errorf("the map of no module = %v, %v; want an empty one", empty, err)
	}
	w.exec(t, `UPDATE profiles SET created_at = now() - interval '60 days' WHERE id = $1`, l.child)
	older, err := w.cognitiveMap(l, l.child, v1.Action_ACTION_LEARNING, "UTC")
	if err != nil || len(older.GetModules()) != 0 || older.GetWindowStart() == nil || len(older.GetWindowStart().GetMasteredSkills()) != 0 {
		t.Errorf("the map of no module of an older profile = %v, %v; want the window's start with no skill", older, err)
	}

	sheet := sheetWorldOf(t, gate(t, "", "full"), nil)
	s := sheet.learner(t)
	onSheet, err := sheet.cognitiveMap(s, s.child, v1.Action_ACTION_LEARNING, "UTC")
	if err != nil || len(onSheet.GetModules()) != 0 {
		t.Errorf("the map of a module on the sheet = %v, %v; want none", onSheet, err)
	}
}

// The map is of a learning action with can_learn or of an adult's with
// can_view, which the checks take by the action: a viewer who holds can_view
// alone sees it as an adult and is denied it as the learner. The learner's is
// refused for the consent and the age; an adult views the profile whatever its
// consent, as on the skill map. A time zone that is none — empty, "Local", one
// the database does not know — is refused before anything of the profile.
func TestTheCognitiveMapIsByTheRightsTheConsentAndTheZone(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	l := w.learner(t)
	_, err := w.cognitiveMap(l, l.child, v1.Action_ACTION_UNSPECIFIED, "UTC")
	refusedAs(t, err, connect.CodeInvalidArgument, v1.Cause_CAUSE_UNSPECIFIED)

	w.denyLearn.Store(true)
	if _, err := w.cognitiveMap(l, l.child, v1.Action_ACTION_ADULT, "UTC"); err != nil {
		t.Errorf("a viewer's map = %v", err)
	}
	if _, err := w.preview(t, l, l.child, v1.Action_ACTION_ADULT); err != nil {
		t.Errorf("a viewer's preview of the goal = %v", err)
	}
	_, err = w.cognitiveMap(l, l.child, v1.Action_ACTION_LEARNING, "UTC")
	refusedAs(t, err, connect.CodePermissionDenied, v1.Cause_CAUSE_UNSPECIFIED)
	_, err = w.preview(t, l, l.child, v1.Action_ACTION_LEARNING)
	refusedAs(t, err, connect.CodePermissionDenied, v1.Cause_CAUSE_UNSPECIFIED)
	w.denyLearn.Store(false)
	w.denyView.Store(true)
	_, err = w.cognitiveMap(l, l.child, v1.Action_ACTION_ADULT, "UTC")
	refusedAs(t, err, connect.CodePermissionDenied, v1.Cause_CAUSE_UNSPECIFIED)
	w.denyView.Store(false)

	unconsented := w.child(t, l, "under_13", false)
	teen := w.child(t, l, "from_consent_to_18", true)
	w.exec(t, `UPDATE profiles SET country = 'AT' WHERE id = $1`, teen)
	w.exec(t, `UPDATE consents SET applied = 13 WHERE profile_id = $1`, teen)
	_, err = w.cognitiveMap(l, unconsented, v1.Action_ACTION_LEARNING, "UTC")
	refusedAs(t, err, connect.CodeFailedPrecondition, v1.Cause_CAUSE_NO_CONSENT)
	_, err = w.cognitiveMap(l, teen, v1.Action_ACTION_LEARNING, "UTC")
	refusedAs(t, err, connect.CodeFailedPrecondition, v1.Cause_CAUSE_AGE_NEEDED)
	for _, profile := range []string{unconsented, teen} {
		if _, err := w.cognitiveMap(l, profile, v1.Action_ACTION_ADULT, "UTC"); err != nil {
			t.Errorf("the adult's map of a profile with no consent or its age to give = %v", err)
		}
	}

	for _, zone := range []string{"", "Local", "Mars/Olympus_Mons", "europe/berlin", "../../etc/passwd", "/usr/share/zoneinfo/UTC"} {
		before := len(w.log.String())
		_, err := w.cognitiveMap(l, unconsented, v1.Action_ACTION_LEARNING, zone)
		refusedAs(t, err, connect.CodeInvalidArgument, v1.Cause_CAUSE_UNSPECIFIED)
		if zone != "" && strings.Contains(err.Error(), zone) {
			t.Errorf("the refusal of %q names it: %v", zone, err)
		}
		if line := w.log.String()[before:]; zone != "" && strings.Contains(line, zone) {
			t.Errorf("the line of the request names its zone %q:\n%s", zone, line)
		}
	}
	before := len(w.log.String())
	if _, err := w.cognitiveMap(l, l.child, v1.Action_ACTION_LEARNING, "Pacific/Kiritimati"); err != nil {
		t.Fatal(err)
	}
	if line := w.log.String()[before:]; !strings.Contains(line, "GetCognitiveMap") || strings.Contains(line, "Kiritimati") {
		t.Errorf("the line of the request names its zone, or is none:\n%s", line)
	}
}

// The start of the window is midnight of its first day by the zone of the
// request: a profile created between the starts of two zones far apart is
// older than the window in one and inside it in the other.
func TestTheWindowBeginsByTheZone(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	l := w.learner(t)
	east, err := time.LoadLocation("Pacific/Kiritimati")
	if err != nil {
		t.Fatal(err)
	}
	west, err := time.LoadLocation("Pacific/Pago_Pago")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	early, late := learning.WindowStart(now, east), learning.WindowStart(now, west)
	if early.After(late) {
		early, late = late, early
	}
	if !late.After(early) {
		t.Fatalf("the windows of the zones begin together, at %v", early)
	}
	w.exec(t, `UPDATE profiles SET created_at = $2 WHERE id = $1`, l.child, early.Add(late.Sub(early)/2))
	in := map[bool]int{}
	for _, zone := range []*time.Location{east, west} {
		got, err := w.cognitiveMap(l, l.child, v1.Action_ACTION_LEARNING, zone.String())
		if err != nil {
			t.Fatal(err)
		}
		older := got.GetWindowStart() != nil
		in[older]++
		if want := learning.WindowStart(now, zone).Equal(late); older != want {
			t.Errorf("in %s the profile is older than the window: %v, want %v", zone, older, want)
		}
	}
	if in[true] != 1 || in[false] != 1 {
		t.Errorf("the profile is older than the window in %d zones and inside it in %d, want one each", in[true], in[false])
	}
}

// The start of the window names the skills mastered at it: none while the
// skill was mastered after it, the skill once the window begins after it was
// mastered. The map writes nothing — no evidence, no choice, no attempt and
// no cache —, though an attempt owes its evidence.
func TestTheWindowStartIsTheSkillsMasteredThen(t *testing.T) {
	t.Parallel()

	w := bandedWorld(t)
	l := w.learner(t)
	w.exec(t, `UPDATE profiles SET grade = 6, created_at = now() - interval '60 days' WHERE id = $1`, l.child)
	for _, band := range []string{"grades-1-2", "grades-3-4", "grades-5-6"} {
		if _, err := w.progress.SetModuleLevel(l.ctx, &v1.SetModuleLevelRequest{ProfileId: l.child, ModuleId: module, Band: band}); err != nil {
			t.Fatal(err)
		}
	}
	for range 5 {
		w.compare(t, l, l.child)
	}
	comparing := module + "/skill/comparing"
	now, err := w.cognitiveMap(l, l.child, v1.Action_ACTION_LEARNING, "Asia/Tokyo")
	if err != nil {
		t.Fatal(err)
	}
	if now.GetModules()[0].GetSkills()[1].GetMasteryBand() == "" {
		t.Fatalf("comparing is not mastered: %v", now.GetModules()[0].GetSkills()[1])
	}
	if start := now.GetWindowStart(); start == nil || len(start.GetMasteredSkills()) != 0 {
		t.Errorf("the start of the window = %v, want one with no skill mastered then", start)
	}

	// An attempt the daily job abandoned owes its evidence.
	owed := w.begin(t, l, l.child, "pick")
	if _, err := w.submit(l, l.child, owed.GetAttemptId(), tap(1, 1, "five")); err != nil {
		t.Fatal(err)
	}
	w.exec(t, `UPDATE attempts SET close_reason = 'abandoned', closed_at = now() WHERE id = $1`, owed.GetAttemptId())
	w.clock.move(40 * 24 * time.Hour)
	state := w.stateOf(t, l.child)
	later, err := w.cognitiveMap(l, l.child, v1.Action_ACTION_ADULT, "America/Los_Angeles")
	if err != nil {
		t.Fatal(err)
	}
	if got := later.GetWindowStart().GetMasteredSkills(); !slices.Equal(got, []string{comparing}) {
		t.Errorf("the start of the window after the mastery = %v, want comparing", got)
	}
	if after := w.stateOf(t, l.child); after != state {
		t.Errorf("the map wrote:\nbefore\n%s\nafter\n%s", state, after)
	}
}

// A map on a database that fails is unavailable, at each step.
func TestACognitiveMapOnADatabaseThatFailsIsUnavailable(t *testing.T) {
	t.Parallel()

	for _, failOn := range []string{"FROM connected_modules", "FROM skill_states WHERE", "a.kind = 'module'",
		"SELECT created_at FROM profiles", "e.seq > $2", "SELECT p.age_category"} {
		t.Run(failOn, func(t *testing.T) {
			t.Parallel()

			w := newWorld(t, func(p *pgxpool.Pool) rpc.DB { return &failing{Pool: p, failOn: failOn} })
			l := w.learner(t)
			w.exec(t, `UPDATE profiles SET created_at = now() - interval '60 days' WHERE id = $1`, l.child)
			_, err := w.cognitiveMap(l, l.child, v1.Action_ACTION_ADULT, "UTC")
			if connect.CodeOf(err) != connect.CodeUnavailable {
				t.Errorf("the map = %v, want unavailable", err)
			}
		})
	}
}

// The modules of the map go by their IDs, whenever each was connected.
func TestTheCognitiveMapGoesByTheModulesIDs(t *testing.T) {
	t.Parallel()

	built(t)
	pkg := packagestest.Own(t, "posts")
	w := worldOn(t, packagestest.Set(t, packagestest.Entry{Pkg: current, Release: "v0.2.0"}, packagestest.Entry{Pkg: pkg, Release: "v0.2.0"}),
		gate(t, "", "full"), nil)
	l := w.learner(t)
	w.exec(t, `INSERT INTO connected_modules (profile_id, module_id, connected_at) VALUES ($1, $2, now() - interval '1 day'), ($1, $3, now())`,
		l.child, posts, module)
	got, err := w.cognitiveMap(l, l.child, v1.Action_ACTION_LEARNING, "UTC")
	if err != nil || !slices.Equal(modulesOf(got), []string{module, posts}) {
		t.Errorf("the modules of the map = %v, %v; want them by ID", modulesOf(got), err)
	}
}
