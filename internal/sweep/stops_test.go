package sweep_test

import (
	"log/slog"
	"testing"
	"time"

	learnermodel "github.com/altnovatrail/learner-model"
	"github.com/jackc/pgx/v5"

	"github.com/altnovatrail/api/internal/logging"
	"github.com/altnovatrail/api/internal/model"
	"github.com/altnovatrail/api/internal/packages/packagestest"
	"github.com/altnovatrail/api/internal/store"
	"github.com/altnovatrail/api/internal/sweep"
)

// The job settles each profile on the tasks stopped by then: the evidence of
// one stopped for a wrong key goes to the journal, and its state, under the
// number of the stop, leaves it out. An item that cannot read the stops fails,
// and writes nothing.
func TestTheJobSettlesOnTheStoppedTasks(t *testing.T) {
	t.Parallel()

	w := newWorldOn(t, "")
	today := time.Now().UTC()
	profile := w.profile(t, w.account(t, "uid-learner", today), today, true)
	attempt := w.attempt(t, profile, string(choices.Digest), "", "1 hour")
	if _, err := w.pool.Exec(t.Context(), `UPDATE attempts SET close_reason = 'unchecked', closed_at = now() WHERE id = $1`, attempt); err != nil {
		t.Fatal(err)
	}
	var added []store.StoppedTask
	if err := pgx.BeginFunc(t.Context(), w.pool, func(tx pgx.Tx) (err error) {
		added, err = store.StopTasks(t.Context(), tx, []store.StoppedTask{{ModuleID: "example/choices", ModuleVersion: "1.0.0", TaskID: "pick", Reason: "wrong_key"}})
		return err
	}); err != nil {
		t.Fatal(err)
	}

	down := sweep.New(failing{Pool: w.pool, failOn: "FROM stopped_tasks"}, w.set, w.model, w.rights, w.signin, settle,
		logging.New(&w.log, slog.LevelDebug)).Run(t.Context(), time.Now())
	if s := step(t, down, logging.StepEvidence); s.Failed != 1 || s.Done != 0 || w.count(t, "evidence") != 0 {
		t.Errorf("%+v with the stops unread, want the profile failed and no evidence", s)
	}

	report := w.run(t)
	if s := step(t, report, logging.StepEvidence); !report.Clean() || s.Done != 1 || w.count(t, "evidence WHERE profile_id = $1", profile) != 1 {
		t.Fatalf("report = %+v, want the evidence owed in the journal", report)
	}
	state, err := store.SkillStateOf(t.Context(), w.pool, profile)
	if err != nil || state.Mark.Stops != added[0].Number || state.LastSeq != 1 {
		t.Fatalf("the cache = %+v, %v; want it under the stop %d", state.Mark, err, added[0].Number)
	}
	if folded, err := learnermodel.DecodeState(state.State); err != nil || len(folded.Modules) != 0 {
		t.Errorf("the state = %+v, %v; want the fold of nothing", folded, err)
	}
}

// stop stops the task pick of example/choices at a version nobody has an
// attempt on: the giving stops at every version, and so does what is open.
func (w *world) stop(t *testing.T) {
	t.Helper()
	if _, err := w.pool.Exec(t.Context(), `INSERT INTO stopped_tasks (module_id, module_version, task_id, reason)
		VALUES ('example/choices', '9.0.0', 'pick', 'answer_leak')`); err != nil {
		t.Fatal(err)
	}
}

// The daily job closes "task_stopped" the open attempts of a stopped task, of a
// module and of a module's on the sheet, however long each was idle: not
// "abandoned", so that the wrong answers give no evidence. The lesson run goes
// on, and what is of another task, or of an account being deleted, stays.
func TestTheDailyJobClosesTheStoppedBeforeTheAbandoned(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	today := time.Now().UTC()
	account := w.account(t, "uid-learner", today)
	idle, inLesson := w.profile(t, account, today, true), w.profile(t, account, today, false)
	attempt := w.attempt(t, idle, string(choices.Digest), "", "8 days")
	if _, err := w.pool.Exec(t.Context(), `UPDATE attempts SET wrong_answers = 1 WHERE id = $1`, attempt); err != nil {
		t.Fatal(err)
	}
	run := w.lessonRun(t, inLesson, string(choices.Digest))
	segment := w.attempt(t, inLesson, string(choices.Digest), run, "1 hour")
	paper := func(task string) string {
		return w.id(t, `INSERT INTO attempts (profile_id, kind, paper_page, started_at, last_action_at, sheet_module, sheet_task)
			VALUES ($1, 'paper', 'page', now() - interval '9 days', now() - interval '8 days', 'example/choices', $2) RETURNING id`, idle, task)
	}
	sheet, another := paper("pick"), paper("pairs")
	deleting := w.account(t, "uid-deleting", today)
	deletingAttempt := w.attempt(t, w.profile(t, deleting, today, true), string(choices.Digest), "", "1 hour")
	if _, err := w.pool.Exec(t.Context(), `UPDATE accounts SET deleting_at = now() WHERE id = $1`, deleting); err != nil {
		t.Fatal(err)
	}
	w.stop(t)

	report := w.run(t)
	if s := step(t, report, logging.StepStoppedAttempts); !report.Clean() || s.Done != 3 {
		t.Fatalf("report = %+v, want the three attempts of the task closed", report)
	}
	for _, id := range []string{attempt, segment, sheet} {
		if got := w.closed(t, id); got != "task_stopped" {
			t.Errorf("attempt closed %s, want task_stopped", got)
		}
	}
	if got := w.closed(t, another); got != "abandoned" {
		t.Errorf("the attempt of another task closed %s, want abandoned", got)
	}
	if w.ended(t, run) != "open" || w.closed(t, deletingAttempt) != "open" || w.count(t, "evidence") != 0 {
		t.Errorf("the run %s, the attempt of the account being deleted %s, evidence %d; want both open and none",
			w.ended(t, run), w.closed(t, deletingAttempt), w.count(t, "evidence"))
	}
}

