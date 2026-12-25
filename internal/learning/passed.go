package learning

import (
	"maps"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/altnovatrail/engine"
	learnermodel "github.com/altnovatrail/learner-model"
	"github.com/altnovatrail/module-kit/module"
	"github.com/altnovatrail/module-kit/modulepackage"
	v1 "github.com/altnovatrail/spec/contracts/novatrail/api/v1"
	"github.com/altnovatrail/spec/types/formatv0"

	"github.com/altnovatrail/api/internal/model"
	"github.com/altnovatrail/api/internal/packages"
	"github.com/altnovatrail/api/internal/store"
)

// skillTally is a closed attempt's items on one of its primary skills: how many
// the skill is primary in, and the attempt's result on them.
type skillTally struct {
	items  int32
	result engine.SkillResult
}

// tally is a closed attempt's items on each of its primary skills, by its
// evidence, as the current versions name the skills.
type tally map[string]skillTally

// tallyOf is the tally of the closed attempt a against graphs: of the items a
// skill is primary in — an item's own skills taking the place of the task's —,
// how many there are, how many got a first verdict and how many of those are
// right, and whether the solution was shown. An attempt with no evidence, or one
// that does not decode, has none.
func tallyOf(a store.ClosedAttempt, graphs learnermodel.Graphs) tally {
	if a.Evidence == nil {
		return nil
	}
	e, err := learnermodel.DecodeEvidence(a.Evidence)
	if err != nil {
		return nil
	}
	return tallyOfEvidence(e, graphs)
}

// tallyOfEvidence is the tally of an attempt of the evidence e against graphs,
// as tallyOf gives it.
func tallyOfEvidence(e learnermodel.Evidence, graphs learnermodel.Graphs) tally {
	shown := e.Outcome.Kind == learnermodel.OutcomeSolutionShown
	out := tally{}
	for _, it := range e.Task.Items {
		primary := e.Task.Primary
		if it.OwnSkills {
			primary = it.Primary
		}
		var answer learnermodel.ItemAnswer
		for _, ans := range e.Items {
			if ans.Place == it.Place {
				answer = ans
			}
		}
		for _, skill := range translated(graphs, primary) {
			t := out[skill]
			t.items++
			t.result.Skill, t.result.SolutionShown = skill, shown
			if answer.HasFirstVerdict {
				t.result.Answered++
				if answer.FirstVerdict == learnermodel.VerdictCorrect {
					t.result.FirstRight++
				}
			}
			out[skill] = t
		}
	}
	return out
}

// results is the attempt's result on each of its primary skills, in the order
// of their IDs, as the engine reads it; none of an attempt with no tally.
func (t tally) results() []engine.SkillResult {
	var out []engine.SkillResult
	for _, skill := range slices.Sorted(maps.Keys(t)) {
		out = append(out, t[skill].result)
	}
	return out
}

// try is a closed attempt of a task as the counts of a skill's tasks read it:
// its tally, and whether it closed "correct".
type try struct {
	tally   tally
	correct bool
}

// firstTries is, of each task the profile attempted, by its full ID, its
// closed attempts, the last closed first. A template is one task, whichever
// instance an attempt got.
type firstTries map[string][]try

// add takes the closed attempt of the task, by full ID, with its tally and
// whether it closed "correct"; the attempts come the last closed first.
func (f firstTries) add(task string, t tally, correct bool) {
	f[task] = append(f[task], try{tally: t, correct: correct})
}

// first says whether the task has a try on the skill, and whether it got the
// skill right: each item the skill is primary in got the first verdict
// "correct". The try is the task's first closed attempt with no tally — closed
// with no verdict, a try on each skill that got none right — or with the skill
// in its tally; an attempt on a version before whose task trained other skills
// is no try of this one.
func (f firstTries) first(task, skill string) (tried, right bool) {
	tries := f[task]
	for i := len(tries) - 1; i >= 0; i-- {
		if tries[i].tally == nil {
			return true, false
		}
		if st, ok := tries[i].tally[skill]; ok {
			return true, st.result.FirstRight == st.items
		}
	}
	return false, false
}

