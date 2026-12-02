package learning_test

import (
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/altnovatrail/engine"
	learnermodel "github.com/altnovatrail/learner-model"
	v1 "github.com/altnovatrail/spec/contracts/novatrail/api/v1"
	"github.com/google/uuid"
	"google.golang.org/protobuf/proto"

	"github.com/altnovatrail/api/internal/config"
	"github.com/altnovatrail/api/internal/learning"
	"github.com/altnovatrail/api/internal/store"
)

// inputs is each input the engine chose on, and what it chose, in order.
type inputs struct {
	mu    sync.Mutex
	calls []chosenOn
}

type chosenOn struct {
	in engine.Input
	c  engine.Choice
}

func (s *inputs) see(in engine.Input, c engine.Choice) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, chosenOn{in, c})
}

func (s *inputs) last() chosenOn {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls[len(s.calls)-1]
}

// The items of the goal of the tests: the skill adding, then the area of every
// skill of the module choices, which names none.
var (
	toAdding  = &v1.GoalItem{Item: &v1.GoalItem_Skill{Skill: module + "/skill/adding"}}
	toNumbers = &v1.GoalItem{Item: &v1.GoalItem_Area{Area: "numbers"}}
)

// goalWorld is the world whose engine's inputs seen holds, with a learner whose
// child is past the module's trial series and its placement — six tasks solved,
// each begun by a choice of the test's, which has no reason code, and closed
// with the engine's choice next, six choices across the modules — and has the
// goal toAdding, toNumbers.
func goalWorld(t *testing.T) (*world, learner, *inputs) {
	t.Helper()
	seen := &inputs{}
	w := worldOf(t, gate(t, "", config.RungFull), []learning.Option{learning.WithChosen(seen.see)})
	l := w.learner(t)
	for range 6 {
		w.solve(t, l, l.child)
	}
	if _, err := w.setGoal(l, l.child, toAdding, toNumbers); err != nil {
		t.Fatal(err)
	}
	return w, l, seen
}

// goalRow is the reason code and the item of the goal the row of a choice keeps.
func (w *world) goalRow(t *testing.T, choice string) (int, *store.GoalItem) {
	t.Helper()
	var code int
	var area, skill *string
	if err := w.pool.QueryRow(t.Context(), `SELECT reason_code, goal_area, goal_skill FROM engine_choices WHERE id = $1`,
		choice).Scan(&code, &area, &skill); err != nil {
		t.Fatal(err)
	}
	if area == nil && skill == nil {
		return code, nil
	}
	item := store.GoalItem{}
	if area != nil {
		item.Area = *area
	}
	if skill != nil {
		item.Skill = *skill
	}
	return code, &item
}

// replayed is what a replay of the choice reads of the goal for the tutor from
// the records alone: the goal of the journal through the last evidence its
// record names, and the count of the choices across the modules it keeps, which
// the count of the choices before the time it keeps gives too, as no choice was
// written meanwhile with an earlier time.
func (w *world) replayed(t *testing.T, profile, choice string) ([]engine.GoalItem, int64) {
	t.Helper()
	var lastSeq, kept int64
	var at time.Time
	if err := w.pool.QueryRow(t.Context(), `SELECT last_seq, chosen_at, across_choices FROM engine_choices WHERE id = $1`, choice).
		Scan(&lastSeq, &at, &kept); err != nil {
		t.Fatal(err)
	}
	journal, err := store.Journal(t.Context(), w.pool, profile, 0)
	if err != nil {
		t.Fatal(err)
	}
	var log []learnermodel.Evidence
	for _, entry := range journal {
		if e, err := learnermodel.DecodeEvidence(entry.Evidence); err == nil && entry.Seq <= lastSeq {
			log = append(log, e)
		}
	}
	var goal []engine.GoalItem
	for _, g := range learnermodel.GoalBefore(log, learnermodel.NoBound) {
		goal = append(goal, engine.GoalItem{Area: g.Item.Area, Skill: g.Item.Skill})
	}
	if n, err := store.AcrossChoices(t.Context(), w.pool, profile, at); err != nil || n != kept {
		t.Errorf("the choices across the modules before %s = %d, %v; the record keeps %d", choice, n, err, kept)
	}
	return goal, kept
}

