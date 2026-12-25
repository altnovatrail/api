package learning_test

import (
	"bytes"
	"context"
	"slices"
	"strings"
	"sync"
	"testing"

	"connectrpc.com/connect/v2"
	v1 "github.com/altnovatrail/spec/contracts/novatrail/api/v1"
	"github.com/altnovatrail/tutor"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/altnovatrail/api/internal/config"
	"github.com/altnovatrail/api/internal/learning"
	"github.com/altnovatrail/api/internal/packages/packagestest"
	"github.com/altnovatrail/api/internal/store"
	"github.com/altnovatrail/api/internal/tutorstub"
)

// meanwhile is what happens while a test's AI is called, once.
type meanwhile struct {
	mu sync.Mutex
	fn func()
}

func (m *meanwhile) set(fn func()) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.fn = fn
}

func (m *meanwhile) run() {
	m.mu.Lock()
	fn := m.fn
	m.fn = nil
	m.mu.Unlock()
	if fn != nil {
		fn()
	}
}

// halted stops the task of the module, at a version nobody holds, from a call
// of AI, which goes outside the test's goroutine.
func (w *world) halted(t *testing.T, moduleID, task string) {
	if err := pgx.BeginFunc(context.Background(), w.pool, func(tx pgx.Tx) error {
		_, err := store.StopTasks(context.Background(), tx, []store.StoppedTask{{ModuleID: moduleID, ModuleVersion: "0.0.1", TaskID: task, Reason: "wrong_key"}})
		return err
	}); err != nil {
		t.Errorf("the stop meanwhile: %v", err)
	}
}

// stoppedClosed fails the test unless err is "closed" by the stop of its task,
// and the attempt is closed so, with no evidence and the submissions it had.
func (w *world) stoppedClosed(t *testing.T, err error, attempt string, submissions int) {
	t.Helper()
	if r := refusedAs(t, err, connect.CodeFailedPrecondition, v1.Cause_CAUSE_ATTEMPT_CLOSED); r.GetCloseReason() != v1.CloseReason_CLOSE_REASON_TASK_STOPPED {
		t.Errorf("the refusal = %v, want the attempt closed by the stop of its task", r)
	}
	if got := w.closeOf(t, attempt); got != "task_stopped" {
		t.Errorf("the attempt is closed %q, want task_stopped", got)
	}
	if n := w.evidenceOf(t, attempt); n != 0 {
		t.Errorf("the attempt gave %d pieces of evidence, want none", n)
	}
	if n := w.submissionsOf(t, attempt); n != submissions {
		t.Errorf("the attempt has %d submissions, want %d", n, submissions)
	}
}