// solved says whether the learner solved the task on the skill: an attempt of
// it closed "correct" — at the first submission, or after wrong answers and
// hints — has the skill in its tally, whichever of the task's attempts it is.
// An attempt closed any other way solves nothing, and nor does one closed
// "correct" with no tally: grown-up mode acted on it, whose work may be the
// grown-up's, so that it gives no evidence; or its evidence was never written,
// its package gone from the image, and nothing says which skills its task
// trained. An attempt on a version before whose task trained other skills does
// not solve the task on this one, as it is no try of it.
func (f firstTries) solved(task, skill string) bool {
	for _, t := range f[task] {
		if _, ok := t.tally[skill]; ok && t.correct {
			return true
		}
	}
	return false
}

// firstTriesOf is the first tries of the closed attempts closed, the last
// closed first, against graphs. An attempt whose verdicts are by a wrong key
// (ClosedAttempt.Cut) is no try, solved or not: with its evidence alone left
// out it would be a try that got nothing right.
func firstTriesOf(closed []store.ClosedAttempt, graphs learnermodel.Graphs) firstTries {
	f := firstTries{}
	for _, a := range closed {
		if a.Cut {
			continue
		}
		f.add(model.TaskID(formatv0.ModuleID(a.ModuleID), formatv0.TaskID(a.TaskID)), tallyOf(a, graphs), a.CloseReason == closeCorrect)
	}
	return f
}

// pool is a skill's pool counted by the closed attempts: how many tasks it
// holds, how many of them have a try, at how many the try got the skill right,
// and how many the learner solved. A task solved has a try; the try may be an
// attempt before the one that solved it, so neither count gives the other.
// band is the highest band of the skill's tasks that suit the learner,
// whichever route to AI reads them: the pool's highest, or above it where a
// task only an own key gives stands higher. forAI says a task that suits the
// learner is left out of the pool only for AI that is not admitted.
type pool struct {
	tasks, tried, right, solved int32
	band                        learnermodel.BandRef
	forAI                       bool
}

// empty says whether the skill has no tasks: the pool holds none.
func (p pool) empty() bool { return p.tasks == 0 }

// reason is why the skill has no tasks: only AI, which is not admitted for the
// learner, can check those that suit them, or none suits them; unspecified while
// it has tasks.
func (p pool) reason() v1.NoTasksReason {
	switch {
	case !p.empty():
		return v1.NoTasksReason_NO_TASKS_REASON_UNSPECIFIED
	case p.forAI:
		return v1.NoTasksReason_NO_TASKS_REASON_NEEDS_AI
	}
	return v1.NoTasksReason_NO_TASKS_REASON_NONE_FITS
}

// done says whether the skill's tasks are all done: the learner solved each
// task of the pool. An empty pool is not done.
func (p pool) done() bool { return !p.empty() && p.solved == p.tasks }

// passed says whether the skill's tasks are passed: each task of the pool has a
// try, and at more than half of them the try got the skill right. An empty
// pool is not passed.
func (p pool) passed() bool { return !p.empty() && p.tried == p.tasks && 2*p.right > p.tasks }

// passing is the pool of each skill of the modules current whose assessability
// is a verdict, by full ID: the one count that says whether a skill's tasks are
// passed, whether it has no tasks, how many it has and how many the learner
// solved.
type passing map[string]pool

// issues sets, in the summary of issues last by skill, TasksPassed of each
// skill whose tasks are passed or that has no tasks: the engine's rule "open"
// counts either as a prerequisite, and an empty pool gives none of its tasks.
func (p passing) issues(last map[string]engine.SkillIssue) {
	for skill, c := range p {
		if !c.passed() && !c.empty() {
			continue
		}
		issue := last[skill]
		issue.Skill, issue.TasksPassed = skill, true
		last[skill] = issue
	}
}

