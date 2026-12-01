package learning_test

import (
	"strconv"
	"strings"
	"testing"

	v1 "github.com/altnovatrail/spec/contracts/novatrail/api/v1"

	"github.com/altnovatrail/api/internal/packages/packagestest"
)

// posts is the test's own module of a skill whose pool runs out before it
// is mastered: seven tasks of counting for every learner and one for adults
// alone, then two of the gaps between posts, which come after counting.
const posts = "example/posts"

// postsWorld is the world of the module posts, which each learner's
// profiles connect; no AI is admitted, and a tap checks every task.
func postsWorld(t *testing.T) *world {
	t.Helper()
	pkg := packagestest.Own(t, "posts")
	w := worldOn(t, packagestest.Set(t, packagestest.Entry{Pkg: pkg, Release: "v0.2.0"}), gate(t, "", "full"), nil)
	w.current, w.connected = pkg, []string{posts}
	return w
}

// skillMapOf is the skill map of the module posts for the profile, by the
// skill's local ID.
func (w *world) skillMapOf(t *testing.T, l learner, profile string) map[string]*v1.SkillState {
	t.Helper()
	res, err := w.progress.GetSkillMap(l.ctx, &v1.GetSkillMapRequest{ProfileId: profile, ModuleId: posts, Action: v1.Action_ACTION_LEARNING})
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
// for adults alone is no task of the child's.
func TestTasksPassedOpenTheSkillAfterThemThoughItIsNotMastered(t *testing.T) {
	t.Parallel()

	w := postsWorld(t)
	l := w.learner(t)
	tried := map[string]bool{}
	for step := 0; len(tried) < 7; step++ {
		if step == 30 {
			t.Fatalf("the engine gave %d tasks of counting in %d choices, want 7", len(tried), step)
		}
		if got := w.skillMapOf(t, l, l.child)["count-objects"]; got.GetTasksPassed() {
			t.Fatalf("counting is passed after %d tasks", len(tried))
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
		}
		tried[task] = true
		if _, err := w.submit(l, l.child, attempt, tap(1, 1, strconv.Itoa(answer))); err != nil {
			t.Fatal(err)
		}
	}

	skills := w.skillMapOf(t, l, l.child)
	if got := skills["count-objects"]; !got.GetTasksPassed() || got.GetMasteryBand() != "" {
		t.Errorf("counting = %v, want its tasks passed and not mastered", got)
	}
	if got := skills["posts-and-gaps"]; got.GetTasksPassed() {
		t.Errorf("the gaps between posts = %v, want their tasks not passed", got)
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