func (w *world) submissionsOf(t *testing.T, attempt string) int {
	t.Helper()
	var n int
	if err := w.pool.QueryRow(t.Context(), `SELECT count(*) FROM submissions WHERE attempt_id = $1`, attempt).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// keyKept says whether a record of the key is left.
func (w *world) keyKept(t *testing.T, key string) bool {
	t.Helper()
	var n int
	if err := w.pool.QueryRow(t.Context(), `SELECT count(*) FROM idempotency_keys WHERE key = $1`, key).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n > 0
}

// poolOf is the local IDs of the tasks of the one module the engine chose
// among, and the lessons of it, each with those of its tasks.
func poolOf(in chosenOn) string {
	var tasks, lessons []string
	for _, m := range in.in.Modules {
		for _, c := range m.Pool {
			tasks = append(tasks, c.Task.ID[strings.LastIndex(c.Task.ID, "/")+1:])
		}
		for _, l := range m.Lessons {
			var of []string
			for _, task := range l.Tasks {
				of = append(of, task.ID[strings.LastIndex(task.ID, "/")+1:])
			}
			lessons = append(lessons, l.ID[strings.LastIndex(l.ID, "/")+1:]+"("+strings.Join(of, " ")+")")
		}
	}
	return strings.Join(tasks, " ") + "; " + strings.Join(lessons, " ")
}

// A task stopped at any version of its module, a template by its own ID, is in
// no pool the engine chooses from at the version given now, in the scope of its
// module too; a skill whose every task is stopped has no tasks. A lesson keeps
// the bands of its tasks, one stopped among them, and one that waited for AI only
// by a task stopped waits no more. Each choice names the last stop.
func TestAStoppedTaskIsInNoPool(t *testing.T) {
	t.Parallel()

	seen := &inputs{}
	w := ownWorld(t, "choices", module, gate(t, "", config.RungFull), learning.WithChosen(seen.see))
	l := w.learner(t)
	choose := func(want string, number int64) {
		t.Helper()
		for scope, ask := range map[string]func() (*v1.EngineChoice, error){
			"every module": func() (*v1.EngineChoice, error) { return w.chooseNext(l, l.child) },
			"the module":   func() (*v1.EngineChoice, error) { return w.solveIn(l, l.child, module) },
		} {
			c, err := ask()
			if err != nil {
				t.Fatal(err)
			}
			if got := poolOf(seen.last()); got != want && got != strings.Split(want, ";")[0]+"; " {
				t.Errorf("among %s the pool = %q, want %q", scope, got, want)
			}
			if n := w.stopsOf(t, c.GetChoiceId()); n != number {
				t.Errorf("among %s the choice names the stop %d, want %d", scope, n, number)
			}
		}
	}
	choose("apples greater pairs pick; basics(pick pairs)", 0)
	w.stop(t, module, "0.0.1", "greater", "answer_leak")
	w.stop(t, "example/other", "1.0.0", "pick", "answer_leak")
	choose("apples pairs pick; basics(pick pairs) telling(table)", w.stop(t, module, "9.0.0", "table", "unsuitable_content"))
	w.stop(t, module, "1.0.0", "pairs", "answer_leak")
	if _, err := w.chooseNext(l, l.child); err != nil {
		t.Fatal(err)
	}
	if got, want := poolOf(seen.last()), "apples pick; basics(pick pairs) telling(table)"; got != want {
		t.Errorf("the pool = %q, want %q", got, want)
	}
	if m := w.skillMapOf(t, l, l.child, module)["comparing"]; !m.GetNoTasks() || m.GetNoTasksReason() != v1.NoTasksReason_NO_TASKS_REASON_NONE_FITS {
		t.Errorf("comparing, whose every task is stopped, = %v, want no tasks, for none fits", m)
	}
	w.stop(t, module, "1.0.0", "apples", "answer_leak")
	w.stop(t, module, "1.0.0", "pick", "answer_leak")
	c, err := w.solveIn(l, l.child, module)
	if err != nil || c.GetKind() != v1.ChoiceKind_CHOICE_KIND_NOTHING {
		t.Errorf("with every task stopped the choice = %v, %v; want nothing", c, err)
	}
}

// A choice made before the stop of its task begins no attempt, and no more does
// the task again; the profile's open attempt stays, and a choice of now begins.
func TestAChoiceOfATaskStoppedSinceBeginsNothing(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	l := w.learner(t)
	earlier := w.solve(t, l, l.child)
	choice := w.choice(t, l.child, "pick")
	open := w.begin(t, l, l.child, "pairs").GetAttemptId()
	w.stop(t, module, "0.0.1", "pick", "wrong_key")
	for name, req := range map[string]*v1.BeginAttemptRequest{
		"the choice":     {Start: &v1.BeginAttemptRequest_ChoiceId{ChoiceId: choice}},
		"the task again": {Start: &v1.BeginAttemptRequest_PreviousAttemptId{PreviousAttemptId: earlier}},
	} {
		req.ProfileId, req.IdempotencyKey = l.child, uuid.NewString()
		_, err := w.learning.BeginAttempt(l.ctx, req)
		refusedAs(t, err, connect.CodeFailedPrecondition, v1.Cause_CAUSE_NO_CURRENT_VERSION)
		if w.keyKept(t, req.GetIdempotencyKey()) {
			t.Errorf("%s: the refusal left a record of its key", name)
		}
	}
	if got := w.closeOf(t, open); got != "" {
		t.Errorf("the open attempt is closed %q, want it open", got)
	}
	if next := w.started(t, l, l.child, must(w.chooseNext(l, l.child))(t)); next == "" || w.closeOf(t, open) != "left" {
		t.Errorf("a choice of now began %q", next)
	}
}

// The first request on an open attempt after the stop of its task closes it, by
// whatever version the stop names: it is refused "closed" by the stop, with no
// verdict written, though the answer is right, and the wrong answers before it
// give no evidence. The beginning of another attempt closes it so too, and
// begins.
func TestTheOpenAttemptOfAStoppedTaskIsClosedWithNoVerdict(t *testing.T) {
	t.Parallel()

	one := int32(1)
	for name, ask := range map[string]func(w *world, l learner, a, key string) error{
		"GetOpenAttempt": func(w *world, l learner, a, _ string) error {
			_, err := w.learning.GetOpenAttempt(l.ctx, &v1.GetOpenAttemptRequest{ProfileId: l.child, AttemptId: a})
			return err
		},
		"SubmitWork": func(w *world, l learner, a, key string) error {
			_, err := w.attempts.SubmitWork(l.ctx, &v1.SubmitWorkRequest{ProfileId: l.child, AttemptId: a, IdempotencyKey: key,
				TappedChoices: []*v1.TappedChoice{tap(1, 1, "three and four")}})
			return err
		},
		"GetHint": func(w *world, l learner, a, _ string) error {
			_, err := w.attempts.GetHint(l.ctx, &v1.GetHintRequest{ProfileId: l.child, AttemptId: a})
			return err
		},
		"GetRungWords": func(w *world, l learner, a, key string) error {
			_, err := w.attempts.GetRungWords(l.ctx, &v1.GetRungWordsRequest{ProfileId: l.child, AttemptId: a, IdempotencyKey: key, WrongAnswers: &one})
			return err
		},
		"ExplainDifferently": func(w *world, l learner, a, key string) error {
			_, err := w.attempts.ExplainDifferently(l.ctx, &v1.ExplainDifferentlyRequest{ProfileId: l.child, AttemptId: a, IdempotencyKey: key, WrongAnswers: &one})
			return err
		},
		"RaiseRung": func(w *world, l learner, a, key string) error {
			_, err := w.raise(l, l.child, a, 1, nil, key)
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			w := newWorld(t)
			l := w.learner(t)
			a := w.begin(t, l, l.child, "pick").GetAttemptId()
			w.wrongs(t, l, l.child, a, []*v1.TappedChoice{tap(1, 1, "five")})
			w.stop(t, module, "0.0.1", "pick", "answer_leak")
			key := uuid.NewString()
			w.stoppedClosed(t, ask(w, l, a, key), a, 1)
			// Asked again it is closed as it was.
			w.stoppedClosed(t, ask(w, l, a, uuid.NewString()), a, 1)
		})
	}

	t.Run("another begun", func(t *testing.T) {
		t.Parallel()

		w := newWorld(t)
		l := w.learner(t)
		a := w.begin(t, l, l.child, "pick").GetAttemptId()
		w.wrongs(t, l, l.child, a, []*v1.TappedChoice{tap(1, 1, "five")})
		w.stop(t, module, "0.0.1", "pick", "answer_leak")
		if next := w.begin(t, l, l.child, "pairs").GetAttemptId(); w.closeOf(t, next) != "" || w.closeOf(t, a) != "task_stopped" || w.evidenceOf(t, a) != 0 {
			t.Errorf("the attempt before is closed %q with %d pieces of evidence, want task_stopped with none", w.closeOf(t, a), w.evidenceOf(t, a))
		}
	})
}

