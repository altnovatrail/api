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
// Its ID, by which the portrait's letter finds its evidence, and whether it is
// an essay with feedback: a submission of it ended with a feedback.
type Practice struct {
	StartedAt     time.Time
	LastActionAt  time.Time
	PackageDigest string
	Answered      bool
	Journaled     bool
	FirstTry      bool
	Hinted        bool
	ID            string
	Essay         bool
}

// practiceColumns are the columns of a Practice of the attempts a.
const practiceColumns = `a.started_at, a.last_action_at, a.package_digest,
			coalesce(` + givesEvidence + ` AND a.close_reason <> 'unchecked', false),
			EXISTS (SELECT 1 FROM evidence e WHERE e.profile_id = a.profile_id AND e.attempt_id = a.id),
			coalesce(a.close_reason = 'correct', false) AND a.wrong_answers = 0,
			a.wrong_answers > 0 OR a.requested_techniques_at IS NOT NULL OR a.leading_question_at IS NOT NULL,
			a.id::text,
			EXISTS (SELECT 1 FROM submissions s WHERE s.profile_id = a.profile_id AND s.attempt_id = a.id AND s.essay_end = 'feedback')`

// PracticeOf is the profile's attempts of tasks of modules begun from from to
// before to, open or closed, of any module, connected or not since, in the
// order they began. An attempt of a task from paper, of a module on the sheet
// too, is none of them.
func PracticeOf(ctx context.Context, db Lister, profileID string, from, to time.Time) ([]Practice, error) {
	return practice(ctx, db, `SELECT `+practiceColumns+`
		FROM attempts a
		WHERE a.profile_id = $1 AND a.kind = 'module' AND a.started_at >= $2 AND a.started_at < $3
		ORDER BY a.started_at, a.id`, profileID, from, to)
}

// AnsweredAfter is the profile's attempts of tasks of modules closed after the
// moment that give evidence and are no attempt closed "unchecked", of any
// module, in the order they began: the tasks a portrait's letter written at
// that moment does not rest on.
func AnsweredAfter(ctx context.Context, db Lister, profileID string, moment time.Time) ([]Practice, error) {
	return practice(ctx, db, `SELECT `+practiceColumns+`
		FROM attempts a
		WHERE a.profile_id = $1 AND a.kind = 'module' AND a.closed_at > $2 AND `+givesEvidence+`
			AND a.close_reason <> 'unchecked'
		ORDER BY a.started_at, a.id`, profileID, moment)
}

func practice(ctx context.Context, db Lister, sql string, args ...any) ([]Practice, error) {
	rows, err := db.Query(ctx, sql, args...)
	if err != nil {
		return nil, fmt.Errorf("store: read the attempts of the practice: %w", err)
	}
	out, err := pgx.CollectRows(rows, pgx.RowToStructByPos[Practice])
	if err != nil {
		return nil, fmt.Errorf("store: read the attempts of the practice: %w", err)
	}
	return out, nil
}
