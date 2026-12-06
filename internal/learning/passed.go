package learning

import (
	"maps"
	"slices"

	"github.com/altnovatrail/engine"
	learnermodel "github.com/altnovatrail/learner-model"
	"github.com/altnovatrail/module-kit/module"
	"github.com/altnovatrail/module-kit/modulepackage"
	v1 "github.com/altnovatrail/spec/contracts/novatrail/api/v1"
	"github.com/altnovatrail/spec/types/formatv0"

	"github.com/altnovatrail/api/internal/model"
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

// firstTries is, of each task the profile attempted, by its full ID, the
// tallies of its closed attempts, the last closed first. A template is one task,
// whichever instance an attempt got.
type firstTries map[string][]tally

// add takes the closed attempt of the task, by full ID, with its tally; the
// attempts come the last closed first.
func (f firstTries) add(task string, t tally) {
	f[task] = append(f[task], t)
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
		if tries[i] == nil {
			return true, false
		}
		if st, ok := tries[i][skill]; ok {
			return true, st.result.FirstRight == st.items
		}
	}
	return false, false
}

// firstTriesOf is the first tries of the closed attempts closed, the last
// closed first, against graphs.
func firstTriesOf(closed []store.ClosedAttempt, graphs learnermodel.Graphs) firstTries {
	f := firstTries{}
	for _, a := range closed {
		f.add(model.TaskID(formatv0.ModuleID(a.ModuleID), formatv0.TaskID(a.TaskID)), tallyOf(a, graphs))
	}
	return f
}

// pool is a skill's pool counted by the first tries: how many tasks it holds,
// how many of them have a try, and at how many the try got the skill right.
type pool struct{ tasks, tried, right int32 }

// empty says whether the skill has no tasks: the pool holds none.
func (p pool) empty() bool { return p.tasks == 0 }

// passed says whether the skill's tasks are passed: each task of the pool has a
// try, and at more than half of them the try got the skill right. An empty
// pool is not passed.
func (p pool) passed() bool { return !p.empty() && p.tried == p.tasks && 2*p.right > p.tasks }

// passing is the pool of each skill of the modules current whose assessability
// is a verdict, by full ID: the one count that says whether a skill's tasks are
// passed, whether it has no tasks, how many it has and how many have a try.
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
// its tasks: whether they are passed, whether it has none, how many the pool
// holds and how many of them have a try. A skill with no pool counted keeps
// them unset.
func (p passing) state(skill string, state *v1.SkillState) {
	c, ok := p[skill]
	if !ok {
		return
	}
	state.TasksPassed, state.NoTasks = c.passed(), c.empty()
	state.PoolTasks, state.AttemptedTasks = c.tasks, c.tried
}

// tasksPassed is the passing of the skills of the modules current — each at
// its current version for the learner, each skill of its graph whose
// assessability is a verdict — for a learner of category, by the first tries
// f. A skill's pool is each task of the version that this deployment gives the
// learner and where the skill is primary in an item, the item's own or else the
// task's; its tasks are passed when each task of the pool has a try and at more
// than half of them the try got the skill right, and it has no tasks when the
// pool is empty. A task the deployment gives is one that suits the learner and
// that AI admitted for the category on platform AI may check, the quota and the
// platform's limit aside, so that neither comes and goes with a day: a task the
// learner can never be given keeps no skill from passing by the others.
func (s *Service) tasksPassed(current []*modulepackage.Package, category formatv0.AgeCategory, f firstTries) passing {
	out := passing{}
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
			if !s.begins(pkg, task, category, "", true) {
				continue
			}
			for _, skill := range skillsOf(id, module.PrimarySkills(task)) {
				c, ok := out[skill]
				if !ok {
					continue
				}
				tried, right := f.first(model.TaskID(id, local), skill)
				c.tasks++
				if tried {
					c.tried++
				}
				if right {
					c.right++
				}
				out[skill] = c
			}
		}
	}
	return out
}