// A stop that lands while AI is called closes the attempt when the call comes
// back: the request is refused "closed" by the stop, whatever the call gave,
// nothing of it is written, and its key records nothing; an attempt the stop's
// own pass closed meanwhile is refused the same. Words after a correct answer
// are refused "no more words", and are not recorded given.
func TestAStopWhileAIIsCalledGivesNothingOfTheCall(t *testing.T) {
	t.Parallel()

	one := int32(1)
	for name, tc := range map[string]struct {
		wrong int // the wrong answers before the request
		ask   func(t *testing.T, w *world, l learner, a, key string) error
		also  func(t *testing.T, w *world, a string)
	}{
		"SubmitWork": {ask: func(t *testing.T, w *world, l learner, a, key string) error {
			_, err := w.attempts.SubmitWork(l.ctx, &v1.SubmitWorkRequest{ProfileId: l.adult, AttemptId: a, IdempotencyKey: key, Work: sheet(crop(t))})
			return err
		}},
		"SubmitWork, the attempt closed too": {ask: func(t *testing.T, w *world, l learner, a, key string) error {
			_, err := w.attempts.SubmitWork(l.ctx, &v1.SubmitWorkRequest{ProfileId: l.adult, AttemptId: a, IdempotencyKey: key, Work: sheet(crop(t))})
			return err
		}, also: func(t *testing.T, w *world, a string) {
			if _, err := w.pool.Exec(context.Background(), `UPDATE attempts SET close_reason = 'task_stopped', closed_at = now() WHERE id = $1`, a); err != nil {
				t.Errorf("the close meanwhile: %v", err)
			}
		}},
		"GetRungWords": {wrong: 1, ask: func(t *testing.T, w *world, l learner, a, key string) error {
			_, err := w.attempts.GetRungWords(l.ctx, &v1.GetRungWordsRequest{ProfileId: l.adult, AttemptId: a, IdempotencyKey: key, WrongAnswers: &one, Work: sheet(crop(t))})
			return err
		}},
		"ExplainDifferently": {wrong: 1, ask: func(t *testing.T, w *world, l learner, a, key string) error {
			_, err := w.attempts.ExplainDifferently(l.ctx, &v1.ExplainDifferentlyRequest{ProfileId: l.adult, AttemptId: a, IdempotencyKey: key, WrongAnswers: &one})
			return err
		}},
		"RaiseRung": {wrong: 1, ask: func(t *testing.T, w *world, l learner, a, key string) error {
			_, err := w.raise(l, l.adult, a, 1, sheet(crop(t)), key)
			return err
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			w, during := newRacedWorld(t)
			l := w.learner(t)
			a := w.begin(t, l, l.adult, "apples").GetAttemptId()
			for range tc.wrong {
				w.wrongs(t, l, l.adult, a, []*v1.TappedChoice{tap(1, 1, "3")})
			}
			stopped := false
			during.set(func() {
				stopped = true
				w.halted(t, module, "apples")
				if tc.also != nil {
					tc.also(t, w, a)
				}
			})
			key := uuid.NewString()
			err := tc.ask(t, w, l, a, key)
			w.stoppedClosed(t, err, a, tc.wrong)
			if w.keyKept(t, key) || !stopped {
				t.Errorf("the key's record is left: %v; the call went: %v", w.keyKept(t, key), stopped)
			}
		})
	}

	t.Run("GetCorrectAnswerWords", func(t *testing.T) {
		t.Parallel()

		w, during := newRacedWorld(t)
		l := w.learner(t)
		a := w.begin(t, l, l.adult, "apples").GetAttemptId()
		if res, err := w.attempts.SubmitWork(l.ctx, &v1.SubmitWorkRequest{ProfileId: l.adult, AttemptId: a, IdempotencyKey: uuid.NewString(),
			Work: sheet(crop(t))}); err != nil || res.GetSolved() == nil {
			t.Fatalf("the correct reading = %v, %v", res, err)
		}
		during.set(func() { w.halted(t, module, "apples") })
		for _, when := range []string{"stopped meanwhile", "stopped before"} {
			_, err := w.praised(l, l.adult, a, sheet(crop(t)))
			refusedAs(t, err, connect.CodeFailedPrecondition, v1.Cause_CAUSE_NO_MORE_WORDS)
			if w.wordsGiven(t, a) {
				t.Errorf("%s: the words are recorded given", when)
			}
		}
		if got := w.closeOf(t, a); got != "correct" {
			t.Errorf("the attempt closed before the stop is %q, want correct", got)
		}
	})
}

