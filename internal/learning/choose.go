package learning

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"connectrpc.com/connect/v2"

	"github.com/altnovatrail/engine"
	learnermodel "github.com/altnovatrail/learner-model"
	"github.com/altnovatrail/module-kit/modulepackage"
	"github.com/altnovatrail/module-kit/verdict"
	v1 "github.com/altnovatrail/spec/contracts/novatrail/api/v1"
	"github.com/altnovatrail/spec/contracts/novatrail/api/v1/apiv1connect"
	"github.com/altnovatrail/spec/types/formatv0"
	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/altnovatrail/api/internal/model"
	"github.com/altnovatrail/api/internal/packages"
	"github.com/altnovatrail/api/internal/quota"
	"github.com/altnovatrail/api/internal/rpc"
	"github.com/altnovatrail/api/internal/store"
)

// after is the close of an attempt or the end of a lesson run that a choice
// comes after, as what comes next; neither for "something else".
type after struct {
	attemptID *string
	runID     *string
}

// engineModules is the modules of the engine for a learner of category: those
// connected to the profile that have a current version for the learner, with
// that version, and which the deployment's list names; none solved on the sheet
// of a task from paper, whose tasks a model checks.
func (s *Service) engineModules(ctx context.Context, tx pgx.Tx, profileID string, category formatv0.AgeCategory) ([]*modulepackage.Package, error) {
	connected, err := store.ConnectedModules(ctx, tx, profileID)
	if err != nil {
		return nil, err
	}
	return s.engineOf(connected, category), nil
}

// engineOf is the modules of the engine of those connected, as engineModules
// gives them.
func (s *Service) engineOf(connected []store.ConnectedModule, category formatv0.AgeCategory) []*modulepackage.Package {
	var pkgs []*modulepackage.Package
	for _, c := range connected {
		if s.set.OnSheet(formatv0.ModuleID(c.ModuleID)) {
			continue
		}
		if pkg, ok := s.set.OfferedFor(formatv0.ModuleID(c.ModuleID), category); ok {
			pkgs = append(pkgs, pkg)
		}
	}
	return pkgs
}

// knows says whether a module of the engine has the skill, by its full ID: a
// skill of its graph, as the skill map names one.
func knows(pkgs []*modulepackage.Package, skill string) bool {
	for _, pkg := range pkgs {
		local, ok := strings.CutPrefix(skill, model.SkillID(pkg.View.Manifest.ID, ""))
		if ok && pkg.View.SkillGraph != nil {
			if _, ok := pkg.View.SkillGraph.Skills[formatv0.SkillID(local)]; ok {
				return true
			}
		}
	}
	return false
}

// errNoChoice is a choice the engine could not make of what api gave it — the
// learner model or the engine refusing the input, a task the model cannot
// describe —, which is no failure of the database: an answer that closes gives
// no choice for it, and app asks "something else".
type errNoChoice struct{ err error }

func (e *errNoChoice) Error() string { return "learning: no choice: " + e.err.Error() }
func (e *errNoChoice) Unwrap() error { return e.err }

