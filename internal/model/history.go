package model

import (
	"context"
	"errors"
	"slices"
	"time"

	learnermodel "github.com/altnovatrail/learner-model"
	"github.com/jackc/pgx/v5"

	"github.com/altnovatrail/api/internal/store"
)

// History is a profile's learner model for the history of the cognitive map:
// the state now, as Look gives it, and the state at the end of each past week,
// by the moments the weeks end at, in their order, each read by the graphs and
// the grade of the state now.
type History struct {
	Now   Settled
	Weeks []Settled
	// keep is the cache to write, when the states were replayed and may be.
	keep *store.MapHistory
}

// History reads, in tx, the profile's state now and its state at each of ends,
// and writes nothing. A past week's state is learner-model's ReplayBefore of
// the log up to its end, each week replayed anew from the log, never folded on
// from another; the replays are kept in a cache under a mark — the version of
// learner-model, the release of modules and the window of the format's
// versions, which give the current versions the log is read by —, the last
// evidence of the journal and the ends, and come from it while the four are
// the request's. Otherwise every week is replayed, and KeepHistory writes them.
//
// The journal is read whole at most once: a cache of another mark or other
// ends tells the miss before it, and the log is read with the look; a cache of
// the request's mark and ends needs the look alone, which reads only the tail
// the cache of the state has not taken, unless the journal has gone on since,
// or the profile owes evidence, when the log is read after it. A log with
// evidence owed is replayed and not kept: that evidence has no number in the
// journal yet, by which the mark would know it. Nor is a cache of a later mark
// overwritten, which the image after this one wrote during a deployment.
func (m *Model) History(ctx context.Context, tx pgx.Tx, profileID string, ends []time.Time) (History, error) {
	if len(ends) == 0 {
		looked, err := m.Look(ctx, tx, profileID)
		return History{Now: looked}, err
	}
	cached, err := store.MapHistoryOf(ctx, tx, profileID)
	if err != nil {
		return History{}, err
	}
	var looked Settled
	var log Log
	if cached.Mark == m.mark && slices.EqualFunc(cached.Ends, ends, time.Time.Equal) {
		if looked, err = m.Look(ctx, tx, profileID); err != nil {
			return History{}, err
		}
		if cached.LastSeq == looked.LastSeq && len(looked.owed) == 0 {
			if weeks, ok := statesOf(cached.States, looked); ok {
				return History{Now: looked, Weeks: weeks}, nil
			}
		}
		if log, err = m.Log(ctx, tx, profileID); err != nil {
			return History{}, err
		}
	} else if looked, log, err = m.LookAndLog(ctx, tx, profileID); err != nil {
		return History{}, err
	}
	out := History{Now: looked}
	keep := &store.MapHistory{Mark: m.mark, LastSeq: looked.LastSeq, Ends: ends}
	for _, end := range ends {
		week := replay(log, end)
		out.Weeks = append(out.Weeks, week)
		// A state the replay gave always encodes.
		data, _ := learnermodel.EncodeState(week.State)
		keep.States = append(keep.States, data)
	}
	if len(looked.owed) == 0 && !newer(cached.Mark, m.mark) {
		out.keep = keep
	}
	return out, nil
}

// statesOf is the states of the cache, each read by the graphs and the grade
// of now, and whether every one decodes.
func statesOf(states [][]byte, now Settled) ([]Settled, bool) {
	var out []Settled
	for _, data := range states {
		state, err := learnermodel.DecodeState(data)
		if err != nil {
			return nil, false
		}
		out = append(out, Settled{State: state, Graphs: now.Graphs, Grade: now.Grade})
	}
	return out, true
}

// KeepHistory writes, in tx, the cache of the history h replayed, when it has
// one to write, under the rows HoldMapHistory holds: a profile deleted since
// writes none, and a cache of a later mark, which the image after this one
// wrote since, stays.
func (m *Model) KeepHistory(ctx context.Context, tx pgx.Tx, profileID string, h History) error {
	if h.keep == nil {
		return nil
	}
	held, err := store.HoldMapHistory(ctx, tx, profileID)
	switch {
	case errors.Is(err, store.ErrNoProfile):
		return nil
	case err != nil:
		return err
	case newer(held, m.mark):
		return nil
	}
	return store.WriteMapHistory(ctx, tx, profileID, *h.keep)
}

// Keeps says whether h has a cache to write.
func (h History) Keeps() bool { return h.keep != nil }

// Goal is the goal for the tutor of the profile's journal, read in tx: each
// item of its last goal set with the moment from which it has stood in the
// goal, learner-model's GoalBefore with no bound. A goal set that does not
// decode is left out, as the fold leaves it out.
func (m *Model) Goal(ctx context.Context, tx pgx.Tx, profileID string) ([]learnermodel.GoalItemSince, error) {
	sets, err := store.GoalSets(ctx, tx, profileID)
	if err != nil {
		return nil, err
	}
	var log []learnermodel.Evidence
	for _, data := range sets {
		if e, err := learnermodel.DecodeEvidence(data); err == nil {
			log = append(log, e)
		}
	}
	return learnermodel.GoalBefore(log, learnermodel.NoBound), nil
}