// newRacedWorld is the world of a deployment that admits every call of a task
// of a module for an adult, each of which runs what during holds and then gives
// words, and the reading the right answer of apples.
func newRacedWorld(t *testing.T, opts ...learning.Option) (*world, *meanwhile) {
	t.Helper()
	during := &meanwhile{}
	usage := tutor.Outcome{Kind: tutor.Answered}
	return worldOf(t, gate(t, adultFacts, config.RungAuthor), append([]learning.Option{
		learning.WithReader(func(context.Context, tutor.SheetReading) tutor.SheetRead {
			during.run()
			return answered(read("7"), read("7"))
		}),
		learning.WithWords(func(context.Context, tutor.WordsRequest) tutor.WordsAnswer {
			during.run()
			return tutor.WordsAnswer{Question: "Which numbers did you add?", Outcome: usage}
		}),
		learning.WithCorrect(func(context.Context, tutor.CorrectRequest) tutor.CorrectAnswer {
			during.run()
			return tutor.CorrectAnswer{Words: praise, Outcome: usage}
		}),
	}, opts...)), during
}

// What a request that called AI chooses next, it chooses on the stops of when
// the call came back: the engine is given no task stopped meanwhile, and its
// choice names the stop.
func TestWhatComesAfterACallIsChosenOnTheStopsOfItsEnd(t *testing.T) {
	t.Parallel()

	seen := &inputs{}
	w, during := newRacedWorld(t, learning.WithChosen(seen.see))
	l := w.learner(t)
	a := w.begin(t, l, l.adult, "apples").GetAttemptId()
	during.set(func() { w.halted(t, module, "pick") })
	res, err := w.attempts.SubmitWork(l.ctx, &v1.SubmitWorkRequest{ProfileId: l.adult, AttemptId: a, IdempotencyKey: uuid.NewString(), Work: sheet(crop(t))})
	if err != nil || res.GetSolved() == nil || res.GetNext().GetChoice() == nil {
		t.Fatalf("the correct reading = %v, %v; want it solved with a choice", res, err)
	}
	if got, _, _ := strings.Cut(poolOf(seen.last()), ";"); strings.Contains(got, "pick") || !strings.Contains(got, "pairs") {
		t.Errorf("the engine chose of %q, want no pick", got)
	}
	if n := w.stopsOf(t, res.GetNext().GetChoice().GetChoiceId()); n == 0 {
		t.Error("the choice names no stop, want the one made during the call")
	}
}