// state sets, in the state of the skill of the full ID, what its pool says of
// its tasks: whether they are passed, whether it has none and why, how many the pool
// holds and how many of them the learner solved. A skill with no pool counted
// keeps them unset.
func (p passing) state(skill string, state *v1.SkillState) {
	c, ok := p[skill]
	if !ok {
		return
	}
	state.TasksPassed, state.NoTasks, state.NoTasksReason = c.passed(), c.empty(), c.reason()
	state.PoolTasks, state.SolvedTasks = c.tasks, c.solved
}

// together is the pools of a module's skills taken together, each task once:
// how many tasks they hold, and how many of them the learner solved on any of
// the skills it is primary to. A task primary to two skills is in both their
// pools, so the sum of the pools is no count of the module's tasks.
type together struct {
	tasks, solved int32
}

// noReview is the review date of a skill mastered by its tasks alone, a moment
// that never comes: the zero date would be due at once. The model's own date
// reaches it only by a pause of 2⁶² seconds, which no stability of a learner's
// skill gives. The engine reads this very value too: its probe leaves the skill.
var noReview = learnermodel.ReviewDate{At: math.MaxInt64}

// byTasksAlone says whether sk is mastered by its tasks alone, as master marks
// it: the model itself has not mastered it.
func byTasksAlone(sk learnermodel.SkillReadout) bool { return sk.Mastered && sk.Review == noReview }

// master marks mastered, in read, each skill whose tasks are all done,
// whatever the model's evidence says of it: with the band of its pool, so that
// the engine holds it mastered for the queue at every band it has a task of it
// at; with a review that never comes; and with no cautious probability, which
// is the model's. A skill the model has mastered keeps what the model gives
// of it, and one with no practice gets a reading of its mastery alone, in the
// order of the IDs. A skill of a module that read does not hold is skipped.
// The anchor skills stay the model's, which counts them of its own state.
func (p passing) master(read *learnermodel.Readout) {
	for skill, c := range p {
		if !c.done() {
			continue
		}
		module := model.ModuleOfSkill(skill)
		i := slices.IndexFunc(read.Modules, func(m learnermodel.ModuleReadout) bool { return m.Module == module })
		if i < 0 {
			continue
		}
		skills := &read.Modules[i].Skills
		j, practised := slices.BinarySearchFunc(*skills, skill, func(r learnermodel.SkillReadout, id string) int { return strings.Compare(r.Skill, id) })
		if !practised {
			*skills = slices.Insert(*skills, j, learnermodel.SkillReadout{Skill: skill})
		}
		if sk := &(*skills)[j]; !sk.Mastered {
			sk.Mastered, sk.MasteryBand, sk.Review = true, c.band, noReview
		}
	}
}

// readModel reads the settled state at the moment at, as Model.Read does, with
// each skill whose tasks are all done by pass mastered: pass is counted of the
// attempts closed up to that moment. Every reading of the learner model in
// this package goes by it or by readModelBefore, so that the skill map, the
// cognitive map and its history, the indicators, the profile of abilities, the
// letter and the engine hold one rule of what is mastered.
func (s *Service) readModel(state model.Settled, at time.Time, engineModules []string, pass passing) (learnermodel.Readout, error) {
	read, err := s.model.Read(state, at, engineModules)
	if err != nil {
		return learnermodel.Readout{}, err
	}
	pass.master(&read)
	return read, nil
}

// readModelBefore reads the state of log at the moment, as Model.Before does,
// with each skill whose tasks are all done by pass mastered, as readModel does.
func (s *Service) readModelBefore(log model.Log, moment time.Time, engineModules []string, pass passing) (learnermodel.Readout, error) {
	read, err := s.model.Before(log, moment, engineModules)
	if err != nil {
		return learnermodel.Readout{}, err
	}
	pass.master(&read)
	return read, nil
}

