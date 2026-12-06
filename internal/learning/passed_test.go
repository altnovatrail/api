package learning_test

import (
	"strconv"
	"strings"
	"testing"

	v1 "github.com/altnovatrail/spec/contracts/novatrail/api/v1"

	"github.com/altnovatrail/api/internal/admission"
	"github.com/altnovatrail/api/internal/config"
	"github.com/altnovatrail/api/internal/packages/packagestest"
)

// posts is the test's own module of a skill whose pool runs out before it
// is mastered: seven tasks of counting for every learner and one for adults
// alone, then two of the gaps between posts, which come after counting.
const posts = "example/posts"

// turns is the test's own module of a skill after two: patterns, whose tasks a
// tap checks, and the gaps between posts, whose one task is written by hand and
// AI reads, so that a deployment that admits no AI for a child gives a child
// none of it.
const turns = "example/turns"

// ownWorld is the world of the test's own module name, of the ID id, which each
// learner's profiles connect, on the gate g.
func ownWorld(t *testing.T, name, id string, g *admission.Gate) *world {
	t.Helper()
	pkg := packagestest.Own(t, name)
	w := worldOn(t, packagestest.Set(t, packagestest.Entry{Pkg: pkg, Release: "v0.2.0"}), g, nil)
	w.current, w.connected = pkg, []string{id}
	return w
}

// postsWorld is the world of the module posts; no AI is admitted, and a tap
// checks every task.
func postsWorld(t *testing.T) *world {
	t.Helper()
	return ownWorld(t, "posts", posts, gate(t, "", "full"))
}

// tasksOf is how many tasks the pool of the skill holds and how many of them
// have had an attempt, as its state gives them.
func tasksOf(s *v1.SkillState) [2]int32 {
	return [2]int32{s.GetPoolTasks(), s.GetAttemptedTasks()}
}

// skillMapOf is the skill map of the module, posts when none is given, for the
// profile, by the skill's local ID.
func (w *world) skillMapOf(t *testing.T, l learner, profile string, module ...string) map[string]*v1.SkillState {
	t.Helper()
	id := posts
	if len(module) > 0 {
		id = module[0]
	}
	res, err := w.progress.GetSkillMap(l.ctx, &v1.GetSkillMapRequest{ProfileId: profile, ModuleId: id, Action: v1.Action_ACTION_LEARNING})
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]*v1.SkillState{}
	for _, s := range res.GetSkills() {
		out[s.GetSkill()] = s
	}
	return out
}

// The stand's case: a child taps three counting tasks wrong at first, then
// every other one right. Counting is not mastered, yet its tasks are passed —
// each was tried, and more than half right at the first try —, so the map says
// so and the engine opens the gaps between posts, which come after it. The task
// for adults alone is no task of the child's: the map counts seven tasks of
// counting for the child and eight for the adult, and a task as attempted once
// an attempt of it is closed, however often the engine gives it again — the
// attempt a wrong answer leaves open counts when the next task closes it.
func TestTasksPassedOpenTheSkillAfterThemThoughItIsNotMastered(t *testing.T) {
	t.Parallel()

	w := postsWorld(t)
	l := w.learner(t)
	tried := map[string]bool{}
	open := 0
	for step := 0; len(tried) < 7; step++ {
		if step == 30 {
			t.Fatalf("the engine gave %d tasks of counting in %d choices, want 7", len(tried), step)
		}
		if got := w.skillMapOf(t, l, l.child)["count-objects"]; got.GetTasksPassed() || tasksOf(got) != [2]int32{7, int32(len(tried) - open)} {
			t.Fatalf("counting = %v after %d tasks, %d of them open, want the closed of 7 and not passed", got, len(tried), open)
		}
		c, err := w.chooseNext(l, l.child)
		if err != nil {
			t.Fatal(err)
		}
		attempt := w.started(t, l, l.child, c)
		var task string
		if err := w.pool.QueryRow(t.Context(), `SELECT task_id FROM attempts WHERE id = $1`, attempt).Scan(&task); err != nil {
			t.Fatal(err)
		}
		n, ok := strings.CutPrefix(task, "count-")
		if !ok || n == "grown" {
			t.Fatalf("the engine gave %s before counting was passed", task)
		}
		key, _ := strconv.Atoi(n)
		answer := key + 1
		open = 0
		if !tried[task] && len(tried) < 3 {
			answer++
			open = 1
		}
		tried[task] = true
		if _, err := w.submit(l, l.child, attempt, tap(1, 1, strconv.Itoa(answer))); err != nil {
			t.Fatal(err)
		}
	}

	skills := w.skillMapOf(t, l, l.child)
	if got := skills["count-objects"]; !got.GetTasksPassed() || got.GetMasteryBand() != "" || tasksOf(got) != [2]int32{7, 7} {
		t.Errorf("counting = %v, want its 7 tasks passed and not mastered", got)
	}
	if got := skills["posts-and-gaps"]; got.GetTasksPassed() || tasksOf(got) != [2]int32{2, 0} {
		t.Errorf("the gaps between posts = %v, want their 2 tasks not passed, none tried", got)
	}
	if got := w.skillMapOf(t, l, l.adult)["count-objects"]; tasksOf(got) != [2]int32{8, 0} {
		t.Errorf("an adult's counting = %v, want 8 tasks, none tried", got)
	}
	c, err := w.chooseNext(l, l.child)
	if err != nil {
		t.Fatal(err)
	}
	var task string
	if err := w.pool.QueryRow(t.Context(), `SELECT task_id FROM engine_choices WHERE id = $1`, c.GetChoiceId()).Scan(&task); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(task, "posts-") {
		t.Errorf("the engine gave %s after counting was passed, want a task of the gaps between posts", task)
	}
}