// A request whose call came back and that then cannot read the stops is
// unavailable, with nothing written: the attempt stays open, and the same
// request goes again.
func TestACallThatCannotReadTheStopsAfterItWritesNothing(t *testing.T) {
	t.Parallel()

	w, during := newRacedWorld(t)
	l := w.learner(t)
	a := w.begin(t, l, l.adult, "apples").GetAttemptId()
	during.set(func() {
		if _, err := w.pool.Exec(context.Background(), `ALTER TABLE stopped_tasks RENAME TO stopped_tasks_away`); err != nil {
			t.Error(err)
		}
	})
	req := &v1.SubmitWorkRequest{ProfileId: l.adult, AttemptId: a, IdempotencyKey: uuid.NewString(), Work: sheet(crop(t))}
	if _, err := w.attempts.SubmitWork(l.ctx, req); connect.CodeOf(err) != connect.CodeUnavailable {
		t.Errorf("a request that cannot read the stops = %v, want unavailable", err)
	}
	if w.closeOf(t, a) != "" || w.submissionsOf(t, a) != 0 || w.keyKept(t, req.GetIdempotencyKey()) {
		t.Errorf("the attempt is closed %q with %d submissions, its key kept %v; want nothing written", w.closeOf(t, a), w.submissionsOf(t, a), w.keyKept(t, req.GetIdempotencyKey()))
	}
	w.exec(t, `ALTER TABLE stopped_tasks_away RENAME TO stopped_tasks`)
	if res, err := w.attempts.SubmitWork(l.ctx, req); err != nil || res.GetSolved() == nil {
		t.Errorf("the request again = %v, %v; want it solved", res, err)
	}
}

// An answer and the stop of its task at one time end in one of two ways, on
// either order: the verdict, with the attempt closed "correct", or the attempt
// closed by the stop, with no submission; and an attempt neither closed is
// closed by the stop at the next request.
func TestAnAnswerBesideTheStopOfItsTask(t *testing.T) {
	t.Parallel()

	w := postsWorld(t)
	l := w.learner(t)
	for k, task := range []string{"count-1", "count-2", "count-3", "count-4", "count-5", "count-6"} {
		a := w.beginPosts(t, l, l.child, task)
		var wg sync.WaitGroup
		start := make(chan struct{})
		wg.Go(func() {
			<-start
			w.halted(t, posts, task)
		})
		var err error
		ctx := l.alone(t)
		wg.Go(func() {
			<-start
			_, err = w.attempts.SubmitWork(ctx, &v1.SubmitWorkRequest{ProfileId: l.child, AttemptId: a, IdempotencyKey: uuid.NewString(),
				TappedChoices: []*v1.TappedChoice{tap(1, 1, string(rune('2'+k)))}})
		})
		close(start)
		wg.Wait()
		if err != nil {
			w.stoppedClosed(t, err, a, 0)
			continue
		}
		if got := w.closeOf(t, a); got != "correct" {
			t.Errorf("%s: answered, the attempt is closed %q, want correct", task, got)
		}
	}
	if got := w.skillMapOf(t, l, l.child)["count-objects"]; tasksOf(got) != [2]int32{1, 0} {
		t.Errorf("counting = %v after six stops, want the one task left", got)
	}
}

// segmentsAre fails the test unless the run has the places given of the segments
// ended and of those stopped.
func segmentsAre(t *testing.T, what string, ended, stopped []int32, wantEnded, wantStopped []int32) {
	t.Helper()
	if !slices.Equal(ended, wantEnded) || !slices.Equal(stopped, wantStopped) {
		t.Errorf("%s: the segments ended = %v and stopped = %v, want %v and %v", what, ended, stopped, wantEnded, wantStopped)
	}
}