// The job after a rollout of an image whose index withdraws a task closes what is
// open on it, with no stop of the operator.
func TestTheJobAfterARolloutClosesTheTasksItsIndexWithdraws(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	w.set = packagestest.Set(t, packagestest.Entry{Pkg: choices, Release: "v0.1.0", WithdrawnTasks: map[string]string{"pick": "wrong_key"}})
	m, err := model.New(w.set, "v0.1.6")
	if err != nil {
		t.Fatal(err)
	}
	w.model = m
	today := time.Now().UTC()
	profile := w.profile(t, w.account(t, "uid-learner", today), today, true)
	attempt := w.attempt(t, profile, string(choices.Digest), "", "1 hour")
	report := w.after(t)
	if s := step(t, report, logging.StepStoppedAttempts); !report.Clean() || s.Done != 1 || w.closed(t, attempt) != "task_stopped" {
		t.Errorf("report = %+v, the attempt %s; want it closed by the withdrawal of its task", report, w.closed(t, attempt))
	}
	if s := step(t, w.run(t), logging.StepStoppedAttempts); !s.Finished || s.Done != 0 {
		t.Errorf("%+v by the daily job, want nothing left", s)
	}
}

// The pass after a stop closes "unchecked" an attempt whose package the image no
// longer gives, as a request on it would, so that its lesson run ends; the job
// after a rollout has closed it so before its step of the stopped tasks.
func TestAStoppedTaskOnAPackageNoLongerGivenIsUnchecked(t *testing.T) {
	t.Parallel()

	w := newWorldOn(t, "answer_leak")
	today := time.Now().UTC()
	profile := w.profile(t, w.account(t, "uid-learner", today), today, true)
	run := w.lessonRun(t, profile, string(choices.Digest))
	attempt := w.attempt(t, profile, string(choices.Digest), run, "1 hour")
	w.stop(t)

	report := sweep.Stopped(w.pool, w.set, w.model, logging.New(&w.log, slog.LevelDebug)).Run(t.Context(), time.Now())
	if s := step(t, report, logging.StepStoppedAttempts); len(report) != 1 || !report.Clean() || s.Done != 1 {
		t.Errorf("report = %+v, want the one step with the attempt closed", report)
	}
	if w.closed(t, attempt) != "unchecked" || w.ended(t, run) != "unchecked" {
		t.Errorf("the attempt %s, the run %s; want both unchecked", w.closed(t, attempt), w.ended(t, run))
	}
	if s := step(t, w.after(t), logging.StepStoppedAttempts); !s.Finished || s.Done != 0 {
		t.Errorf("%+v after a rollout, want nothing left", s)
	}
}

// With the stops or the attempts unread the step ends there and the pass is not
// clean; an attempt whose run cannot be held fails and stays open.
func TestThePassAfterAStopSaysWhatFailed(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	today := time.Now().UTC()
	attempt := w.attempt(t, w.profile(t, w.account(t, "uid-learner", today), today, true), string(choices.Digest), "", "1 hour")
	w.stop(t)
	pass := func(db sweep.DB) sweep.Step {
		return step(t, sweep.Stopped(db, w.set, w.model, logging.New(&w.log, slog.LevelDebug)).Run(t.Context(), time.Now()), logging.StepStoppedAttempts)
	}
	if s := pass(failing{Pool: w.pool, failOn: "FOR UPDATE OF r"}); !s.Finished || s.Failed != 1 || s.Done != 0 || w.closed(t, attempt) != "open" {
		t.Errorf("%+v with the run not held, the attempt %s; want one failed and open", s, w.closed(t, attempt))
	}
	if _, err := w.pool.Exec(t.Context(), `ALTER TABLE attempts RENAME TO attempts_away`); err != nil {
		t.Fatal(err)
	}
	if s := pass(w.pool); s.Finished || s.Failed != 1 {
		t.Errorf("%+v with the attempts unread, want the step not finished", s)
	}
	if _, err := w.pool.Exec(t.Context(), `ALTER TABLE stopped_tasks RENAME TO stopped_away`); err != nil {
		t.Fatal(err)
	}
	if s := pass(w.pool); s.Finished || s.Failed != 1 {
		t.Errorf("%+v with the stops unread, want the step not finished", s)
	}
}
