package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// MapHistory is a profile's row of the cache of the history of the cognitive
// map: the learner model's state at the end of each past week, as
// learner-model's codec gives it, by the moments the weeks end at, in order,
// under the mark it was computed on and the number of the last evidence of the
// journal it holds. A profile with none has no moments.
type MapHistory struct {
	Mark    Mark
	LastSeq int64
	Ends    []time.Time
	States  [][]byte
}

// MapHistoryOf reads the profile's row of the cache of the history as it is,
// with no lock.
func MapHistoryOf(ctx context.Context, db Querier, profileID string) (MapHistory, error) {
	var h MapHistory
	err := db.QueryRow(ctx, `SELECT learner_model_version, modules_release, format_window, stops, last_seq, week_ends, states
		FROM map_history WHERE profile_id = $1`, profileID).
		Scan(&h.Mark.LearnerModel, &h.Mark.Release, &h.Mark.Window, &h.Mark.Stops, &h.LastSeq, &h.Ends, &h.States)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return MapHistory{}, nil
	case err != nil:
		return MapHistory{}, fmt.Errorf("store: read the cache of the history: %w", err)
	}
	return h, nil
}

// HoldMapHistory holds, in tx, the profile's row FOR KEY SHARE, as the
// settling holds it — a deletion of the profile waits, and a profile gone is
// ErrNoProfile —, then its row of the cache of the history FOR UPDATE, when it
// has one, and gives the row's mark: none while it has no row. Two requests
// that write the cache so write one after the other.
func HoldMapHistory(ctx context.Context, tx pgx.Tx, profileID string) (Mark, error) {
	var id string
	err := tx.QueryRow(ctx, `SELECT id FROM profiles WHERE id = $1 FOR KEY SHARE`, profileID).Scan(&id)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return Mark{}, ErrNoProfile
	case err != nil:
		return Mark{}, fmt.Errorf("store: hold the profile: %w", err)
	}
	var m Mark
	err = tx.QueryRow(ctx, `SELECT learner_model_version, modules_release, format_window, stops FROM map_history
		WHERE profile_id = $1 FOR UPDATE`, profileID).Scan(&m.LearnerModel, &m.Release, &m.Window, &m.Stops)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return Mark{}, nil
	case err != nil:
		return Mark{}, fmt.Errorf("store: hold the cache of the history: %w", err)
	}
	return m, nil
}

// WriteMapHistory writes the profile's cache of the history in tx, in place of
// the one it had, once HoldMapHistory held its rows: the last request's stays,
// each written under its own mark.
func WriteMapHistory(ctx context.Context, tx pgx.Tx, profileID string, h MapHistory) error {
	if _, err := tx.Exec(ctx, `INSERT INTO map_history (profile_id, learner_model_version, modules_release, format_window,
			stops, last_seq, week_ends, states)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
		ON CONFLICT (profile_id) DO UPDATE SET learner_model_version = EXCLUDED.learner_model_version,
			modules_release = EXCLUDED.modules_release, format_window = EXCLUDED.format_window,
			stops = EXCLUDED.stops, last_seq = EXCLUDED.last_seq, week_ends = EXCLUDED.week_ends, states = EXCLUDED.states`,
		profileID, h.Mark.LearnerModel, h.Mark.Release, h.Mark.Window, h.Mark.Stops, h.LastSeq, h.Ends, h.States); err != nil {
		return fmt.Errorf("store: write the cache of the history: %w", err)
	}
	return nil
}

// GoalSets is the evidence of the goal sets of the profile's journal, in its
// order.
func GoalSets(ctx context.Context, db Lister, profileID string) ([][]byte, error) {
	rows, err := db.Query(ctx, `SELECT evidence FROM evidence WHERE profile_id = $1 AND goal_set_id IS NOT NULL
		ORDER BY seq`, profileID)
	if err != nil {
		return nil, fmt.Errorf("store: read the goal sets: %w", err)
	}
	sets, err := pgx.CollectRows(rows, pgx.RowTo[[]byte])
	if err != nil {
		return nil, fmt.Errorf("store: read the goal sets: %w", err)
	}
	return sets, nil
}
