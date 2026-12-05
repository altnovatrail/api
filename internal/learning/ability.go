package learning

import (
	"cmp"
	"context"
	"math"
	"slices"
	"strings"
	"time"

	learnermodel "github.com/altnovatrail/learner-model"
	"github.com/altnovatrail/module-kit/modulepackage"
	v1 "github.com/altnovatrail/spec/contracts/novatrail/api/v1"
	"github.com/altnovatrail/spec/types/formatv0"
	"github.com/jackc/pgx/v5"

	"github.com/altnovatrail/api/internal/model"
	"github.com/altnovatrail/api/internal/store"
)

// strongTasks is the fewest tasks of a skill the strongest skill is taken
// among, as the hardest skill is.
const strongTasks = hardAnswers

// GetAbilityProfile is the profile of abilities: for each area that a module
// of the cognitive map gives to a skill with a verdict of its current version,
// in each such module, by the area's code and then the module's ID, the
// ability's level now and at the start of the window of the indicators by the
// time zone of the request, its tasks, its skills mastered of all, its tasks
// right at the first try and those that needed a hint, its strongest skill and
// its hardest, with its trap. A profile with no module on the map gets none.
//
// A skill's level is learner-model's, Readout.SkillLevel, so api holds no
// constant of the model; an ability's is the mean of its skills' with
// evidence, weighed by their evidence. The tasks are the attempts that the
// indicators count for the answers, over the profile's life, where a skill of
// the area is primary in an item, as the module's current version names the
// skills. The checks, the consent, the age and the time zone go as for the
// map. It writes nothing: it reads in one read-only snapshot, the model by
// Model.Look, and the start of the window, once the profile is older than the
// window, by Model.Before of the log, as the map does.
func (p *ProgressService) GetAbilityProfile(ctx context.Context, req *v1.GetAbilityProfileRequest) (*v1.GetAbilityProfileResponse, error) {
	s := p.s
	zone, err := timeZone(req.GetTimeZone())
	if err != nil {
		return nil, err
	}
	profileID := req.GetProfileId()
	category, err := s.viewer(ctx, req.GetAction(), profileID)
	if err != nil {
		return nil, err
	}
	answer := &v1.GetAbilityProfileResponse{}
	err = pgx.BeginTxFunc(ctx, s.db, snapshot, func(tx pgx.Tx) error {
		answer.Abilities, err = s.abilitiesOf(ctx, tx, profileID, category, s.clock(), zone)
		return err
	})
	if err != nil {
		return nil, refused(ctx, err)
	}
	return answer, nil
}

// abilitiesOf is the abilities of the profile, of category, at now by zone, in
// tx, as GetAbilityProfile gives them.
func (s *Service) abilitiesOf(ctx context.Context, tx pgx.Tx, profileID string, category formatv0.AgeCategory, now time.Time,
	zone *time.Location) ([]*v1.ModuleAbility, error) {
	connected, err := store.ConnectedModules(ctx, tx, profileID)
	if err != nil {
		return nil, err
	}
	pkgs, ids := s.mapModules(connected, category)
	if len(pkgs) == 0 {
		return nil, nil
	}
	created, err := store.ProfileCreated(ctx, tx, profileID)
	if err != nil {
		return nil, err
	}
	win := windowOf(now, zone, created)
	var looked model.Settled
	var log model.Log
	if win.older {
		looked, log, err = s.model.LookAndLog(ctx, tx, profileID)
	} else {
		looked, err = s.model.Look(ctx, tx, profileID)
	}
	if err != nil {
		return nil, err
	}
	read, err := s.model.Read(looked, now, ids)
	if err != nil {
		return nil, err
	}
	var then *learnermodel.Readout
	if win.older {
		r, err := s.model.Before(log, win.start, ids)
		if err != nil {
			return nil, err
		}
		then = &r
	}
	closed, err := store.ClosedAttempts(ctx, tx, profileID, "")
	if err != nil {
		return nil, err
	}
	practice, err := store.PracticeOf(ctx, tx, profileID, time.Time{}, win.end)
	if err != nil {
		return nil, err
	}
	abilities := areasOf(pkgs)
	s.countTasks(abilities, looked.Closed(closed), practice, s.model.Graphs(ids), win)
	out := make([]*v1.ModuleAbility, 0, len(abilities.list))
	for _, a := range abilities.list {
		out = append(out, a.answer(read, then))
	}
	return out, nil
}

