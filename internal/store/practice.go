package store

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// Practice is an attempt of a task of a module as the indicators of the
// portrait count it: when it began and when its last action was, its package,
// whether it gives evidence and is no attempt closed "unchecked" — an answer
// of the learner's to count —, whether the journal holds its evidence, whether
// it was closed correct with no wrong
// answer, and whether it had help: a wrong answer, by which the program gave a
// rung of the hint ladder, or a technique or the leading question on request.
type Practice struct {
	StartedAt     time.Time
	LastActionAt  time.Time
	PackageDigest string
	Answered      bool
	Journaled     bool
	FirstTry      bool
	Hinted        bool
}

// PracticeOf is the profile's attempts of tasks of modules begun from from to
// before to, open or closed, of any module, connected or not since, in the
// order they began. An attempt of a task from paper, of a module on the sheet
// too, is none of them.
func PracticeOf(ctx context.Context, db Lister, profileID string, from, to time.Time) ([]Practice, error) {
	rows, err := db.Query(ctx, `SELECT a.started_at, a.last_action_at, a.package_digest,
			coalesce(`+givesEvidence+` AND a.close_reason <> 'unchecked', false),
			EXISTS (SELECT 1 FROM evidence e WHERE e.profile_id = a.profile_id AND e.attempt_id = a.id),
			coalesce(a.close_reason = 'correct', false) AND a.wrong_answers = 0,
			a.wrong_answers > 0 OR a.requested_techniques_at IS NOT NULL OR a.leading_question_at IS NOT NULL
		FROM attempts a
		WHERE a.profile_id = $1 AND a.kind = 'module' AND a.started_at >= $2 AND a.started_at < $3
		ORDER BY a.started_at, a.id`, profileID, from, to)
	if err != nil {
		return nil, fmt.Errorf("store: read the attempts of the practice: %w", err)
	}
	out, err := pgx.CollectRows(rows, pgx.RowToStructByPos[Practice])
	if err != nil {
		return nil, fmt.Errorf("store: read the attempts of the practice: %w", err)
	}
	return out, nil
}
