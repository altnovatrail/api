package store_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/altnovatrail/api/internal/store"
)

// The task of an attempt is read of its row, open or closed; one of another
// profile is not found.
func TestTheTaskOfAnAttemptIsItsRows(t *testing.T) {
	t.Parallel()

	r := newRich(t)
	ctx := t.Context()
	got, err := store.TaskOfAttempt(ctx, r.pool, r.profile, r.attempt)
	var want store.TaskRef
	if err := r.pool.QueryRow(ctx, `SELECT module_id, module_version, task_id FROM attempts WHERE id = $1 AND closed_at IS NOT NULL`,
		r.attempt).Scan(&want.ModuleID, &want.ModuleVersion, &want.TaskID); err != nil {
		t.Fatal(err)
	}
	if err != nil || got != want || got.TaskID == "" {
		t.Errorf("TaskOfAttempt = %+v, %v; want %+v", got, err, want)
	}
	if _, err := store.TaskOfAttempt(ctx, r.pool, r.account, r.attempt); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("TaskOfAttempt of another profile = %v, want ErrNotFound", err)
	}
}

// The migration of the reports of tasks keeps every report there is, naming no
// task, and a report the release before it writes after; a report of a task
// names all three of its module, version and task and no words, one of anything
// else names none of them, and a wrong verdict is of a task alone.
func TestTheMigrationOfTheReportsOfTasksKeepsTheRest(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	pool, migrate := migratedTo(t, "0055")
	before := `INSERT INTO problem_reports (reply, rung, words, kind, text, created_at) VALUES
		('rung', 1, 'The words.', 'wrong', '', now()), ('portrait_letter', NULL, repeat('w', 8000), 'other', '', now())`
	if _, err := pool.Exec(ctx, before); err != nil {
		t.Fatal(err)
	}
	migrate()
	if _, err := pool.Exec(ctx, before); err != nil {
		t.Errorf("a report of the release before = %v", err)
	}
	if n := count(t, pool, "problem_reports WHERE num_nonnulls(module_id, module_version, task_id) = 0"); n != 4 {
		t.Errorf("%d reports name no task, want the four", n)
	}
	const columns = `INSERT INTO problem_reports (reply, rung, words, kind, text, created_at, module_id, module_version, task_id) VALUES `
	if _, err := pool.Exec(ctx, columns+`('task', NULL, '', 'wrong_verdict', 'Why.', now(), 'example/m', '1.0.0', 'sum'),
		('task', NULL, '', 'unclear', '', now(), 'example/m', '1.0.0', 'sum')`); err != nil {
		t.Errorf("a report of a task = %v", err)
	}
	for name, row := range map[string]string{
		"a task with words":                `('task', NULL, 'w', 'wrong', '', now(), 'example/m', '1.0.0', 'sum')`,
		"a task with a rung":               `('task', 1, '', 'wrong', '', now(), 'example/m', '1.0.0', 'sum')`,
		"a task with no version":           `('task', NULL, '', 'wrong', '', now(), 'example/m', NULL, 'sum')`,
		"a task with none named":           `('task', NULL, '', 'wrong', '', now(), NULL, NULL, NULL)`,
		"a rung with a task":               `('rung', 1, 'w', 'wrong', '', now(), 'example/m', '1.0.0', 'sum')`,
		"a rung with no words":             `('rung', 1, '', 'wrong', '', now(), NULL, NULL, NULL)`,
		"a rung with 4001 characters":      `('rung', 1, repeat('w', 4001), 'wrong', '', now(), NULL, NULL, NULL)`,
		"a rung with a wrong verdict":      `('rung', 1, 'w', 'wrong_verdict', '', now(), NULL, NULL, NULL)`,
		"a task with 1001 characters more": `('task', NULL, '', 'wrong', repeat('t', 1001), now(), 'example/m', '1.0.0', 'sum')`,
	} {
		if _, err := pool.Exec(ctx, columns+row); err == nil {
			t.Errorf("a report of %s was kept", name)
		}
	}
}