// choose asks the engine what comes next for the profile, a learner of
// category, on the route to AI the request names — the own key of ownKey when
// it names a provider, or platform AI —, on the modules of the engine pkgs, at
// now, in the scope sc — the skill chosen, on the skill map or as a module's
// task skill, when there is one, and the module whose tasks alone it is among,
// when it names one —, and writes the choice with all a replay needs, nothing
// to give too. The engine gets only the tasks and lessons the learner may begin
// by that route; in a module's scope, pkgs holds that module alone, and the
// engine gets neither its lessons nor an open run, so that it gives a task or
// nothing. Nothing to give says why when AI that is not admitted or closed left
// a task out of the pool or kept an open run waiting, and nothing for another
// reason. The profile's state is settled, unless settled is the state its
// close settled earlier in tx, which nothing has written evidence since. A
// choice across the modules reads the goal for the tutor, and so checks its end
// first, as a choice does after evidence written.
func (s *Service) choose(ctx context.Context, tx pgx.Tx, profileID string, category formatv0.AgeCategory, ownKey string, pkgs []*modulepackage.Package, sc store.Scope, now time.Time, by after, settled *model.Settled) (*v1.EngineChoice, error) {
	if settled == nil {
		fresh, err := s.model.Settle(ctx, tx, profileID, now)
		if err != nil {
			return nil, err
		}
		settled = &fresh
	}
	if sc == (store.Scope{}) || settled.Written > 0 {
		if err := s.endGoal(ctx, tx, profileID, settled, now); err != nil {
			return nil, err
		}
	}
	// The AI closed to a new task leaves the pool of the tasks a tap answers.
	admitted, closed, err := s.aiClosed(ctx, tx, profileID, category, ownKey, now)
	if err != nil {
		return nil, err
	}
	limited := !admitted || closed != nil
	in, narrowed, held, err := s.engineInput(ctx, tx, profileID, category, ownKey, closed == nil, pkgs, *settled, now)
	if err != nil {
		return nil, err
	}
	in.MapSkill = sc.Skill
	if sc.Module != "" {
		// The engine gives an open run's lesson whatever lessons it got; a run that
		// waits keeps no task of the module back.
		for i := range in.Modules {
			in.Modules[i].Lessons = nil
		}
		in.Runs = slices.DeleteFunc(in.Runs, func(r engine.Run) bool { return r.End == engine.RunOpen })
		held = false
	}
	narrowed = narrowed || held
	if sc == (store.Scope{}) {
		if err := s.towardGoal(ctx, tx, profileID, pkgs, now, &in); err != nil {
			return nil, err
		}
	}
	c, err := engine.Choose(in)
	if s.chosen != nil {
		s.chosen(in, c)
	}
	if err != nil {
		return nil, &errNoChoice{err}
	}
	row, err := s.choiceRow(c, in.Goal, pkgs, *settled, category, sc, limited, by)
	if err != nil {
		return nil, &errNoChoice{err}
	}
	if in.Goal != "" {
		row.AcrossChoices = &in.Summary.AcrossChoices
	}
	row.NotAdmitted = row.Kind == "nothing" && narrowed
	if row.NotAdmitted {
		row.Closed, row.NextDay = closedCause(admitted, closed)
	}
	id, err := store.WriteChoice(ctx, tx, profileID, row, now)
	if err != nil {
		return nil, err
	}
	return madeChoice(store.MadeChoice{ID: id, Kind: row.Kind, NotAdmitted: row.NotAdmitted, Closed: row.Closed, NextDay: row.NextDay,
		GoalItem: row.GoalItem}, true), nil
}

// engineInput is what the engine reads of the profile at now, on the modules
// of the engine pkgs, its state settled, by the route of ownKey with the AI
// open or not: each module with its pool and its lessons (candidates), the
// profile's records (history), and the readout, with each skill whose tasks
// are all done by those records mastered: the engine holds it mastered for the
// queue and gives it as no repetition. It says too whether a
// task was left out of a pool, and whether a run waits, only for AI that is not
// admitted or closed. The model refusing the state, or a task it cannot
// describe, is errNoChoice.
func (s *Service) engineInput(ctx context.Context, tx pgx.Tx, profileID string, category formatv0.AgeCategory, ownKey string, aiOpen bool, pkgs []*modulepackage.Package, settled model.Settled, now time.Time) (in engine.Input, narrowed, held bool, err error) {
	ids := make([]string, len(pkgs))
	current := map[string]*modulepackage.Package{}
	for i, pkg := range pkgs {
		ids[i] = string(pkg.View.Manifest.ID)
		current[ids[i]] = pkg
	}
	in = engine.Input{Time: now.Unix()}
	graphs := s.model.Graphs(ids)
	for _, pkg := range pkgs {
		m, left, err := s.candidates(pkg, graphs[string(pkg.View.Manifest.ID)].Graph, category, ownKey, aiOpen)
		if err != nil {
			return engine.Input{}, false, false, &errNoChoice{err}
		}
		in.Modules, narrowed = append(in.Modules, m), narrowed || left
	}
	held, pass, err := s.history(ctx, tx, profileID, category, ownKey, aiOpen, current, graphs, settled, &in)
	if err != nil {
		return engine.Input{}, false, false, err
	}
	if in.Readout, err = s.readModel(settled, now, ids, pass); err != nil {
		return engine.Input{}, false, false, &errNoChoice{err}
	}
	return in, narrowed, held, nil
}

// towardGoal gives the engine what the rule of the goal for the tutor reads in a
// choice across the modules, made at now on the modules of the engine pkgs: the
// profile's goal, and, with one, the area of each skill of each module, from
// skill_areas of its package, and the count of the choices across the modules
// before now, which the record keeps for a replay; its goal a replay reads from
// the journal through the record's last evidence. With no goal the engine gets
// neither the areas nor a count, which it would not read, and the choice is the
// one it made with no rule of the goal.
func (s *Service) towardGoal(ctx context.Context, tx pgx.Tx, profileID string, pkgs []*modulepackage.Package, now time.Time, in *engine.Input) error {
	goal, ok, err := store.GoalOf(ctx, tx, profileID)
	if err != nil || !ok {
		return err
	}
	if in.Summary.AcrossChoices, err = store.AcrossChoices(ctx, tx, profileID, now); err != nil {
		return err
	}
	withGoal(in, goal.Area, pkgs)
	return nil
}