// areaLevel is the ability level of the area over every module of the engine
// pkgs, and its tasks over them, as app adds the modules of the profile of
// abilities up: the mean of each module's level, as the answer rounds it,
// weighed by its tasks and rounded half up, of the profile's state at now read
// as read, its tasks counted as GetAbilityProfile counts them by UTC. A module
// with no level weighs nothing; with none, the level is 0.
func (s *Service) areaLevel(ctx context.Context, tx pgx.Tx, profileID string, pkgs []*modulepackage.Package, read learnermodel.Readout,
	state model.Settled, area string, now time.Time) (int32, int, error) {
	ids := make([]string, len(pkgs))
	for i, pkg := range pkgs {
		ids[i] = string(pkg.View.Manifest.ID)
	}
	closed, err := store.ClosedAttempts(ctx, tx, profileID, "")
	if err != nil {
		return 0, 0, err
	}
	win := windowOf(now, time.UTC, now)
	practice, err := store.PracticeOf(ctx, tx, profileID, time.Time{}, win.end)
	if err != nil {
		return 0, 0, err
	}
	abilities := areasOf(pkgs)
	s.countTasks(abilities, state.Closed(closed), practice, s.model.Graphs(ids), win)
	var sum, weight int64
	tasks := 0
	for _, a := range abilities.list {
		if a.area != area {
			continue
		}
		tasks += a.tasks
		if now, ok := a.current(read); ok {
			level, _, _ := now.percents()
			sum, weight = sum+int64(level)*int64(a.tasks), weight+int64(a.tasks)
		}
	}
	return meanLevel(sum, weight), tasks, nil
}

// meanLevel is the mean of levels summed to sum, each weighed by its tasks,
// weight in all, rounded half up; 0 with no weight.
func meanLevel(sum, weight int64) int32 {
	if weight == 0 {
		return 0
	}
	return int32((2*sum + weight) / (2 * weight))
}

// abilityKey is an area in a module.
type abilityKey struct{ area, module string }

// ability is an area's ability in a module as it is counted: its module's
// package, the local IDs of the area's skills with a verdict of the current
// version, by their bytes, and the counts of its tasks and of each skill's.
type ability struct {
	abilityKey
	pkg    *modulepackage.Package
	skills []string
	// tasks, firstTry and hinted count the ability's tasks, and before those
	// begun before the start of the window of a profile older than it.
	tasks, firstTry, hinted, before int
	// tried is each skill's tasks, by full ID, and traps how many times the
	// ability's tasks found each trap of the skill, by the trap's full ID.
	tried map[string]*triedSkill
	traps map[string]map[string]int
}

// abilities is the abilities of the map's modules, by the area's code and then
// the module's ID, and each skill with a verdict, by full ID, with its
// ability.
type abilities struct {
	list  []*ability
	skill map[string]*ability
}

// areasOf is the abilities of the modules pkgs: each area of a skill with a
// verdict of each module's current version, by the package's skill_areas. A
// skill with no area there is in none.
func areasOf(pkgs []*modulepackage.Package) abilities {
	out := abilities{skill: map[string]*ability{}}
	byKey := map[abilityKey]*ability{}
	for _, pkg := range pkgs {
		module := pkg.View.Manifest.ID
		for _, local := range verdictSkills(pkg.View) {
			area, ok := pkg.View.SkillAreas[formatv0.SkillID(local)]
			if !ok {
				continue
			}
			key := abilityKey{area: string(area), module: string(module)}
			a := byKey[key]
			if a == nil {
				a = &ability{abilityKey: key, pkg: pkg, tried: map[string]*triedSkill{}, traps: map[string]map[string]int{}}
				byKey[key] = a
				out.list = append(out.list, a)
			}
			a.skills = append(a.skills, local)
			out.skill[model.SkillID(module, local)] = a
		}
	}
	slices.SortFunc(out.list, func(a, b *ability) int {
		return cmp.Or(strings.Compare(a.area, b.area), strings.Compare(a.module, b.module))
	})
	return out
}

