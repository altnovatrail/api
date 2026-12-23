package learning_test

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"

	"connectrpc.com/connect/v2"
	v1 "github.com/altnovatrail/spec/contracts/novatrail/api/v1"
	"github.com/google/uuid"

	"github.com/altnovatrail/api/internal/config"
	"github.com/altnovatrail/api/internal/packages/packagestest"
)

// widgetWorld is the world of the module pkg, by its ID, which each learner
// connects, and of nothing else.
func widgetWorld(t *testing.T, id string, pkg *packagestest.Entry) *world {
	t.Helper()
	w := worldOn(t, packagestest.Set(t, *pkg), gate(t, "", config.RungFull), nil)
	w.current, w.connected = pkg.Pkg, []string{id}
	return w
}

// A task on a widget answered by a choice begins as any task a tap checks, and
// its attempt gives the widget's own seed, in decimal digits, the same at every
// read and drawn apart from another attempt's; a task whose answer is the
// widget's state is not admitted, as api does not yet take a state.
func TestAnAttemptOfATaskOnAWidgetGivesTheWidgetsSeed(t *testing.T) {
	t.Parallel()

	const id = "example/with-a-widget"
	w := widgetWorld(t, id, &packagestest.Entry{Pkg: packagestest.Built(t, "with-widgets"), Release: "v0.2.0"})
	l := w.learner(t)
	begin := func(task string) (*v1.AttemptStart, error) {
		res, err := w.learning.BeginAttempt(l.ctx, &v1.BeginAttemptRequest{ProfileId: l.child, IdempotencyKey: uuid.NewString(),
			Start: &v1.BeginAttemptRequest_ChoiceId{ChoiceId: w.choiceOf(t, l.child, id, task)}})
		return res.GetAttempt(), err
	}
	start, err := begin("card-by-signs")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := strconv.ParseUint(start.GetWidgetSeed(), 10, 64); err != nil {
		t.Fatalf("the widget's seed = %q, want an unsigned 64-bit integer in decimal digits", start.GetWidgetSeed())
	}
	var open map[string]any
	if err := json.Unmarshal(start.GetTask().GetJson(), &open); err != nil {
		t.Fatal(err)
	}
	if widget, ok := open["widget"].(map[string]any); !ok || widget["kind"] != "cards" || widget["scene"] == nil {
		t.Errorf("the open view of the task = %s, want its widget", start.GetTask().GetJson())
	}
	again, err := w.learning.GetOpenAttempt(l.ctx, &v1.GetOpenAttemptRequest{ProfileId: l.child, AttemptId: start.GetAttemptId()})
	if err != nil {
		t.Fatal(err)
	}
	if got := again.GetAttempt().GetStart().GetWidgetSeed(); got != start.GetWidgetSeed() {
		t.Errorf("the widget's seed read again = %q, want %q", got, start.GetWidgetSeed())
	}
	next, err := begin("card-by-signs")
	if err != nil {
		t.Fatal(err)
	}
	if next.GetWidgetSeed() == "" || next.GetWidgetSeed() == start.GetWidgetSeed() {
		t.Errorf("the seed of the next attempt = %q, want one of its own beside %q", next.GetWidgetSeed(), start.GetWidgetSeed())
	}

	_, err = begin("paint-two-cells")
	refusedAs(t, err, connect.CodeFailedPrecondition, v1.Cause_CAUSE_NOT_ADMITTED)
}

// The open view of a lesson with an interactive segment holds its scenes and
// walkthrough, with the marks its steps expect, but not the key of a scene.
func TestTheOpenViewOfAnInteractiveLessonClosesTheKeysOfItsScenes(t *testing.T) {
	t.Parallel()

	const id = "example/with-lessons"
	w := widgetWorld(t, id, &packagestest.Entry{Pkg: packagestest.Example(t, "with-lessons"), Release: "v0.2.0"})
	l := w.learner(t)
	res, err := w.learning.OpenLesson(l.ctx, &v1.OpenLessonRequest{ProfileId: l.child, ChoiceId: w.lessonChoiceOf(t, l.child, id, "posts-on-a-fence")})
	if err != nil {
		t.Fatal(err)
	}
	var lesson struct {
		Segments []struct {
			Interactive *struct {
				Kind   string                    `json:"kind"`
				Scenes map[string]map[string]any `json:"scenes"`
				Walk   struct {
					Steps []map[string]any `json:"steps"`
				} `json:"walkthrough"`
			} `json:"interactive"`
		} `json:"segments"`
	}
	view := res.GetRun().GetLesson().GetJson()
	if err := json.Unmarshal(view, &lesson); err != nil {
		t.Fatal(err)
	}
	if len(lesson.Segments) == 0 || lesson.Segments[0].Interactive == nil {
		t.Fatalf("the open view of the lesson = %s, want its interactive segment first", view)
	}
	segment := lesson.Segments[0].Interactive
	scene, ok := segment.Scenes["fence"]
	if segment.Kind != "cards" || !ok || scene["scene"] == nil || len(segment.Walk.Steps) == 0 || segment.Walk.Steps[0]["marks"] == nil {
		t.Errorf("the interactive segment = %+v, want its scene and the marks of its step", segment)
	}
	if _, ok := scene["key"]; ok || strings.Contains(string(view), `"key":7`) {
		t.Errorf("the open view of the lesson holds the key of its scene: %s", view)
	}
}

// A lesson by stages is listed with the stages its learner counts: with no run,
// how many alone; with its run open, the one it goes on at too.
func TestALessonByStagesIsListedWithThem(t *testing.T) {
	t.Parallel()

	const id = "example/with-lessons"
	w := widgetWorld(t, id, &packagestest.Entry{Pkg: packagestest.Example(t, "with-lessons"), Release: "v0.2.0"})
	l := w.learner(t)
	listed := func() (*v1.ModuleLesson, []*v1.ModuleLesson) {
		t.Helper()
		res, err := w.learning.ListLessons(l.ctx, &v1.ListLessonsRequest{ProfileId: l.child, ModuleId: id})
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range res.GetLessons() {
			if m.GetLesson() == id+"/lesson/posts-on-a-fence" {
				return m, res.GetLessons()
			}
		}
		t.Fatalf("the lessons = %v, want posts-on-a-fence among them", res.GetLessons())
		return nil, nil
	}
	before, all := listed()
	if before.GetStages() == 0 || before.GetStage() != 0 {
		t.Errorf("before a run: stage %d of %d, want its stages and none open; the lessons %v", before.GetStage(), before.GetStages(), all)
	}
	if _, err := w.learning.OpenLesson(l.ctx, &v1.OpenLessonRequest{ProfileId: l.child, ChoiceId: w.lessonChoiceOf(t, l.child, id, "posts-on-a-fence")}); err != nil {
		t.Fatal(err)
	}
	if after, _ := listed(); after.GetStage() != 1 || after.GetStages() != before.GetStages() {
		t.Errorf("in its run: stage %d of %d, want the first of %d", after.GetStage(), after.GetStages(), before.GetStages())
	}
}
