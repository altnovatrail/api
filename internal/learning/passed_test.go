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
// the learner solved, as its state gives them.
func tasksOf(s *v1.SkillState) [2]int32 {
	return [2]int32{s.GetPoolTasks(), s.GetSolvedTasks()}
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
// counting for the child and eight for the adult. A task is solved once an
// attempt of it is closed correct, however often the engine gives it: one
// answered wrong, open and then left by the next choice, is tried and not
// solved until the engine gives it again.
func TestTasksPassedOpenTheSkillAfterThemThoughItIsNotMastered(t *testing.T) {
	t.Parallel()

	w := postsWorld(t)
	l := w.learner(t)
	tried, solved := map[string]bool{}, map[string]bool{}
	for step := 0; len(tried) < 7; step++ {
		if step == 30 {
			t.Fatalf("the engine gave %d tasks of counting in %d choices, want 7", len(tried), step)
		}
		if got := w.skillMapOf(t, l, l.child)["count-objects"]; got.GetTasksPassed() || tasksOf(got) != [2]int32{7, int32(len(solved))} {
			t.Fatalf("counting = %v after %d tasks, %d of them solved, want the solved of 7 and not passed", got, len(tried), len(solved))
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
		if !tried[task] && len(tried) < 3 {
			answer++
		} else {
			solved[task] = true
		}
		tried[task] = true
		if _, err := w.submit(l, l.child, attempt, tap(1, 1, strconv.Itoa(answer))); err != nil {
			t.Fatal(err)
		}
	}

	skills := w.skillMapOf(t, l, l.child)
	if got := skills["count-objects"]; !got.GetTasksPassed() || got.GetMasteryBand() != "" || tasksOf(got) != [2]int32{7, int32(len(solved))} {
		t.Errorf("counting = %v, want its 7 tasks passed, the %d closed correct solved, and not mastered", got, len(solved))
	}
	if got := skills["posts-and-gaps"]; got.GetTasksPassed() || tasksOf(got) != [2]int32{2, 0} {
		t.Errorf("the gaps between posts = %v, want their 2 tasks not passed, none solved", got)
	}
	if got := w.skillMapOf(t, l, l.adult)["count-objects"]; tasksOf(got) != [2]int32{8, 0} {
		t.Errorf("an adult's counting = %v, want 8 tasks, none solved", got)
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

// A task answered wrong and left for another is not solved, though its attempt
// is closed and gives evidence; one solved after a hint and a wrong answer is;
// and one whose attempt is still open, answered wrong, is not.
func TestATaskAnsweredWrongAndLeftIsNotSolved(t *testing.T) {
	t.Parallel()

	w := postsWorld(t)
	l := w.learner(t)
	counting := func() [2]int32 { return tasksOf(w.skillMapOf(t, l, l.child)["count-objects"]) }
	left := w.beginPosts(t, l, l.child, "count-1")
	w.wrongs(t, l, l.child, left, []*v1.TappedChoice{tap(1, 1, "3")})
	helped := w.beginPosts(t, l, l.child, "count-2")
	if got := counting(); w.closeOf(t, left) != "left" || w.evidenceOf(t, left) != 1 || got != [2]int32{7, 0} {
		t.Fatalf("counting = %v after a task answered wrong and closed %q, want none of 7 solved", got, w.closeOf(t, left))
	}
	w.hint(t, l, l.child, helped)
	w.wrongs(t, l, l.child, helped, []*v1.TappedChoice{tap(1, 1, "4")}, []*v1.TappedChoice{tap(1, 1, "3")})
	if got := counting(); w.closeOf(t, helped) != "correct" || got != [2]int32{7, 1} {
		t.Fatalf("counting = %v after a task closed %q after a hint and a wrong answer, want one of 7 solved", got, w.closeOf(t, helped))
	}
	open := w.beginPosts(t, l, l.child, "count-3")
	w.wrongs(t, l, l.child, open, []*v1.TappedChoice{tap(1, 1, "5")})
	if got := counting(); w.closeOf(t, open) != "" || got != [2]int32{7, 1} {
		t.Errorf("counting = %v with a task answered wrong and still open, want one of 7 solved", got)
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
		if got := child[skill]; got.GetNoTasks() || got.GetTasksPassed() || got.GetPoolTasks() == 0 || got.GetSolvedTasks() != 0 {
			t.Errorf("a child's %s = %v, want tasks, none solved, not passed", skill, got)
		}
	}
	if got := w.skillMapOf(t, l, l.adult, turns)["posts-and-gaps"]; got.GetNoTasks() || tasksOf(got) != [2]int32{1, 0} {
		t.Errorf("an adult's gaps = %v, want one task, not solved", got)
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
		t.Fatalf("patterns = %v, want both tasks solved and passed", got)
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
