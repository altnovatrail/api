package learning_test

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	v1 "github.com/altnovatrail/spec/contracts/novatrail/api/v1"
	"github.com/altnovatrail/spec/types/formatv0"
	"github.com/jackc/pgx/v5"

	"github.com/altnovatrail/api/internal/config"
	"github.com/altnovatrail/api/internal/learning"
	"github.com/altnovatrail/api/internal/packages/packagestest"
	"github.com/altnovatrail/api/internal/store"
)

// stop stops the task of the module at the version for the reason, and gives
// the number of the stop.
func (w *world) stop(t *testing.T, moduleID, version, task, reason string) int64 {
	t.Helper()
	var added []store.StoppedTask
	if err := pgx.BeginFunc(t.Context(), w.pool, func(tx pgx.Tx) (err error) {
		added, err = store.StopTasks(t.Context(), tx, []store.StoppedTask{{ModuleID: moduleID, ModuleVersion: version, TaskID: task, Reason: reason}})
		return err
	}); err != nil || len(added) != 1 {
		t.Fatalf("the stop of %s = %+v, %v", task, added, err)
	}
	return added[0].Number
}

// stopsOf is the last stop the record of the choice names, -1 with none.
func (w *world) stopsOf(t *testing.T, choice string) int64 {
	t.Helper()
	var n int64
	if err := w.pool.QueryRow(t.Context(), `SELECT coalesce(stops, -1) FROM engine_choices WHERE id = $1`, choice).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// A task stopped leaves the pool its skill is passed by, whatever the reason,
// from the next request of every instance on. Stopped for another reason than
// its key it keeps what its attempts gave; for a wrong key it is a task never
// tried: the evidence, the indicators and the abilities count the others alone,
// and the engine reads the profile's last attempt with no result. A choice names
// the last stop it was made on, and the stops up to it rebuild what the engine
// read, whatever was stopped since.
func TestATaskStoppedForAWrongKeyIsOneNeverTried(t *testing.T) {
	t.Parallel()

	seen := &inputs{}
	g := gate(t, "", config.RungFull)
	opts := []learning.Option{learning.WithChosen(seen.see)}
	w := ownWorld(t, "posts", posts, g, opts...)
	other := w.released(t, w.set, g, opts)
	l := w.learner(t)
	version := string(w.current.View.Manifest.Version)
	w.countHelped(t, l, l.child, 1, 2, 3, 4, 5, 6, 7)
	first, err := w.chooseNext(l, l.child)
	if err != nil {
		t.Fatal(err)
	}
	if n := w.stopsOf(t, first.GetChoiceId()); n != 0 {
		t.Errorf("a choice with nothing stopped names the stop %d, want 0", n)
	}
	read := func(w *world) (*v1.SkillState, int32, int32) {
		t.Helper()
		now, err := w.indicators(l, l.child, v1.Action_ACTION_LEARNING, "UTC")
		if err != nil {
			t.Fatal(err)
		}
		return w.skillMapOf(t, l, l.child)["count-objects"], now.GetCurrent().GetAnsweredAttempts(), w.abilitiesOf(t, l, l.child)["numbers "+posts].GetTaskCount()
	}

	w.stop(t, posts, version, "count-6", "answer_leak")
	for _, w := range []*world{w, other} {
		if got, answered, tasks := read(w); !byTasks(got, "grade-1") || tasksOf(got) != [2]int32{6, 6} || got.GetEvidenceCount() != 7 || answered != 7 || tasks != 7 {
			t.Errorf("counting = %v after a stop for a leak, with %d attempts and %d tasks; want it mastered by the six left, on the evidence of seven", got, answered, tasks)
		}
	}
	last := w.stop(t, posts, version, "count-7", "wrong_key")
	for _, w := range []*world{other, w} {
		if got, answered, tasks := read(w); !byTasks(got, "grade-1") || tasksOf(got) != [2]int32{5, 5} || got.GetEvidenceCount() != 6 || answered != 6 || tasks != 6 {
			t.Errorf("counting = %v after a stop for a wrong key, with %d attempts and %d tasks; want it mastered by the five left, on the evidence of six", got, answered, tasks)
		}
	}

	c, err := w.chooseNext(l, l.child)
	if err != nil {
		t.Fatal(err)
	}
	made := seen.last()
	if n := w.stopsOf(t, c.GetChoiceId()); n != last {
		t.Errorf("the choice names the stop %d, want %d", n, last)
	}
	if !made.in.HasLast || made.in.Last.Task != posts+"/task/count-7" || made.in.Last.Left || len(made.in.Last.Results) != 0 {
		t.Errorf("the engine's last attempt = %+v, want count-7 with no result", made.in.Last)
	}

	w.stop(t, posts, version, "count-5", "wrong_key")
	rows, err := store.StoppedTasks(t.Context(), w.pool)
	if err != nil {
		t.Fatal(err)
	}
	var upTo []store.StoppedTask
	for _, r := range rows {
		if r.Number <= last {
			upTo = append(upTo, r)
		}
	}
	// The engine read the choices before this one.
	w.exec(t, `DELETE FROM engine_choices WHERE id = $1`, c.GetChoiceId())
	at := time.Unix(made.in.Time, 0)
	again, err := w.service.InputOn(t.Context(), w.pool, w.set.Withdrawn.With(upTo), l.child, formatv0.AgeCategoryUnder13, at)
	if err != nil || !reflect.DeepEqual(again, made.in) {
		t.Errorf("the input rebuilt from the stops of the choice = %+v, %v; want %+v", again, err, made.in)
	}
	if after, err := w.service.InputOn(t.Context(), w.pool, w.set.Withdrawn.With(rows), l.child, formatv0.AgeCategoryUnder13, at); err != nil || reflect.DeepEqual(after, made.in) {
		t.Errorf("the input on every stop is the choice's, %v; want the later stop to change it", err)
	}
}

// A release of modules whose index withdraws tasks stops them with no row of the
// table, as the operator's stop does: the next image gives them no more, closes
// what is open on them, recomputes the learner model by its release, and leaves
// out what a task with a wrong key gave. The choice names no stop, and the index
// of its release rebuilds what the engine read.
func TestAReleaseThatWithdrawsATaskStopsIt(t *testing.T) {
	t.Parallel()

	seen := &inputs{}
	g := gate(t, "", config.RungFull)
	opts := []learning.Option{learning.WithChosen(seen.see)}
	w := ownWorld(t, "posts", posts, g, opts...)
	l := w.learner(t)
	w.countHelped(t, l, l.child, 1, 2, 3, 4, 5, 6, 7)
	if got := w.skillMapOf(t, l, l.child)["count-objects"]; tasksOf(got) != [2]int32{7, 7} || got.GetEvidenceCount() != 7 {
		t.Fatalf("counting = %v, want seven tasks solved", got)
	}
	open := w.beginPosts(t, l, l.child, "count-7")

	set := packagestest.Set(t, packagestest.Entry{Pkg: w.current, Release: "v0.2.0",
		WithdrawnTasks: map[string]string{"count-6": "answer_leak", "count-7": "wrong_key"}})
	set.Release = "v9.1.0"
	next := w.released(t, set, g, opts)
	pool, _, err := next.service.Candidates(w.current, formatv0.AgeCategoryUnder13, "")
	if err != nil || len(pool) == 0 || slices.Contains(pool, posts+"/task/count-6") || slices.Contains(pool, posts+"/task/count-7") {
		t.Errorf("the pool before any request = %v, %v; want it without the tasks withdrawn", pool, err)
	}
	_, err = next.submit(l, l.child, open, tap(1, 1, "8"))
	next.stoppedClosed(t, err, open, 0)
	for range 2 {
		if got := next.skillMapOf(t, l, l.child)["count-objects"]; !byTasks(got, "grade-1") || tasksOf(got) != [2]int32{5, 5} || got.GetEvidenceCount() != 6 {
			t.Errorf("counting = %v after the release, want it mastered by the five left, on the evidence of six", got)
		}
	}
	state, err := store.SkillStateOf(t.Context(), w.pool, l.child)
	if err != nil || state.Mark.Release != "v9.1.0" || state.Mark.Stops != 0 {
		t.Errorf("the cache is under %+v, %v; want the release's mark and no stop", state.Mark, err)
	}

	c, err := next.chooseNext(l, l.child)
	if err != nil {
		t.Fatal(err)
	}
	made := seen.last()
	if n := next.stopsOf(t, c.GetChoiceId()); n != 0 {
		t.Errorf("the choice names the stop %d, want 0", n)
	}
	if pool := poolOf(made); strings.Contains(pool, "count-6") || strings.Contains(pool, "count-7") {
		t.Errorf("the pool = %q, want neither task withdrawn", pool)
	}
	next.exec(t, `DELETE FROM engine_choices WHERE id = $1`, c.GetChoiceId())
	again, err := next.service.InputOn(t.Context(), w.pool, set.Withdrawn.With(nil), l.child, formatv0.AgeCategoryUnder13, time.Unix(made.in.Time, 0))
	if err != nil || !reflect.DeepEqual(again, made.in) {
		t.Errorf("the input rebuilt from the index of the release = %+v, %v; want %+v", again, err, made.in)
	}
}

// The adult's progress keeps the attempts of a task stopped and marks those that
// do not count: every one of a task stopped for a wrong key, at the version of
// the stop, and one the stop itself closed, whatever its reason.
func TestTheProgressMarksTheAttemptsOfAStoppedTask(t *testing.T) {
	t.Parallel()

	w := postsWorld(t)
	l := w.learner(t)
	version := string(w.current.Inventory.Version)
	for k := 1; k <= 3; k++ {
		w.countRight(t, l, l.child, k)
	}
	w.stop(t, posts, version, "count-1", "wrong_key")
	w.stop(t, posts, "0.9.0", "count-2", "wrong_key")
	w.stop(t, posts, version, "count-3", "unsuitable_content")
	open := w.beginPosts(t, l, l.child, "count-4")
	w.stop(t, posts, version, "count-4", "answer_leak")
	if _, err := w.learning.GetOpenAttempt(l.ctx, &v1.GetOpenAttemptRequest{ProfileId: l.child, AttemptId: open}); connect.CodeOf(err) != connect.CodeFailedPrecondition {
		t.Errorf("the open attempt of the task stopped = %v, want it closed", err)
	}

	page, err := w.progress.GetProgress(l.ctx, &v1.GetProgressRequest{ProfileId: l.child})
	if err != nil || len(page.GetAttempts()) != 4 {
		t.Fatalf("the progress = %v, %v; want the four attempts", page, err)
	}
	for _, a := range page.GetAttempts() {
		task := strings.TrimPrefix(a.GetTask(), posts+"/task/")
		if want := task == "count-1" || task == "count-4"; a.GetTaskStopped() != want {
			t.Errorf("%s is marked %v, want %v", task, a.GetTaskStopped(), want)
		}
		if stopped := a.GetCloseReason() == v1.CloseReason_CLOSE_REASON_TASK_STOPPED; stopped != (task == "count-4") {
			t.Errorf("%s closed %v", task, a.GetCloseReason())
		}
	}
}

// The attempts of a version the index withdrew for a wrong key are no tries of
// the version after it: the skill they had mastered by its tasks has none of
// them solved, nor passed.
func TestTheTasksOfAVersionWithdrawnForAWrongKeyAreNotSolved(t *testing.T) {
	t.Parallel()

	g := gate(t, "", config.RungFull)
	w := ownWorld(t, "posts", posts, g)
	l := w.learner(t)
	for k := 1; k <= 7; k++ {
		w.countRight(t, l, l.child, k)
	}
	if got := w.skillMapOf(t, l, l.child)["count-objects"]; !got.GetTasksPassed() || tasksOf(got) != [2]int32{7, 7} {
		t.Fatalf("counting = %v, want its seven tasks solved", got)
	}
	next := packagestest.OwnEdited(t, "posts", "1.1.0", func(_ string, data []byte) []byte { return data })
	for reason, want := range map[string]int32{"unsuitable_content": 7, "wrong_key": 0} {
		set := packagestest.Set(t, packagestest.Entry{Pkg: w.current, Release: "v0.2.0", Withdrawn: reason}, packagestest.Entry{Pkg: next, Release: "v0.3.0"})
		got := w.released(t, set, g, nil).skillMapOf(t, l, l.child)["count-objects"]
		if tasksOf(got) != [2]int32{7, want} || got.GetTasksPassed() != (want == 7) {
			t.Errorf("counting = %v after its version was withdrawn for %s, want %d of 7 solved", got, reason, want)
		}
	}
}

// Every request that gives a task, acts on an attempt or reads the learner
// model reads the stopped tasks first, and is unavailable when it cannot: one
// that went on without them would give a task stopped. The requests that read
// none are named here.
func TestARequestThatCannotReadTheStopsIsUnavailable(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	l := w.learner(t)
	db := &failing{Pool: w.pool, failOn: "FROM stopped_tasks"}
	asked := 0
	for _, service := range []any{w.service.Learning(db), w.service.Attempts(db), w.service.Progress(db, adultRights{w}), w.service.Paper(db)} {
		v := reflect.ValueOf(service)
		for i := range v.NumMethod() {
			name, method := v.Type().Method(i).Name, v.Method(i)
			if name == "GetCheckProgress" || method.Type().NumIn() != 2 || !strings.HasSuffix(method.Type().In(1).String(), "Request") {
				continue
			}
			req := reflect.New(method.Type().In(1).Elem())
			if name == "ReportProblem" {
				// It reads what it reports before anything else.
				req = reflect.ValueOf(&v1.ReportProblemRequest{Reply: v1.TutorReply_TUTOR_REPLY_ANSWER, Words: "w", Kind: v1.ProblemKind_PROBLEM_KIND_OTHER})
			}
			out := method.Call([]reflect.Value{reflect.ValueOf(t.Context()), req})
			err, _ := out[1].Interface().(error)
			if connect.CodeOf(err) == connect.CodeUnimplemented {
				continue
			}
			if asked++; connect.CodeOf(err) != connect.CodeUnavailable {
				t.Errorf("%s = %v, want unavailable", name, err)
			}
		}
	}
	if asked < 25 {
		t.Errorf("%d requests asked, want every one of the services", asked)
	}
	goals := w.service.Goals(db)
	for name, call := range map[string]func(ctx context.Context) error{
		"SetGoal": func(ctx context.Context) error { _, err := goals.SetGoal(ctx, l.child, nil); return err },
		"EndGoal": func(ctx context.Context) error { _, err := goals.EndGoal(ctx, l.child); return err },
	} {
		if err := call(t.Context()); connect.CodeOf(err) != connect.CodeUnavailable {
			t.Errorf("%s = %v, want unavailable", name, err)
		}
	}
}