// The stand's case: a deployment whose facts admit AI to read handwriting for
// an adult alone admits none for a child, so the gaps between posts, whose one
// task is written by hand, have no tasks for the child — on the map, not
// passed, none of none — and one for the adult. Once the child passes patterns, the gaps
// hold taking turns back no more, and the engine gives its task.
func TestASkillWithNoTasksHoldsNoSkillAfterIt(t *testing.T) {
	t.Parallel()

	w := ownWorld(t, "turns", turns, gate(t, adultFacts, config.RungAuthor))
	l := w.learner(t)
	child := w.skillMapOf(t, l, l.child, turns)
	if got := child["posts-and-gaps"]; !got.GetNoTasks() || got.GetTasksPassed() || tasksOf(got) != [2]int32{} {
		t.Errorf("a child's gaps = %v, want no tasks, not passed", got)
	}
	for _, skill := range []string{"patterns", "taking-turns"} {
		if got := child[skill]; got.GetNoTasks() || got.GetTasksPassed() || got.GetPoolTasks() == 0 || got.GetAttemptedTasks() != 0 {
			t.Errorf("a child's %s = %v, want tasks, none tried, not passed", skill, got)
		}
	}
	if got := w.skillMapOf(t, l, l.adult, turns)["posts-and-gaps"]; got.GetNoTasks() || tasksOf(got) != [2]int32{1, 0} {
		t.Errorf("an adult's gaps = %v, want one task, not tried", got)
	}

	for range 2 {
		c, err := w.chooseNext(l, l.child)
		if err != nil {
			t.Fatal(err)
		}
		attempt := w.started(t, l, l.child, c)
		var task string
		if err := w.pool.QueryRow(t.Context(), `SELECT task_id FROM attempts WHERE id = $1`, attempt).Scan(&task); err != nil {
			t.Fatal(err)
		}
		key := map[string]string{"patterns-1": "2", "patterns-2": "4"}[task]
		if key == "" {
			t.Fatalf("the engine gave %s before patterns were passed", task)
		}
		if _, err := w.submit(l, l.child, attempt, tap(1, 1, key)); err != nil {
			t.Fatal(err)
		}
	}
	if got := w.skillMapOf(t, l, l.child, turns)["patterns"]; !got.GetTasksPassed() || tasksOf(got) != [2]int32{2, 2} {
		t.Fatalf("patterns = %v, want both tasks passed", got)
	}
	c, err := w.chooseNext(l, l.child)
	if err != nil {
		t.Fatal(err)
	}
	var task string
	if err := w.pool.QueryRow(t.Context(), `SELECT coalesce(task_id, kind) FROM engine_choices WHERE id = $1`, c.GetChoiceId()).Scan(&task); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(task, "turns-") {
		t.Errorf("the engine gave %s after patterns were passed, want a task of taking turns", task)
	}
}