// withGoal gives the engine the goal for the tutor, its area, and the area of
// each skill of each of the modules of the engine pkgs, from skill_areas of its
// package: in.Modules holds pkgs, in their order.
func withGoal(in *engine.Input, area string, pkgs []*modulepackage.Package) {
	in.Goal = area
	for i, pkg := range pkgs {
		module := pkg.View.Manifest.ID
		for _, skill := range slices.Sorted(maps.Keys(pkg.View.SkillAreas)) {
			in.Modules[i].Areas = append(in.Modules[i].Areas,
				engine.SkillArea{Skill: model.SkillID(module, string(skill)), Area: string(pkg.View.SkillAreas[skill])})
		}
	}
}

// aiClosed says whether the AI that checks the tasks is admitted on the route
// of ownKey for a learner of category, and, on platform AI, what closes it to a
// new task at now: its provider's limit, or a family day with no room left for
// a typical task of handwriting, so that the engine gives no task its start
// refuses by the quota. Neither the
// quota nor the limit closes an own key, so on it nothing to give says "not
// admitted" alone.
func (s *Service) aiClosed(ctx context.Context, tx pgx.Tx, profileID string, category formatv0.AgeCategory, ownKey string, now time.Time) (bool, *v1.Outcome, error) {
	admitted := s.readsAdmitted(category, ownKey)
	if !admitted || ownKey != "" {
		return admitted, nil, nil
	}
	closed, err := s.closedTo(ctx, tx, profileID, quota.TypicalHandwriting, now)
	return admitted, closed, err
}

// choiceKinds is each kind of a choice of the schema in the contract's words.
var choiceKinds = map[string]v1.ChoiceKind{
	"task":   v1.ChoiceKind_CHOICE_KIND_TASK,
	"lesson": v1.ChoiceKind_CHOICE_KIND_LESSON,
}

// candidates is the module of pkg as the engine gets it: the graph of its
// current version, its pool — the tasks that suit the learner and that this
// code begins by the route of ownKey, each with the traps of its items' checks
// — and its lessons that suit the learner whole and whose every task segment
// this code begins by that route, so that the engine gives nothing a beginning
// by the same route refuses. A segment whose task is stopped keeps no lesson
// out: its run goes past it. It says too whether a task was left out of the
// pool only for AI that is not admitted or closed to read it; an open run that
// waits says so in history.
func (s *Service) candidates(pkg *modulepackage.Package, graph learnermodel.Graph, category formatv0.AgeCategory, ownKey string, aiOpen bool) (engine.Module, bool, error) {
	m := engine.Module{Graph: graph}
	narrowed := false
	for _, id := range slices.Sorted(maps.Keys(pkg.View.Tasks)) {
		task := pkg.View.Tasks[id]
		if !s.begins(pkg, task, category, ownKey, aiOpen) {
			narrowed = narrowed || s.forAI(pkg, task, category)
			continue
		}
		described, err := model.Describe(pkg, task)
		if err != nil {
			return engine.Module{}, false, err
		}
		m.Pool = append(m.Pool, engine.Candidate{Task: described, Traps: itemTraps(pkg, task)})
	}
	module := pkg.View.Manifest.ID
	for _, id := range slices.Sorted(maps.Keys(pkg.View.Lessons)) {
		lesson := pkg.View.Lessons[id]
		if !lessonSuits(pkg, lesson, category) {
			continue
		}
		l := engine.Lesson{ID: lessonID(module, id), Skills: skillsOf(module, lesson.Skills)}
		whole := true
		for _, seg := range lesson.Segments {
			if seg.Task == nil {
				continue
			}
			task := pkg.View.Tasks[*seg.Task]
			// One stopped stays among them: engine reads a lesson's tasks for their bands
			// alone, which are the author's, whatever the run goes past.
			if !s.stopped(pkg, task.ID) && !s.begins(pkg, task, category, ownKey, aiOpen) {
				whole = false
				break
			}
			described, err := model.Describe(pkg, task)
			if err != nil {
				return engine.Module{}, false, err
			}
			l.Tasks = append(l.Tasks, described)
		}
		if whole {
			m.Lessons = append(m.Lessons, l)
		}
	}
	return m, narrowed, nil
}

// stopped says whether the task of pkg, by its local ID, is stopped, at whatever
// version of its module: it is given to nobody.
func (s *Service) stopped(pkg *modulepackage.Package, id formatv0.TaskID) bool {
	return s.stops.Has(string(pkg.View.Manifest.ID), string(id))
}

// fits says whether the task of pkg may be given to a learner of category,
// whatever checks it: one that suits the learner and is not stopped.
func (s *Service) fits(pkg *modulepackage.Package, task formatv0.Task, category formatv0.AgeCategory) bool {
	return packages.Suits(pkg, task, category) && !s.stopped(pkg, task.ID)
}

