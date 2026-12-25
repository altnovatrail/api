package store_test

import (
	"errors"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/altnovatrail/api/internal/store"
)

// The work on a task is counted by its rows: what is done at the versions asked
// for, what is open at any of them, and neither of another task. A count that
// fails gives the failure.
func TestTheWorkOnATaskIsCounted(t *testing.T) {
	t.Parallel()

	r := newRich(t)
	ctx := t.Context()
	of, err := store.TaskOfAttempt(ctx, r.pool, r.profile, r.attempt)
	if err != nil {
		t.Fatal(err)
	}
	if versions, sheet, err := store.TaskVersions(ctx, r.pool, of.ModuleID, of.TaskID); err != nil || sheet || !slices.Equal(versions, []string{of.ModuleVersion}) {
		t.Errorf("TaskVersions = %v, %v; want the attempt's", versions, err)
	}
	if versions, sheet, err := store.TaskVersions(ctx, r.pool, of.ModuleID, "none"); err != nil || sheet || len(versions) != 0 {
		t.Errorf("TaskVersions of no task = %v, %v; want none", versions, err)
	}
	if w, err := store.WorkOnTask(ctx, r.pool, of.ModuleID, of.TaskID, []string{of.ModuleVersion}); err != nil ||
		w.Closed != 1 || w.Evidence != 1 || w.ClosedProfiles != 1 {
		t.Errorf("WorkOnTask = %+v, %v; want the attempt with its evidence", w, err)
	}
	if w, err := store.WorkOnTask(ctx, r.pool, of.ModuleID, of.TaskID, []string{}); err != nil || w.Closed != 0 || w.Evidence != 0 {
		t.Errorf("WorkOnTask at no version = %+v, %v; want nothing done", w, err)
	}

	for failOn, call := range map[string]func(tx pgx.Tx) error{
		"array_agg(DISTINCT module_version)": func(tx pgx.Tx) error {
			_, _, err := store.TaskVersions(ctx, tx, of.ModuleID, of.TaskID)
			return err
		},
		"t.closed_at IS NULL": func(tx pgx.Tx) error {
			_, err := store.WorkOnTask(ctx, tx, of.ModuleID, of.TaskID, nil)
			return err
		},
		"t.closed_at IS NOT NULL": func(tx pgx.Tx) error {
			_, err := store.WorkOnTask(ctx, tx, of.ModuleID, of.TaskID, nil)
			return err
		},
		"FROM lesson_runs r": func(tx pgx.Tx) error {
			_, err := store.CountOpenRuns(ctx, tx, "example/m/lesson/l1", nil)
			return err
		},
	} {
		if err := pgx.BeginFunc(ctx, &flaky{Pool: r.pool, failOn: failOn}, call); !errors.Is(err, errDown) {
			t.Errorf("failing on %q = %v, want the failure", failOn, err)
		}
	}
}
