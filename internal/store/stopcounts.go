package store

import (
	"context"
	"fmt"
)

// TaskVersions is the versions of the module that the profiles' attempts of its
// task, by its local ID, were on: a version that left the image, whose package
// cannot be asked, held the task if one is named here. onSheet says whether an
// attempt is of the task on the sheet, which keeps no version.
func TaskVersions(ctx context.Context, db Querier, module, task string) (versions []string, onSheet bool, err error) {
	if err := db.QueryRow(ctx, `SELECT coalesce(array_agg(DISTINCT module_version), '{}'),
			EXISTS (SELECT 1 FROM attempts WHERE sheet_module = $1 AND sheet_task = $2)
		FROM attempts WHERE module_id = $1 AND task_id = $2`, module, task).Scan(&versions, &onSheet); err != nil {
		return nil, false, fmt.Errorf("store: read the versions of the task: %w", err)
	}
	return versions, onSheet, nil
}

// TaskWork is how much is open and done on a task of a module: counts alone.
type TaskWork struct {
	// Open is the open attempts of the task at any version, OnSheet those of them
	// that are of the module on the sheet, and OpenProfiles how many profiles have
	// them. Those of an account being deleted are not among them.
	Open, OnSheet, OpenProfiles int
	// Closed is the closed attempts of the task at the versions asked for,
	// Evidence the pieces of evidence they gave, and ClosedProfiles how many
	// profiles have them.
	Closed, Evidence, ClosedProfiles int
}

// WorkOnTask counts what is open on the task of the module, by its local ID,
// and what is done on it at versions.
func WorkOnTask(ctx context.Context, db Querier, module, task string, versions []string) (TaskWork, error) {
	var w TaskWork
	if err := db.QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE t.sheet_module IS NOT NULL), count(DISTINCT t.profile_id)
		FROM attempts t JOIN profiles p ON p.id = t.profile_id JOIN accounts a ON a.id = p.account_id
		WHERE t.closed_at IS NULL AND a.deleting_at IS NULL
			AND coalesce(t.module_id, t.sheet_module) = $1 AND coalesce(t.task_id, t.sheet_task) = $2`,
		module, task).Scan(&w.Open, &w.OnSheet, &w.OpenProfiles); err != nil {
		return TaskWork{}, fmt.Errorf("store: count the open attempts of the task: %w", err)
	}
	if err := db.QueryRow(ctx, `SELECT count(*), count(e.attempt_id), count(DISTINCT t.profile_id)
		FROM attempts t LEFT JOIN evidence e ON e.attempt_id = t.id
		WHERE t.closed_at IS NOT NULL AND t.module_id = $1 AND t.task_id = $2 AND t.module_version = ANY($3)`,
		module, task, versions).Scan(&w.Closed, &w.Evidence, &w.ClosedProfiles); err != nil {
		return TaskWork{}, fmt.Errorf("store: count the closed attempts of the task: %w", err)
	}
	return w, nil
}

// CountOpenRuns is how many lesson runs of the lesson are open on the packages
// of digests, but for those of an account being deleted.
func CountOpenRuns(ctx context.Context, db Querier, lessonID string, digests []string) (int, error) {
	var n int
	if err := db.QueryRow(ctx, `SELECT count(*) FROM lesson_runs r
		JOIN profiles p ON p.id = r.profile_id JOIN accounts a ON a.id = p.account_id
		WHERE r.ended_at IS NULL AND a.deleting_at IS NULL AND r.lesson_id = $1 AND r.package_digest = ANY($2)`,
		lessonID, digests).Scan(&n); err != nil {
		return 0, fmt.Errorf("store: count the open runs of the lesson: %w", err)
	}
	return n, nil
}