// A lesson goes past the segment of a task stopped: a run open on it has its
// attempt closed by the next request on the run and goes on, the segment ended;
// one not come to is named stopped, not ended, begins no attempt and asks none
// for the segments after it and for "lesson done". The run ends "passed".
func TestALessonGoesPastAStoppedTask(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	l := w.learner(t)
	first := w.open(t, l, l.child, "basics").GetLessonRunId()
	pick, err := w.segment(l, l.child, first, 2)
	if err != nil {
		t.Fatal(err)
	}
	w.stop(t, module, "0.0.1", "pick", "wrong_key")
	run, err := w.run(l, l.child, first)
	if err != nil || run.GetOpenAttempt() != nil || w.closeOf(t, pick.GetAttemptId()) != "task_stopped" || w.endOf(t, first) != "" {
		t.Fatalf("the run = %v, %v, its attempt closed %q; want the run open and the attempt closed by the stop", run, err, w.closeOf(t, pick.GetAttemptId()))
	}
	segmentsAre(t, "the run whose attempt the stop closed", run.GetEndedSegments(), run.GetStoppedSegments(), []int32{2}, nil)
	if got := listed(w.lessons(t, l, l.child)); !strings.HasPrefix(got, "basics OPEN 0 [2]") {
		t.Errorf("the lessons = %s, want segment 2 ended", got)
	}
	_, err = w.segment(l, l.child, first, 2)
	refusedAs(t, err, connect.CodeFailedPrecondition, v1.Cause_CAUSE_SEGMENT_UNAVAILABLE)
	pairs, err := w.segment(l, l.child, first, 4)
	if err != nil {
		t.Fatal(err)
	}
	if next := w.solved(t, l, l.child, pairs.GetAttemptId()); next.GetSegment() != 5 {
		t.Errorf("next = %v, want segment 5", next)
	}
	if done, err := w.complete(l, l.child, first); err != nil || done.GetEnd().GetReason() != v1.RunEndReason_RUN_END_REASON_PASSED {
		t.Errorf("lesson done = %v, %v; want it passed", done, err)
	}

	again := w.open(t, l, l.child, "basics")
	id := again.GetLessonRunId()
	segmentsAre(t, "a run after the stop", again.GetEndedSegments(), again.GetStoppedSegments(), nil, []int32{2})
	if got := listed(w.lessons(t, l, l.child)); strings.Contains(got, "[2]") {
		t.Errorf("the lessons = %s, want no segment ended", got)
	}
	_, err = w.segment(l, l.child, id, 2)
	r := refusedAs(t, err, connect.CodeFailedPrecondition, v1.Cause_CAUSE_SEGMENT_UNAVAILABLE)
	segmentsAre(t, "the refusal of the segment stopped", r.GetEndedSegments().GetPlaces(), r.GetEndedSegments().GetStoppedPlaces(), nil, []int32{2})
	_, err = w.complete(l, l.child, id)
	r = refusedAs(t, err, connect.CodeFailedPrecondition, v1.Cause_CAUSE_SEGMENTS_NOT_ENDED)
	segmentsAre(t, "the refusal of the end", r.GetEndedSegments().GetPlaces(), r.GetEndedSegments().GetStoppedPlaces(), nil, []int32{2})
	if pairs, err = w.segment(l, l.child, id, 4); err != nil {
		t.Fatal(err)
	}
	w.stop(t, module, "0.0.1", "pairs", "answer_leak")
	// "Lesson done" itself closes the attempt the stop left open.
	if done, err := w.complete(l, l.child, id); err != nil || done.GetEnd().GetReason() != v1.RunEndReason_RUN_END_REASON_PASSED || w.closeOf(t, pairs.GetAttemptId()) != "task_stopped" {
		t.Errorf("lesson done = %v, %v, the attempt closed %q; want it passed", done, err, w.closeOf(t, pairs.GetAttemptId()))
	}

	// An open attempt closed by a request on it leaves the run open; a lesson
	// whose one task is stopped is done at once.
	grown := w.open(t, l, l.adult, "grown").GetLessonRunId()
	a, err := w.segment(l, l.adult, grown, 1)
	if err != nil {
		t.Fatal(err)
	}
	w.stop(t, module, "0.0.1", "grown-ups", "unsuitable_content")
	_, err = w.submit(l, l.adult, a.GetAttemptId(), tap(1, 1, "a dozen"))
	w.stoppedClosed(t, err, a.GetAttemptId(), 0)
	if got := w.endOf(t, grown); got != "" {
		t.Errorf("the run ended %q with its attempt, want it open", got)
	}
	if _, err := w.complete(l, l.adult, grown); err != nil {
		t.Errorf("lesson done = %v, want it passed", err)
	}
	if run := w.open(t, l, l.adult, "grown"); !slices.Equal(run.GetStoppedSegments(), []int32{1}) {
		t.Errorf("the lesson of one task stopped = %v, want its segment stopped", run)
	} else if _, err := w.complete(l, l.adult, run.GetLessonRunId()); err != nil {
		t.Errorf("lesson done = %v, want it passed", err)
	}
}

