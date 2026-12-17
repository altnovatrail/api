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
	rows, err := db.Query(ctx, `SELECT id, reply, rung, words, kind, text, created_at FROM problem_reports
		WHERE reviewed_at IS NULL ORDER BY created_at, id`)
	if err != nil {
		return nil, fmt.Errorf("store: read the reports: %w", err)
	}
	list, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (ReportToReview, error) {
		var r ReportToReview
		err := row.Scan(&r.ID, &r.Reply, &r.Rung, &r.Words, &r.Kind, &r.Text, &r.CreatedAt)
		r.ReviewBy = r.CreatedAt.Add(within)
		return r, err
	})
	if err != nil {
		return nil, fmt.Errorf("store: read the reports: %w", err)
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