// begins says whether this code begins the task of pkg for a learner of
// category now, by the own key of ownKey when it names a provider, as a
// beginning by that route would: one that fits the learner and that a tap
// answers or AI may check, and, while the AI is closed to a new task, only one
// a tap answers. The
// pool, the lessons and the open runs the engine gets all go by it.
func (s *Service) begins(pkg *modulepackage.Package, task formatv0.Task, category formatv0.AgeCategory, ownKey string, aiOpen bool) bool {
	return s.fits(pkg, task, category) && s.admitted(pkg, task, category, ownKey) && (aiOpen || s.tapped(pkg, task))
}

// forAI says whether a task that does not begin is left out only for AI that is
// not admitted or closed to read it: one that fits the learner, on a sheet
// tutor reads.
func (s *Service) forAI(pkg *modulepackage.Package, task formatv0.Task, category formatv0.AgeCategory) bool {
	return s.fits(pkg, task, category) && sheetRead(task)
}

// nextTask is the task of the first task segment of the lesson that the run is
// not past, by its segments; none when it is past every one, and waits only for
// "lesson done".
func nextTask(lesson formatv0.Lesson, segments runSegments) (formatv0.TaskID, bool) {
	for i, seg := range lesson.Segments {
		if seg.Task != nil && !segments.past(i+1) {
			return *seg.Task, true
		}
	}
	return "", false
}

// waits says whether the open run runID of the lesson of pkg waits, for a
// learner of category on the route of ownKey with the AI open or not: whether
// this code does not begin the task of its next task segment now; and whether
// that is only for AI that is not admitted or closed. A lesson whose every task
// segment begins, or is stopped, asks the database nothing.
func (s *Service) waits(ctx context.Context, tx pgx.Tx, profileID, runID string, pkg *modulepackage.Package, lesson formatv0.Lesson, category formatv0.AgeCategory, ownKey string, aiOpen bool) (wait, byAI bool, err error) {
	if !slices.ContainsFunc(lesson.Segments, func(seg formatv0.Segment) bool {
		return seg.Task != nil && !s.stopped(pkg, *seg.Task) && !s.begins(pkg, pkg.View.Tasks[*seg.Task], category, ownKey, aiOpen)
	}) {
		return false, false, nil
	}
	segments, err := s.segmentsOf(ctx, tx, profileID, runID, pkg, lesson)
	if err != nil {
		return false, false, err
	}
	id, ok := nextTask(lesson, segments)
	if !ok {
		return false, false, nil
	}
	task := pkg.View.Tasks[id]
	wait = !s.begins(pkg, task, category, ownKey, aiOpen)
	return wait, wait && s.forAI(pkg, task, category), nil
}

// withoutLesson leaves the lesson of a run that waits out of the lessons the
// engine gets, so that it gives the lesson by none of its branches: one on the
// current version whose every segment begins would give the run that waits, on
// a package before, again. Out of the lessons, it holds back none of the
// author's order that come after it, as the engine reads them: the run on a
// package before is a rare case, and its lesson waits with it.
func withoutLesson(in *engine.Input, lesson string) {
	for i := range in.Modules {
		in.Modules[i].Lessons = slices.DeleteFunc(in.Modules[i].Lessons, func(l engine.Lesson) bool { return l.ID == lesson })
	}
}

// itemTraps is the traps of the trap values of each item's checks, by full ID.
func itemTraps(pkg *modulepackage.Package, task formatv0.Task) []engine.ItemTraps {
	var out []engine.ItemTraps
	for i, item := range task.Items {
		var traps []string
		for _, slot := range verdict.AnswerSlots(item) {
			for _, v := range slot.Check.TrapValues {
				traps = append(traps, string(pkg.View.Manifest.ID)+"/trap/"+string(v.Trap))
			}
		}
		if len(traps) > 0 {
			slices.Sort(traps)
			out = append(out, engine.ItemTraps{Place: int32(i + 1), Traps: slices.Compact(traps)})
		}
	}
	return out
}

// skillsOf is the full IDs of a module's skills.
func skillsOf(module formatv0.ModuleID, ids []formatv0.SkillID) []string {
	out := make([]string, len(ids))
	for i, id := range ids {
		out[i] = model.SkillID(module, string(id))
	}
	return out
}