// "Something else" on a segment whose task is stopped gives the open lesson again,
// which goes on past it: the stop closed the attempt, and the learner left none.
func TestSomethingElseOnAStoppedSegmentGoesOnWithTheLesson(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	l := w.learner(t)
	run := w.open(t, l, l.child, "basics").GetLessonRunId()
	pick, err := w.segment(l, l.child, run, 2)
	if err != nil {
		t.Fatal(err)
	}
	w.stop(t, module, "0.0.1", "pick", "answer_leak")
	c, err := w.chooseNext(l, l.child)
	if err != nil || c.GetKind() != v1.ChoiceKind_CHOICE_KIND_LESSON || w.closeOf(t, pick.GetAttemptId()) != "task_stopped" {
		t.Fatalf("something else = %v, %v, the attempt closed %q; want the lesson, and the attempt closed by the stop", c, err, w.closeOf(t, pick.GetAttemptId()))
	}
	res, err := w.learning.OpenLesson(l.ctx, &v1.OpenLessonRequest{ProfileId: l.child, ChoiceId: c.GetChoiceId()})
	if err != nil || res.GetRun().GetLessonRunId() != run || !slices.Equal(res.GetRun().GetEndedSegments(), []int32{2}) {
		t.Errorf("the lesson of the choice = %v, %v; want the run open, past segment 2", res, err)
	}
}

// What comes next in a lesson after a segment is the next one whose task is not
// stopped, and no segment is left when every one after it is.
func TestWhatComesNextInALessonSkipsAStoppedTask(t *testing.T) {
	t.Parallel()

	built(t)
	inARow := packagestest.OwnEdited(t, "choices", "1.0.0", func(path string, data []byte) []byte {
		if path == "lessons/basics.yaml" {
			return []byte("id: basics\ntitle: In a row\nskills: [comparing, adding]\nsegments:\n  - task: pick\n  - task: pairs\n  - task: greater\n")
		}
		return data
	})
	w := worldAt(t, inARow, gate(t, "", config.RungFull), nil)
	l := w.learner(t)
	w.stop(t, module, "0.0.1", "pairs", "answer_leak")
	next := func() *v1.Next {
		t.Helper()
		a, err := w.segment(l, l.child, w.open(t, l, l.child, "basics").GetLessonRunId(), 1)
		if err != nil {
			t.Fatal(err)
		}
		return w.solved(t, l, l.child, a.GetAttemptId())
	}
	if got := next(); got.GetSegment() != 3 {
		t.Errorf("next = %v, want segment 3", got)
	}
	w.exec(t, `UPDATE lesson_runs SET end_reason = 'abandoned', ended_at = now() WHERE profile_id = $1`, l.child)
	w.stop(t, module, "0.0.1", "greater", "answer_leak")
	if got := next(); !got.GetSegmentsEnded() {
		t.Errorf("next = %v, want no segment left", got)
	}
}

// hooked is the scripted stub whose reading of a statement runs what during
// holds.
type hooked struct {
	*scripted
	during *meanwhile
}

func (h *hooked) ReadStatement(ctx context.Context, p tutor.PaperTask, own string) tutor.StatementRead {
	h.during.run()
	return h.scripted.ReadStatement(ctx, p, own)
}