// countTasks counts the tasks of the abilities from the closed attempts with
// their evidence, the evidence owed folded, and the practice, against the
// graphs of the current versions, in the window win: an attempt counts when
// its practice counts for the answers, as the indicators count it, and then
// for each ability of a skill primary in one of its items — an item's own
// skills taking the place of the task's —, as the current version names the
// skills: a retired skill's evidence goes to those that replaced it. The traps
// it found count for each skill of theirs whose ability the attempt counts
// for.
func (s *Service) countTasks(abilities abilities, closed []store.ClosedAttempt, practice []store.Practice, graphs learnermodel.Graphs,
	win window) {
	answered := map[string]store.Practice{}
	for _, p := range practice {
		if p.Answered && s.model.Reads(p.PackageDigest, p.Journaled) {
			answered[p.ID] = p
		}
	}
	for _, a := range closed {
		p, ok := answered[a.ID]
		if !ok || a.Evidence == nil {
			continue
		}
		e, err := learnermodel.DecodeEvidence(a.Evidence)
		if err != nil {
			continue
		}
		t := tallyOfEvidence(e, graphs)
		counted := map[*ability]bool{}
		for skill := range t {
			ab := abilities.skill[skill]
			if ab == nil {
				continue
			}
			tried := ab.tried[skill]
			if tried == nil {
				tried = &triedSkill{id: skill}
				ab.tried[skill] = tried
			}
			tried.answered++
			if !p.Hinted && p.FirstTry {
				tried.firstTry++
			}
			if !counted[ab] {
				counted[ab] = true
				ab.count(p, win)
			}
		}
		for _, found := range e.Traps {
			for _, skill := range translated(graphs, found.Skills) {
				ab := abilities.skill[skill]
				if ab == nil || !counted[ab] {
					continue
				}
				if ab.traps[skill] == nil {
					ab.traps[skill] = map[string]int{}
				}
				ab.traps[skill][found.ID]++
			}
		}
	}
}

// count takes into the ability's tasks the one whose practice is p, in the
// window win: a hint first, as the indicators count it.
func (a *ability) count(p store.Practice, win window) {
	a.tasks++
	switch {
	case p.Hinted:
		a.hinted++
	case p.FirstTry:
		a.firstTry++
	}
	if win.older && p.StartedAt.Before(win.start) {
		a.before++
	}
}

// answer is the ability as the contract gives it, its levels by read, now, and
// by then, at the start of the window, when the profile is older than it.
func (a *ability) answer(read learnermodel.Readout, then *learnermodel.Readout) *v1.ModuleAbility {
	out := &v1.ModuleAbility{Area: a.area, ModuleId: a.module, PackageDigest: string(a.pkg.Digest), TaskCount: int32(a.tasks),
		WindowStartTaskCount: int32(a.before), FirstTryTasks: int32(a.firstTry), HintedTasks: int32(a.hinted),
		SkillCount: int32(len(a.skills))}
	// A level rests on tasks: evidence of an attempt no count takes — one
	// closed "unchecked" — gives none, since app weighs a level by its tasks.
	if now, ok := a.current(read); ok {
		level, low, high := now.percents()
		out.Level, out.LevelLow, out.LevelHigh = &level, &low, &high
	}
	if then != nil && a.before > 0 {
		if start := a.levelOf(*then); start.weight > 0 {
			level, _, _ := start.percents()
			out.WindowStartLevel = &level
		}
	}
	practised := readouts(read, a.module)
	for _, local := range a.skills {
		if practised[model.SkillID(formatv0.ModuleID(a.module), local)].Mastered {
			out.MasteredSkills++
		}
	}
	for _, sk := range a.tried {
		sk.seen = 0
		for _, n := range a.traps[sk.id] {
			sk.seen += n
		}
	}
	tried := make([]triedSkill, 0, len(a.tried))
	for _, sk := range a.tried {
		tried = append(tried, *sk)
	}
	if hard, ok := hardestOf(tried); ok {
		out.HardestSkill, out.HardestMissed = hard.id, int32(hard.missed())
		out.HardestTrap = a.trapOf(hard.id)
	}
	skillLevel := func(id string) (int32, bool) {
		lv, ok := read.SkillLevel(a.module, id)
		return percent(lv.Chance), ok
	}
	if strong, level, ok := strongest(tried, skillLevel, out.HardestSkill); ok {
		out.StrongestSkill, out.StrongestLevel = strong, level
	}
	return out
}