// translated is the skills of a module of the engine as the graph of its
// current version names them: a skill it retired goes to those that replaced
// it, and one it does not know to none — the skills of a run or an attempt on a
// package before.
func translated(graphs learnermodel.Graphs, skills []string) []string {
	var out []string
	for _, skill := range skills {
		mg, ok := graphs[model.ModuleOfSkill(skill)]
		if !ok || !mg.Current {
			continue
		}
		if _, ok := slices.BinarySearchFunc(mg.Graph.Skills, skill, func(s learnermodel.Skill, id string) int { return strings.Compare(s.ID, id) }); ok {
			out = append(out, skill)
			continue
		}
		if i, ok := slices.BinarySearchFunc(mg.Graph.Retired, skill, func(r learnermodel.RetiredSkill, id string) int { return strings.Compare(r.ID, id) }); ok {
			out = append(out, mg.Graph.Retired[i].ReplacedBy...)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// runEndsOf is each end reason of a lesson run of the schema in the engine's
// words; an open run's is the zero.
var runEndsOf = map[string]engine.RunEnd{
	store.RunPassed:      engine.RunPassed,
	store.RunUnchecked:   engine.RunUnchecked,
	store.RunNotSuitable: engine.RunNotSuitable,
	store.RunAbandoned:   engine.RunAbandoned,
}

// history fills in what the engine reads of the profile's records, in the
// modules of the engine ids: its lesson runs, its last closed attempt, and the
// summary of what was handed out. Skills of a package before are named as the
// current versions name them, and a run whose package left the image takes its
// lesson's skills from the current version, which holds the lesson by its ID.
// An attempt closed whose evidence settled, a look, wrote nowhere has the
// evidence it folded. One whose verdicts are by a wrong key (ClosedAttempt.Cut)
// is no try and gives a skill no last result; as the profile's last attempt it
// stays, with no result, so that nothing is worked on after it.
//
// An open run whose next task segment this code does not begin now, for a
// learner of category on the route of ownKey with the AI open or not (begins),
// waits: the engine gets neither it nor its lesson, which it would give by its
// first branch however the lessons it got leave it out. Once the segment begins
// again, the engine gets the run again. A run on a package the image does not
// give is no such run: opened, it ends "unchecked". history says too whether a
// run waits only for AI that is not admitted or closed, so that nothing to give
// says why, and gives the pools of the skills it counted the tasks passed by.
func (s *Service) history(ctx context.Context, tx pgx.Tx, profileID string, category formatv0.AgeCategory, ownKey string, aiOpen bool, current map[string]*modulepackage.Package, graphs learnermodel.Graphs, settled model.Settled, in *engine.Input) (bool, passing, error) {
	runs, err := store.ProfileRuns(ctx, tx, profileID)
	if err != nil {
		return false, nil, err
	}
	held := false
	for _, r := range runs {
		if current[r.ModuleID] == nil {
			continue
		}
		pkg, ok := s.set.Packages[formatv0.Digest(r.PackageDigest)]
		if !ok {
			pkg = current[r.ModuleID]
		}
		lesson, ok := lessonOf(pkg, r.LessonID)
		if !ok {
			continue
		}
		run := engine.Run{Lesson: r.LessonID, Skills: translated(graphs, skillsOf(pkg.View.Manifest.ID, lesson.Skills))}
		if r.EndReason != nil {
			run.End, run.EndedAt = runEndsOf[*r.EndReason], r.EndedAt.Unix()
		} else if s.set.Status(formatv0.Digest(r.PackageDigest)) == packages.Given {
			// A run on a package the image does not give goes to the engine as it is:
			// opened, it ends "unchecked".
			wait, byAI, err := s.waits(ctx, tx, profileID, r.ID, pkg, lesson, category, ownKey, aiOpen)
			if err != nil {
				return false, nil, err
			}
			if wait {
				held = held || byAI
				withoutLesson(in, r.LessonID)
				continue
			}
		}
		in.Runs = append(in.Runs, run)
	}

	closed, err := s.model.ClosedAttempts(ctx, tx, profileID, "")
	if err != nil {
		return false, nil, err
	}
	last := map[string]engine.SkillIssue{}
	firsts := firstTries{}
	for i, a := range settled.Closed(closed) {
		task := model.TaskID(formatv0.ModuleID(a.ModuleID), formatv0.TaskID(a.TaskID))
		var results []engine.SkillResult
		if !a.Cut {
			t := tallyOf(a, graphs)
			firsts.add(task, t, a.CloseReason == closeCorrect)
			results = t.results()
		}
		if i == 0 {
			in.Last, in.HasLast = engine.Last{Task: task, Left: a.CloseReason == closeLeft, UsedUp: a.CloseReason == closeUsedUp, Results: results}, true
			if a.LessonID != nil {
				in.Last.Lesson, in.Last.InLesson = *a.LessonID, true
			}
		}
		code := engine.ReasonUnspecified
		if a.ReasonCode != nil {
			code = engine.ReasonCode(*a.ReasonCode)
		}
		for _, r := range results {
			if _, seen := last[r.Skill]; !seen {
				last[r.Skill] = engine.SkillIssue{Skill: r.Skill, LastCode: code, LastResult: r, HasLast: true}
			}
		}
	}
	issued, err := store.IssuedSkills(ctx, tx, profileID)
	if err != nil {
		return false, nil, err
	}
	for _, is := range issued {
		for _, skill := range translated(graphs, []string{is.Skill}) {
			issue := last[skill]
			issue.Skill = skill
			if !issue.Issued || is.At.Unix() > issue.LastIssued {
				issue.LastIssued, issue.Issued = is.At.Unix(), true
			}
			last[skill] = issue
		}
	}
	pass := s.tasksPassed(slices.Collect(maps.Values(current)), category, firsts)
	pass.issues(last)
	for _, skill := range slices.Sorted(maps.Keys(last)) {
		in.Summary.Skills = append(in.Summary.Skills, last[skill])
	}
	counts, err := store.ChoicesByModule(ctx, tx, profileID)
	if err != nil {
		return false, nil, err
	}
	for _, c := range counts {
		in.Summary.Modules = append(in.Summary.Modules, engine.ModuleChoices{Module: c.ModuleID, Choices: c.Choices})
	}
	solutions, err := store.SolutionsSent(ctx, tx, profileID)
	if err != nil {
		return false, nil, err
	}
	for _, sol := range solutions {
		in.Summary.Tasks = append(in.Summary.Tasks, engine.TaskSolution{
			Task: model.TaskID(formatv0.ModuleID(sol.ModuleID), formatv0.TaskID(sol.TaskID)), SolutionSentAt: sol.At.Unix()})
	}
	return held, pass, nil
}

// choiceRow is the row of the engine's choice c, made on the modules of the
// engine pkgs, the goal it got and the settled state, with what a replay needs:
// of a task or a lesson, its module, package and what it hands out, and, toward
// the goal, the goal's area it leads to; of nothing to give, none of them.
func (s *Service) choiceRow(c engine.Choice, goal string, pkgs []*modulepackage.Package, settled model.Settled, category formatv0.AgeCategory, sc store.Scope, limited bool, by after) (store.NewChoice, error) {
	row := store.NewChoice{
		Kind: "nothing", ReasonCode: int(c.Reason), MapSkill: sc.Skill, ScopeModule: sc.Module, AgeCategory: string(category), PoolLimited: limited,
		Mark: s.model.Mark(), EngineVersion: s.engine, LastSeq: settled.LastSeq,
		AfterAttemptID: by.attemptID, AfterLessonRunID: by.runID,
	}
	if settled.Grade.Known {
		grade := int(settled.Grade.Value)
		row.Grade = &grade
	}
	if c.Kind == engine.ChoiceTask || c.Kind == engine.ChoiceLesson {
		pkg, kind, local, skills := chosenIn(pkgs, c)
		if pkg == nil {
			return store.NewChoice{}, fmt.Errorf("learning: the engine chose %s, which no module of the engine has", c.ID)
		}
		row.Kind, row.ModuleID, row.PackageDigest, row.IssuedSkills = kind, string(pkg.View.Manifest.ID), string(pkg.Digest), skills
		if kind == "task" {
			row.TaskID = local
		} else {
			row.LessonID = local
		}
	}
	var err error
	if row.GoalItem, err = goalItemOf(c, goal); err != nil {
		return store.NewChoice{}, err
	}
	// The graphs the learner model and the engine got: of the modules of the
	// journal and of the engine, by the digests of their current versions.
	seen := map[string]bool{}
	for id, mg := range settled.Graphs {
		if mg.Current {
			seen[id] = true
		}
	}
	for _, p := range pkgs {
		seen[string(p.View.Manifest.ID)] = true
		row.EngineDigests = append(row.EngineDigests, string(p.Digest))
	}
	for _, id := range slices.Sorted(maps.Keys(seen)) {
		if current, ok := s.set.Current(formatv0.ModuleID(id)); ok {
			row.Digests = append(row.Digests, string(current.Digest))
		}
	}
	slices.Sort(row.EngineDigests)
	return row, nil
}

// goalItemOf is the goal's area the engine got, which its choice c toward the
// goal leads to, as the goal held it; none beside any other reason code.
func goalItemOf(c engine.Choice, goal string) (*store.GoalItem, error) {
	if c.Reason != engine.ReasonToGoal {
		return nil, nil
	}
	if goal == "" {
		return nil, fmt.Errorf("learning: the engine chose toward the goal with no goal")
	}
	return &store.GoalItem{Area: goal}, nil
}

// primarySkills is the primary skills of the task and of its items, by full ID:
// what a choice of it hands out.
func primarySkills(module formatv0.ModuleID, task formatv0.Task) []string {
	skills := skillsOf(module, task.Skills.Primary)
	for _, item := range task.Items {
		if item.Skills != nil {
			skills = append(skills, skillsOf(module, item.Skills.Primary)...)
		}
	}
	slices.Sort(skills)
	return slices.Compact(skills)
}

// nextChoice is the engine's choice that comes next after a close or the end of
// a run, on the route to AI of ownKey that the request names, in the scope it
// keeps: after the end of a run, the tasks of the lesson's module; after a
// close, the scope of the choice the attempt began by. A module's scope takes
// the module's task skill as it is now; one the module lost since is the
// tutor's choice again, and a module disconnected or with no version for the
// learner gives the engine no module, so nothing to give, with no outcome. A
// choice the engine could not make of its input gives none, and app offers
// Home, so that the answer that closes is not refused for it. settled is as
// choose takes it.
func (s *Service) nextChoice(ctx context.Context, tx pgx.Tx, profileID string, category formatv0.AgeCategory, ownKey string, now time.Time, by after, settled *model.Settled) (*v1.EngineChoice, error) {
	var sc store.Scope
	var err error
	if by.runID != nil {
		sc.Module, err = store.RunModule(ctx, tx, profileID, *by.runID)
	} else {
		sc, err = store.HeldScope(ctx, tx, profileID, *by.attemptID)
	}
	if err != nil {
		return nil, err
	}
	connected, err := store.ConnectedModules(ctx, tx, profileID)
	if err != nil {
		return nil, err
	}
	pkgs := s.engineOf(connected, category)
	if sc.Module != "" {
		pkg, skill, ok := scoped(connected, pkgs, sc.Module)
		pkgs, sc.Skill = nil, skill
		if ok {
			pkgs = []*modulepackage.Package{pkg}
		}
	} else if sc.Skill != "" && !knows(pkgs, sc.Skill) {
		// The module of the skill was disconnected, or lost its version, since.
		sc.Skill = ""
	}
	c, err := s.choose(ctx, tx, profileID, category, ownKey, pkgs, sc, now, by, settled)
	if none := (*errNoChoice)(nil); errors.As(err, &none) {
		return nil, nil
	}
	return c, err
}

// scoped is the module of the engine pkgs of the ID module, of the modules
// connected, with its task skill when its current graph has it; none when the
// module is not one of the engine.
func scoped(connected []store.ConnectedModule, pkgs []*modulepackage.Package, module string) (*modulepackage.Package, string, bool) {
	i := slices.IndexFunc(pkgs, func(p *modulepackage.Package) bool { return string(p.View.Manifest.ID) == module })
	if i < 0 {
		return nil, "", false
	}
	pkg := []*modulepackage.Package{pkgs[i]}
	for _, c := range connected {
		if c.ModuleID == module && c.TaskSkill != "" && knows(pkg, c.TaskSkill) {
			return pkgs[i], c.TaskSkill, true
		}
	}
	return pkgs[i], "", true
}

// madeChoice is a choice written, as its answer gives it: nothing to give with
// no ID; none when there is no choice, as when the engine could not make one.
func madeChoice(c store.MadeChoice, found bool) *v1.EngineChoice {
	switch {
	case !found:
		return nil
	case c.Kind == "nothing":
		return nothing(c)
	}
	out := &v1.EngineChoice{ChoiceId: c.ID, Kind: choiceKinds[c.Kind]}
	switch {
	case c.GoalItem == nil:
	case c.GoalItem.Area != "":
		out.GoalItem = &v1.GoalItem{Item: &v1.GoalItem_Area{Area: c.GoalItem.Area}}
	default:
		out.GoalItem = &v1.GoalItem{Item: &v1.GoalItem_Skill{Skill: c.GoalItem.Skill}}
	}
	return out
}

// ChooseNext is the learner's ask for what comes next, under its idempotency
// key: the open attempt is closed "left" — or as the check of a request would
// close it — and the engine chooses, on the route to AI the request names by
// own_key_provider, as BeginAttempt by the same route would begin a task. With
// a module, Solve, it chooses among the module's tasks alone, on the module's
// task skill when it has one; with a skill, on that skill among all the
// modules; with neither, as it leads. A module not connected, or a skill that
// no module of the engine has, is "not found", a module with no current version
// for the learner is refused so, and nothing is closed; a module solved on the
// sheet, a module and a skill both named, and a provider named for a learner
// who is not an adult are refused. The answer, the choice, is what the key's
// record holds: a repeat gets the same choice.
func (l *LearningService) ChooseNext(ctx context.Context, req *v1.ChooseNextRequest) (*v1.ChooseNextResponse, error) {
	s, err := l.s.load(ctx)
	if err != nil {
		return nil, err
	}
	category, err := s.learner(ctx, req.GetProfileId())
	if err != nil {
		return nil, err
	}
	if err := ownKeyFits(ctx, category, req.GetOwnKeyProvider() != ""); err != nil {
		return nil, err
	}
	module := req.GetModuleId()
	switch {
	case module != "" && req.GetSkill() != "":
		return nil, rpc.Malformed("skill")
	case module != "" && s.set.OnSheet(formatv0.ModuleID(module)):
		return nil, rpc.Malformed("module_id")
	}
	profileID := req.GetProfileId()
	answer, err := rpc.Once(ctx, s.db, rpc.Key{Method: apiv1connect.LearningServiceChooseNextProcedure}, req,
		func(tx pgx.Tx, _ string) (*v1.ChooseNextResponse, store.KeyTarget, error) {
			now := s.clock()
			connected, err := store.ConnectedModules(ctx, tx, profileID)
			if err != nil {
				return nil, store.KeyTarget{}, err
			}
			pkgs := s.engineOf(connected, category)
			sc := store.Scope{Skill: req.GetSkill(), Module: module}
			switch {
			case module != "":
				pkg, skill, ok := scoped(connected, pkgs, module)
				if !ok {
					return nil, store.KeyTarget{}, s.unscoped(ctx, connected, module)
				}
				pkgs, sc.Skill = []*modulepackage.Package{pkg}, skill
			case sc.Skill != "" && !knows(pkgs, sc.Skill):
				return nil, store.KeyTarget{}, store.ErrNotFound
			}
			if err := s.leave(ctx, tx, profileID, now); err != nil {
				return nil, store.KeyTarget{}, err
			}
			choice, err := s.choose(ctx, tx, profileID, category, req.GetOwnKeyProvider(), pkgs, sc, now, after{}, nil)
			if err != nil {
				return nil, store.KeyTarget{}, err
			}
			return &v1.ChooseNextResponse{Choice: choice}, store.KeyTarget{ProfileID: profileID}, nil
		})
	if err != nil {
		return nil, refused(ctx, err)
	}
	return answer, nil
}

// unscoped is why a module is none of the engine's: not connected, "not found",
// or with no current version for the learner.
func (s *Service) unscoped(ctx context.Context, connected []store.ConnectedModule, module string) error {
	if !slices.ContainsFunc(connected, func(c store.ConnectedModule) bool { return c.ModuleID == module }) {
		return store.ErrNotFound
	}
	return rpc.Refuse(ctx, connect.CodeFailedPrecondition, v1.Cause_CAUSE_NO_CURRENT_VERSION)
}

// chosenIn is the package of the modules of the engine pkgs that holds what the
// engine chose, with the choice's kind in the schema's words, its local ID, and
// the skills it hands out; no package when none holds it, which the engine's
// rule never gives: it chooses from the pool and the lessons alone.
func chosenIn(pkgs []*modulepackage.Package, c engine.Choice) (pkg *modulepackage.Package, kind, local string, skills []string) {
	for _, p := range pkgs {
		module := p.View.Manifest.ID
		if id, ok := strings.CutPrefix(c.ID, model.TaskID(module, "")); ok && c.Kind == engine.ChoiceTask {
			if task, ok := p.View.Tasks[formatv0.TaskID(id)]; ok {
				return p, "task", id, primarySkills(module, task)
			}
		}
		if lesson, ok := lessonOf(p, c.ID); ok && c.Kind == engine.ChoiceLesson {
			return p, "lesson", string(lesson.ID), skillsOf(module, lesson.Skills)
		}
	}
	return nil, "", "", nil
}

// nothing is the choice c of nothing to give: when the closed AI left a task the
// code would begin with it out of the pool, or kept an open run waiting, with
// the outcome that says why — "not admitted", "quota" with when the next family
// day begins, or "platform limit"; with none for another reason. A choice not
// admitted that keeps no cause is "not admitted".
func nothing(c store.MadeChoice) *v1.EngineChoice {
	out := &v1.EngineChoice{Kind: v1.ChoiceKind_CHOICE_KIND_NOTHING}
	if !c.NotAdmitted {
		return out
	}
	switch c.Closed {
	case store.NothingQuota:
		out.Outcome = &v1.Outcome{Cause: v1.Cause_CAUSE_QUOTA}
		if c.NextDay != nil {
			out.Outcome.NextFamilyDay = timestamppb.New(*c.NextDay)
		}
	case store.NothingPlatformLimit:
		out.Outcome = &v1.Outcome{Cause: v1.Cause_CAUSE_PLATFORM_LIMIT}
	default:
		out.Outcome = &v1.Outcome{Cause: v1.Cause_CAUSE_NOT_ADMITTED}
	}
	return out
}

// closedCause is how a choice of nothing to give keeps why the AI was closed: by
// the admission, or by what closed platform AI, with when the next family day
// begins beside the quota.
func closedCause(admitted bool, closed *v1.Outcome) (string, *time.Time) {
	switch {
	case !admitted:
		return store.NothingNotAdmitted, nil
	case closed.GetCause() == v1.Cause_CAUSE_QUOTA:
		next := closed.GetNextFamilyDay().AsTime()
		return store.NothingQuota, &next
	case closed.GetCause() == v1.Cause_CAUSE_PLATFORM_LIMIT:
		return store.NothingPlatformLimit, nil
	}
	return store.NothingNotAdmitted, nil
}
