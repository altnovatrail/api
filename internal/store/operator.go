package store

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// ReportToReview is a problem report the operator reads, with the day it is to
// be reviewed by.
type ReportToReview struct {
	Report
	ReviewBy time.Time
}

// ReportsToReview is every report not reviewed yet, by when it came.
func ReportsToReview(ctx context.Context, db Lister, within time.Duration) ([]ReportToReview, error) {
	rows, err := db.Query(ctx, `SELECT id, reply, rung, coalesce(module_id, ''), coalesce(module_version, ''),
			coalesce(task_id, ''), words, kind, text, created_at FROM problem_reports
		WHERE reviewed_at IS NULL ORDER BY created_at, id`)
	if err != nil {
		return nil, fmt.Errorf("store: read the reports: %w", err)
	}
	list, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (ReportToReview, error) {
		var r ReportToReview
		err := row.Scan(&r.ID, &r.Reply, &r.Rung, &r.Task.ModuleID, &r.Task.ModuleVersion, &r.Task.TaskID, &r.Words, &r.Kind,
			&r.Text, &r.CreatedAt)
		r.ReviewBy = r.CreatedAt.Add(within)
		return r, err
	})
	if err != nil {
		return nil, fmt.Errorf("store: read the reports: %w", err)
	}
	return list, nil
}

// TaskReports is how many reports of one kind a task of a module has at a
// version: those kept, reviewed or not, and those of them not reviewed yet; when
// the first and the last of them came; and the day the earliest not reviewed is
// to be reviewed by, zero when every one is. It holds neither what a person
// wrote nor an ID.
type TaskReports struct {
	TaskRef
	Kind     string
	Count    int
	Waiting  int
	First    time.Time
	Last     time.Time
	ReviewBy time.Time
}

// ReportsOfTasks is every report kept of a task itself, counted by the task and
// the kind, by the task's module, its ID, its version and the kind.
func ReportsOfTasks(ctx context.Context, db Lister, within time.Duration) ([]TaskReports, error) {
	rows, err := db.Query(ctx, `SELECT module_id, module_version, task_id, kind, count(*),
			count(*) FILTER (WHERE reviewed_at IS NULL), min(created_at), max(created_at),
			min(created_at) FILTER (WHERE reviewed_at IS NULL)
		FROM problem_reports WHERE reply = 'task' GROUP BY module_id, module_version, task_id, kind
		ORDER BY module_id, task_id, module_version, kind`)
	if err != nil {
		return nil, fmt.Errorf("store: count the reports of the tasks: %w", err)
	}
	list, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (TaskReports, error) {
		var r TaskReports
		var waits *time.Time
		err := row.Scan(&r.ModuleID, &r.ModuleVersion, &r.TaskID, &r.Kind, &r.Count, &r.Waiting, &r.First, &r.Last, &waits)
		if waits != nil {
			r.ReviewBy = waits.Add(within)
		}
		return r, err
	})
	if err != nil {
		return nil, fmt.Errorf("store: count the reports of the tasks: %w", err)
	}
	return list, nil
}

// ReviewReport marks the report reviewed now, which starts its year; a report
// not there, or reviewed already, is ErrNotFound.
func ReviewReport(ctx context.Context, db Querier, reportID string) error {
	tag, err := db.Exec(ctx, `UPDATE problem_reports SET reviewed_at = now() WHERE id = $1 AND reviewed_at IS NULL`, reportID)
	switch {
	case err != nil:
		return fmt.Errorf("store: review the report: %w", err)
	case tag.RowsAffected() == 0:
		return ErrNotFound
	}
	return nil
}

// DropReports deletes the reports reviewed before before, a batch at a time.
func DropReports(ctx context.Context, db Querier, before time.Time) (int64, error) {
	return inBatches(ctx, db, `DELETE FROM problem_reports WHERE id IN (
		SELECT id FROM problem_reports WHERE reviewed_at < $1 LIMIT $2)`, before, "drop the reports reviewed")
}