// A module solved on the sheet leaves a task stopped off its page and out of its
// progress, and begins it anew for nobody. An open attempt of it is closed by
// the next request on it, and by the end of a call of AI it was stopped during,
// with no Check, words or strokes. The other attempts of the page go on.
func TestTheSheetHoldsNoStoppedTask(t *testing.T) {
	t.Parallel()

	page := func(w *world, l learner, req *v1.BeginPaperAttemptsRequest) (*v1.BeginPaperAttemptsResponse, error) {
		req.ProfileId, req.IdempotencyKey, req.PageId = l.adult, uuid.NewString(), "module.example.choices"
		return w.paper.BeginPaperAttempts(l.ctx, req)
	}
	begun := func(t *testing.T, w *world, l learner) []string {
		t.Helper()
		res, err := page(w, l, &v1.BeginPaperAttemptsRequest{ModuleId: module})
		if err != nil {
			t.Fatal(err)
		}
		return res.GetAttemptIds()
	}

	t.Run("the page", func(t *testing.T) {
		t.Parallel()

		w := newStubSheetWorld(t)
		l := w.learner(t)
		was := begun(t, w, l)
		// The first task of the page is the first by its ID.
		w.stop(t, module, "0.0.1", "apples", "wrong_key")
		res, err := page(w, l, &v1.BeginPaperAttemptsRequest{ModuleId: module})
		if err != nil || len(res.GetAttemptIds()) != len(was)-1 || len(res.GetTasks()) != len(was)-1 {
			t.Fatalf("the page = %v, %v; want one task less than %d", res, err, len(was))
		}
		for _, view := range res.GetTasks() {
			if bytes.Contains(view.GetJson(), []byte(`"apples"`)) {
				t.Errorf("the page holds the task stopped: %s", view.GetJson())
			}
		}
		connected, err := w.modules.ListConnectedModules(l.ctx, &v1.ListConnectedModulesRequest{ProfileId: l.adult})
		if err != nil || len(connected.GetModules()[0].GetSheetSolved()) != len(was)-1 {
			t.Errorf("the progress = %v, %v; want one task less", connected, err)
		}
		_, err = page(w, l, &v1.BeginPaperAttemptsRequest{Tasks: 1, Renews: was[0]})
		refusedAs(t, err, connect.CodeFailedPrecondition, v1.Cause_CAUSE_NO_CURRENT_VERSION)
		if _, err := page(w, l, &v1.BeginPaperAttemptsRequest{Tasks: 1, Renews: was[1]}); err != nil {
			t.Errorf("another task begun anew = %v", err)
		}
		w.exec(t, `UPDATE attempts SET last_action_at = now() - interval '8 days' WHERE id = $1`, was[0])
		_, err = w.attempts.SubmitWork(l.ctx, &v1.SubmitWorkRequest{ProfileId: l.adult, AttemptId: was[0], IdempotencyKey: uuid.NewString(),
			Work: paperWork(t, formulaStatement, pngOf(t, rightWork[0], rightWork[1]))})
		w.stoppedClosed(t, err, was[0], 0)
		if v := slotOf(t, w.submitPaper(t, l, was[1], rightWork)); v.GetVerdict() != "correct" {
			t.Errorf("the Check of the next task = %v, want correct", v)
		}
	})

	for name, tc := range map[string]struct {
		checked bool // whether the attempt has a Check first
		ask     func(t *testing.T, w *world, l learner, a, key string) error
	}{
		"SubmitWork": {ask: func(t *testing.T, w *world, l learner, a, key string) error {
			_, err := w.attempts.SubmitWork(l.ctx, &v1.SubmitWorkRequest{ProfileId: l.adult, AttemptId: a, IdempotencyKey: key,
				Work: paperWork(t, formulaStatement, pngOf(t, rightWork[0], rightWork[1]))})
			return err
		}},
		"GetOpeningWords": {ask: func(t *testing.T, w *world, l learner, a, key string) error {
			_, err := w.opening(t, l, l.adult, a, key)
			return err
		}},
		"ReadStatement": {ask: func(t *testing.T, w *world, l learner, a, key string) error {
			_, err := w.recognise(t, l, a, formulaStatement, key)
			return err
		}},
		"AskTutor": {checked: true, ask: func(t *testing.T, w *world, l learner, a, key string) error {
			_, err := w.ask(t, l, a, key, "What should I do first?")
			return err
		}},
		"ExplainDifferently": {checked: true, ask: func(t *testing.T, w *world, l learner, a, key string) error {
			one := int32(1)
			_, err := w.attempts.ExplainDifferently(l.ctx, &v1.ExplainDifferentlyRequest{ProfileId: l.adult, AttemptId: a, IdempotencyKey: key, WrongAnswers: &one})
			return err
		}},
		"AskGrownUp": {ask: func(t *testing.T, w *world, l learner, a, key string) error {
			_, err := w.grownUp(t, l, l.adult, a, key, "Solve it")
			return err
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			during := &meanwhile{}
			g := stubGate(t)
			s := &scripted{Stub: tutorstub.New(g), during: during.run}
			w := sheetWorldOf(t, g, []learning.Option{learning.WithTutor(&hooked{s, during}),
				learning.WithPaperWords(func(context.Context, tutor.PaperWordsRequest) tutor.WordsAnswer {
					during.run()
					return tutor.WordsAnswer{Question: "What do you know already?", Outcome: tutor.Outcome{Kind: tutor.Answered}}
				}),
				learning.WithDrawing(func(context.Context, tutor.GrownUpRequest) tutor.GrownUpAnswer {
					during.run()
					return drawnAct
				})})
			l := w.learner(t)
			a := begun(t, w, l)[0]
			submissions := 0
			if tc.checked {
				w.submitPaper(t, l, a, wrongWork)
				submissions = w.submissionsOf(t, a)
			}
			stopped := false
			during.set(func() {
				stopped = true
				w.halted(t, module, "apples")
			})
			key := uuid.NewString()
			err := tc.ask(t, w, l, a, key)
			if !stopped {
				t.Fatalf("no call went: %v", err)
			}
			if r := refusedAs(t, err, connect.CodeFailedPrecondition, v1.Cause_CAUSE_ATTEMPT_CLOSED); r.GetCloseReason() != v1.CloseReason_CLOSE_REASON_TASK_STOPPED {
				t.Errorf("the refusal = %v, want the attempt closed by the stop", r)
			}
			if w.closeOf(t, a) != "task_stopped" || w.keyKept(t, key) || w.submissionsOf(t, a) > submissions || w.paperReading(t, a) != nil {
				t.Errorf("the attempt is closed %q, its key kept %v; want nothing of the call written", w.closeOf(t, a), w.keyKept(t, key))
			}
		})
	}
}