// passedBefore is tasksPassed of current for a learner of category by the
// attempts of closed, the last closed first, closed before the moment, against
// graphs: the pools as they stood then, on the current versions.
func (s *Service) passedBefore(current []*modulepackage.Package, category formatv0.AgeCategory, closed []store.ClosedAttempt,
	graphs learnermodel.Graphs, moment time.Time) passing {
	return s.tasksPassed(current, category, firstTriesOf(closedBefore(closed, moment), graphs))
}

// tasksPassed is the passing of the skills of the modules current — each at
// its current version for the learner, each skill of its graph whose
// assessability is a verdict — for a learner of category, by the closed
// attempts f. A skill's pool is each task of the version that this deployment
// gives the learner and where the skill is primary in an item, the item's own
// or else the task's; its tasks are passed when each task of the pool has a try
// and at more than half of them the try got the skill right, and it has no
// tasks when the pool is empty. Of the same pool it counts the tasks the
// learner solved, each once. A task the deployment gives is one that suits the
// learner and that a tap answers, or AI admitted for the category on platform AI may check, the
// quota and the platform's limit aside, so that neither comes and goes with a
// day: a task the learner can never be given keeps no skill from passing by
// the others. The pool's band is the highest of the tasks that suit the
// learner, those platform AI may not check among them.
func (s *Service) tasksPassed(current []*modulepackage.Package, category formatv0.AgeCategory, f firstTries) passing {
	pass, _ := s.pools(current, category, f)
	return pass
}

// pools is tasksPassed of current for a learner of category by the closed
// attempts f, with the pools of each module's skills taken together, by module
// ID: a task the deployment gives counts once if it is in the pool of any of
// the module's skills, and once as solved if the learner solved it on any of
// them.
func (s *Service) pools(current []*modulepackage.Package, category formatv0.AgeCategory, f firstTries) (passing, map[string]together) {
	out, modules := passing{}, map[string]together{}
	for _, pkg := range current {
		id := pkg.View.Manifest.ID
		if pkg.View.SkillGraph != nil {
			for local, skill := range pkg.View.SkillGraph.Skills {
				if skill.Assessability == formatv0.SkillAssessabilityVerdict {
					out[model.SkillID(id, string(local))] = pool{}
				}
			}
		}
		for local, task := range pkg.View.Tasks {
			if !packages.Suits(pkg, task, category) {
				continue
			}
			band := taskBand(pkg, task)
			given := s.begins(pkg, task, category, "", true)
			pooled, solved := false, false
			for _, skill := range skillsOf(id, module.PrimarySkills(task)) {
				c, ok := out[skill]
				if !ok {
					continue
				}
				if band.Place > c.band.Place {
					c.band = band
				}
				if given {
					full := model.TaskID(id, local)
					tried, right := f.first(full, skill)
					c.tasks++
					if tried {
						c.tried++
					}
					if right {
						c.right++
					}
					if f.solved(full, skill) {
						c.solved++
						solved = true
					}
					pooled = true
				} else if forAI(pkg, task, category) {
					c.forAI = true
				}
				out[skill] = c
			}
			if pooled {
				m := modules[string(id)]
				m.tasks++
				if solved {
					m.solved++
				}
				modules[string(id)] = m
			}
		}
	}
	return out, modules
}

// taskBand is the band of the task of pkg, by its place in the manifest from 1;
// the zero BandRef of a band the manifest does not name.
func taskBand(pkg *modulepackage.Package, task formatv0.Task) learnermodel.BandRef {
	i := slices.IndexFunc(pkg.View.Manifest.Bands, func(b formatv0.Band) bool { return b.ID == task.Band })
	if i < 0 {
		return learnermodel.BandRef{}
	}
	return learnermodel.BandRef{Place: int32(i + 1), ID: string(task.Band)}
}