// The reports of tasks are counted by the task, its version and the kind, with
// the day the earliest not reviewed is to be reviewed by, and the reports of the
// tutor's words are no part of them. The list to review names the task of each.
func TestTheReportsOfTasksAreCounted(t *testing.T) {
	t.Parallel()

	r := newRich(t)
	ctx := t.Context()
	first := time.Date(2026, 11, 12, 9, 0, 0, 0, time.UTC)
	sum := store.TaskRef{ModuleID: "example/m", ModuleVersion: "1.0.0", TaskID: "sum"}
	later := store.TaskRef{ModuleID: "example/m", ModuleVersion: "1.1.0", TaskID: "sum"}
	write := func(of store.TaskRef, kind string, at time.Time) string {
		t.Helper()
		var id string
		if err := pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) (err error) {
			id, err = store.WriteReport(ctx, tx, r.account, r.profile, store.Report{AttemptID: r.attempt, Reply: store.ReplyTask, Task: of,
				Kind: kind, Text: "What I saw.", CreatedAt: at})
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return id
	}
	reviewed := write(sum, "wrong_verdict", first)
	write(sum, "wrong_verdict", first.Add(time.Hour))
	write(sum, "wrong_verdict", first.Add(2*time.Hour))
	if err := store.ReviewReport(ctx, r.pool, write(sum, "unclear", first)); err != nil {
		t.Fatal(err)
	}
	if err := store.ReviewReport(ctx, r.pool, reviewed); err != nil {
		t.Fatal(err)
	}
	write(later, "wrong_verdict", first)

	want := []store.TaskReports{
		{TaskRef: sum, Kind: "unclear", Count: 1, First: first, Last: first},
		{TaskRef: sum, Kind: "wrong_verdict", Count: 3, Waiting: 2, First: first, Last: first.Add(2 * time.Hour),
			ReviewBy: first.Add(time.Hour + store.ReviewWithin)},
		{TaskRef: later, Kind: "wrong_verdict", Count: 1, Waiting: 1, First: first, Last: first, ReviewBy: first.Add(store.ReviewWithin)},
	}
	got, err := store.ReportsOfTasks(ctx, r.pool, store.ReviewWithin)
	if err != nil || len(got) != len(want) {
		t.Fatalf("ReportsOfTasks = %+v, %v; want %+v", got, err, want)
	}
	for i, g := range got {
		g.First, g.Last = g.First.UTC(), g.Last.UTC()
		if !g.ReviewBy.IsZero() {
			g.ReviewBy = g.ReviewBy.UTC()
		}
		if g != want[i] {
			t.Errorf("reports %d = %+v, want %+v", i, g, want[i])
		}
	}

	waiting, err := store.ReportsToReview(ctx, r.pool, store.ReviewWithin)
	if err != nil || len(waiting) != 3 || waiting[0].Task != later || waiting[1].Task != sum || waiting[1].Words != "" {
		t.Errorf("ReportsToReview = %+v, %v; want the three with their tasks", waiting, err)
	}
	if err := pgx.BeginFunc(ctx, &flaky{Pool: r.pool, failOn: "WHERE reply = 'task'"}, func(tx pgx.Tx) error {
		_, err := store.ReportsOfTasks(ctx, tx, store.ReviewWithin)
		return err
	}); !errors.Is(err, errDown) {
		t.Errorf("ReportsOfTasks on a failure = %v, want it", err)
	}
	if err := pgx.BeginFunc(ctx, &flaky{Pool: r.pool, failOn: "SELECT kind, coalesce(module_id"}, func(tx pgx.Tx) error {
		_, err := store.TaskOfAttempt(ctx, tx, r.profile, r.attempt)
		return err
	}); !errors.Is(err, errDown) {
		t.Errorf("TaskOfAttempt on a failure = %v, want it", err)
	}
}

// The reports of tasks go by the terms of every report: with the account they
// lose its IDs and keep the task, and they are deleted a year after the review.
func TestAReportOfATaskOutlivesTheAccount(t *testing.T) {
	t.Parallel()

	r := newRich(t)
	ctx := t.Context()
	of := store.TaskRef{ModuleID: "example/m", ModuleVersion: "1.0.0", TaskID: "sum"}
	if err := pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
		id, err := store.WriteReport(ctx, tx, r.account, r.profile, store.Report{AttemptID: r.attempt, Reply: store.ReplyTask, Task: of,
			Kind: "wrong", Text: strings.Repeat("t", 1000), CreatedAt: time.Now()})
		if err != nil {
			return err
		}
		if err := store.ReviewReport(ctx, tx, id); err != nil {
			return err
		}
		return store.ClearAccount(ctx, tx, r.account)
	}); err != nil {
		t.Fatal(err)
	}
	kept := `problem_reports WHERE num_nonnulls(account_id, profile_id, attempt_id) = 0 AND module_id = 'example/m'
		AND module_version = '1.0.0' AND task_id = 'sum' AND char_length(text) = 1000`
	if n := count(t, r.pool, kept); n != 1 {
		t.Errorf("%d reports kept with the task and no ID, want 1", n)
	}
	if _, err := store.DropReports(ctx, r.pool, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if n := count(t, r.pool, kept); n != 0 {
		t.Errorf("%d reports kept past their term, want none", n)
	}
}