// current is the sum of the ability's level by read, as the answer gives it:
// false with no skill of evidence, or with no task.
func (a *ability) current(read learnermodel.Readout) (levelSum, bool) {
	now := a.levelOf(read)
	return now, now.weight > 0 && a.tasks > 0
}

// levelSum is a weighed sum of skills' chances by learner-model: the level, the
// low end and the high end of its band, each times its weight, and the sum of
// the weights.
type levelSum struct {
	chance, low, high float64
	weight            float64
}

// levelOf is the sum of the levels of the ability's skills with evidence, as
// read gives them, each weighed by its evidence.
func (a *ability) levelOf(read learnermodel.Readout) levelSum {
	var out levelSum
	practised := readouts(read, a.module)
	for _, local := range a.skills {
		skill := model.SkillID(formatv0.ModuleID(a.module), local)
		n := practised[skill].EvidenceCount
		if n <= 0 {
			continue
		}
		lv, ok := read.SkillLevel(a.module, skill)
		if !ok {
			continue
		}
		out.add(lv, n)
	}
	return out
}

// add takes the skill's level lv into the sum with the weight n.
func (l *levelSum) add(lv learnermodel.SkillLevel, n int64) {
	w := float64(n)
	l.chance += w * lv.Chance
	l.low += w * lv.Low
	l.high += w * lv.High
	l.weight += w
}

// percents is the weighed means of the sum as levels from 0 to 100.
func (l levelSum) percents() (level, low, high int32) {
	return percent(l.chance / l.weight), percent(l.low / l.weight), percent(l.high / l.weight)
}

// percent is a chance as a level from 0 to 100, rounded to the nearest
// integer, half up.
func percent(chance float64) int32 {
	return int32(math.Floor(100*chance + 0.5))
}

// readouts is what read gives of each skill of the module with practice, by
// full ID.
func readouts(read learnermodel.Readout, module string) map[string]learnermodel.SkillReadout {
	out := map[string]learnermodel.SkillReadout{}
	for _, m := range read.Modules {
		if m.Module != module {
			continue
		}
		for _, sk := range m.Skills {
			out[sk.Skill] = sk
		}
	}
	return out
}

// strongest is the strongest of the skills tried, with its level from 0 to
// 100 by levelOf: of those with strongTasks tasks or more and a level, the one
// of the highest level, then of more tasks, then the first by ID; never the
// skill hardest. The order of tried does not matter. False when none holds.
func strongest(tried []triedSkill, levelOf func(skill string) (int32, bool), hardest string) (string, int32, bool) {
	var best triedSkill
	var bestLevel int32
	found := false
	for _, sk := range tried {
		if sk.answered < strongTasks || sk.id == hardest {
			continue
		}
		level, ok := levelOf(sk.id)
		if !ok {
			continue
		}
		if !found || cmp.Or(cmp.Compare(level, bestLevel), cmp.Compare(sk.answered, best.answered),
			strings.Compare(best.id, sk.id)) > 0 {
			best, bestLevel, found = sk, level, true
		}
	}
	return best.id, bestLevel, found
}

// trapOf is the trap of the skill found most often in the ability's tasks, then
// the first by its full ID, with its description from the trap catalog of the
// module's current version: none when none was found, or the catalog has it
// no more.
func (a *ability) trapOf(skill string) *v1.AbilityTrap {
	seen := a.traps[skill]
	var trap string
	for id, n := range seen {
		if trap == "" || cmp.Or(cmp.Compare(n, seen[trap]), strings.Compare(trap, id)) > 0 {
			trap = id
		}
	}
	local, ok := strings.CutPrefix(trap, a.module+"/trap/")
	if !ok || a.pkg.View.Traps == nil {
		return nil
	}
	t, known := a.pkg.View.Traps.Traps[formatv0.TrapID(local)]
	if !known {
		return nil
	}
	return &v1.AbilityTrap{Trap: trap, Description: string(t.Description)}
}