// Of three choices across the modules in a row, the goal's two turns lead to
// its first item and then its second, each named in the answer, which a child
// sees too, and kept with the choice, and the modules take the third; a repeat
// under the key gives the same item. Once the goal has changed, the goal and
// the count the records give for each choice are those it was made on, and the
// engine makes the same choice toward the same item on them. The adult reads
// the reason of an attempt begun by a choice toward the goal as any other.
func TestAChoiceAcrossTheModulesLeadsToTheGoal(t *testing.T) {
	t.Parallel()

	w, l, seen := goalWorld(t)
	want := []*v1.GoalItem{toAdding, toNumbers, nil}
	var ids []string
	var made []chosenOn
	var first *v1.ChooseNextRequest
	for i, item := range want {
		req := &v1.ChooseNextRequest{ProfileId: l.child, IdempotencyKey: uuid.NewString()}
		if i == 0 {
			first = req
		}
		res, err := w.learning.ChooseNext(l.ctx, req)
		if err != nil {
			t.Fatal(err)
		}
		c, on := res.GetChoice(), seen.last()
		if on.in.Summary.AcrossChoices != int64(6+i) || len(on.in.Goal) != 2 || len(on.in.Modules[0].Areas) == 0 {
			t.Fatalf("choice %d: the engine got %d choices across the modules, the goal %v and the areas %v; want %d, the goal and the areas",
				i+1, on.in.Summary.AcrossChoices, on.in.Goal, on.in.Modules[0].Areas, 6+i)
		}
		if c.GetChoiceId() == "" || !proto.Equal(c.GetGoalItem(), item) {
			t.Errorf("choice %d = %v, want the goal's item %v", i+1, c, item)
		}
		code, kept := w.goalRow(t, c.GetChoiceId())
		switch toGoal := item != nil; {
		case toGoal && (code != 11 || kept == nil || kept.Area != item.GetArea() || kept.Skill != item.GetSkill()):
			t.Errorf("choice %d keeps the code %d and the item %+v, want 11 and %v", i+1, code, kept, item)
		case !toGoal && (code == 11 || kept != nil):
			t.Errorf("choice %d, the modules' turn, keeps the code %d and the item %+v, want neither", i+1, code, kept)
		}
		ids, made = append(ids, c.GetChoiceId()), append(made, on)
	}
	again, err := w.learning.ChooseNext(l.ctx, first)
	if err != nil || again.GetChoice().GetChoiceId() != ids[0] || !proto.Equal(again.GetChoice().GetGoalItem(), toAdding) {
		t.Errorf("the repeat = %v, %v; want the same choice toward %v", again, err, toAdding)
	}

	if _, err := w.setGoal(l, l.child, &v1.GoalItem{Item: &v1.GoalItem_Area{Area: "logic"}}); err != nil {
		t.Fatal(err)
	}
	for i, id := range ids {
		goal, n := w.replayed(t, l.child, id)
		if !slices.Equal(goal, made[i].in.Goal) || n != made[i].in.Summary.AcrossChoices {
			t.Fatalf("the replay of choice %d reads the goal %v and the count %d, want %v and %d",
				i+1, goal, n, made[i].in.Goal, made[i].in.Summary.AcrossChoices)
		}
		in := made[i].in
		in.Goal, in.Summary.AcrossChoices = goal, n
		c, err := engine.Choose(in)
		if err != nil || c != made[i].c {
			t.Errorf("the replay of choice %d = %+v, %v; want %+v", i+1, c, err, made[i].c)
		}
	}

	w.started(t, l, l.child, &v1.EngineChoice{ChoiceId: ids[0], Kind: v1.ChoiceKind_CHOICE_KIND_LESSON})
	page, err := w.progress.GetProgress(l.ctx, &v1.GetProgressRequest{ProfileId: l.child})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(page.GetAttempts(), func(a *v1.AttemptRecord) bool {
		return a.GetReasonCode() == v1.ReasonCode_REASON_CODE_TO_GOAL
	}) {
		t.Errorf("the adult's record of the attempt by the choice toward the goal names no REASON_CODE_TO_GOAL: %v", page.GetAttempts())
	}
}

// A choice of a module's tasks and a choice on a skill of the map read no goal:
// the engine gets neither it, nor the areas, nor a count, and the choice names no
// item; neither counts as a choice across the modules. The lesson of an open
// run given again is not counted either, and a choice of nothing to give names
// no item.
func TestOnlyAChoiceAcrossTheModulesReadsTheGoal(t *testing.T) {
	t.Parallel()

	w, l, seen := goalWorld(t)
	for name, choose := range map[string]func() (*v1.EngineChoice, error){
		"a module's tasks":     func() (*v1.EngineChoice, error) { return w.solveIn(l, l.child, module) },
		"a skill of the map":   func() (*v1.EngineChoice, error) { return w.chooseNext(l, l.child, module+"/skill/adding") },
		"a module's tasks too": func() (*v1.EngineChoice, error) { return w.solveIn(l, l.child, module) },
	} {
		c, err := choose()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		on := seen.last()
		if len(on.in.Goal) != 0 || on.in.Modules[0].Areas != nil || on.in.Summary.AcrossChoices != 0 || c.GetGoalItem() != nil {
			t.Errorf("%s: the engine got the goal %v, the areas %v and the count %d, and the choice is %v; want none",
				name, on.in.Goal, on.in.Modules[0].Areas, on.in.Summary.AcrossChoices, c)
		}
		if code, kept := w.goalRow(t, c.GetChoiceId()); code == 11 || kept != nil {
			t.Errorf("%s: the choice keeps the code %d and the item %+v", name, code, kept)
		}
		var count *int64
		if err := w.pool.QueryRow(t.Context(), `SELECT across_choices FROM engine_choices WHERE id = $1`, c.GetChoiceId()).Scan(&count); err != nil || count != nil {
			t.Errorf("%s: the choice keeps the count %v, %v; want none", name, count, err)
		}
	}

	// The goal's first turn gives the lesson basics; opened, with no segment
	// begun, it is the lesson of an open run, which the engine gives again on its
	// first branch.
	c, err := w.chooseNext(l, l.child)
	if err != nil || seen.last().in.Summary.AcrossChoices != 6 || c.GetKind() != v1.ChoiceKind_CHOICE_KIND_LESSON {
		t.Fatalf("the choice across the modules = %v, %v, counted %d; want the lesson, the 7th", c, err, seen.last().in.Summary.AcrossChoices)
	}
	if _, err := w.learning.OpenLesson(l.ctx, &v1.OpenLessonRequest{ProfileId: l.child, ChoiceId: c.GetChoiceId()}); err != nil {
		t.Fatal(err)
	}
	for i := range 2 {
		again, err := w.chooseNext(l, l.child)
		if err != nil || again.GetGoalItem() != nil || seen.last().in.Summary.AcrossChoices != 7 || seen.last().c.Reason != engine.ReasonOpenRun {
			t.Errorf("the open run's lesson %d = %v, %v, %+v, counted %d; want it with no item, 7 before it", i+1, again, err,
				seen.last().c, seen.last().in.Summary.AcrossChoices)
		}
	}
}
