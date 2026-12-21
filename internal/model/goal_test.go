package model_test

import (
	"bytes"
	"errors"
	"slices"
	"testing"
	"time"

	learnermodel "github.com/altnovatrail/learner-model"
	"github.com/jackc/pgx/v5"

	"github.com/altnovatrail/api/internal/model"
	"github.com/altnovatrail/api/internal/store"
	"github.com/altnovatrail/api/internal/store/storetest"
)

// goal settles the learner and appends a goal set of the items at at.
func (l learner) goal(t *testing.T, m *model.Model, items []learnermodel.GoalItem, at time.Time) model.Settled {
	t.Helper()
	var out model.Settled
	if err := pgx.BeginFunc(t.Context(), l.pool, func(tx pgx.Tx) error {
		s, err := m.Settle(t.Context(), tx, l.profile, at)
		if err != nil {
			return err
		}
		out, err = m.SetGoal(t.Context(), tx, l.profile, s, items, at)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

// read is what a learner's journal gives: the state of the cache, appended and
// recomputed, the traps that repeat and the levels.
type read struct {
	appended, recomputed []byte
	traps                []model.Trap
	levels               []model.Level
}

// readOf is what the journal of the learner gives on m.
func (l learner) readOf(t *testing.T, m *model.Model) read {
	t.Helper()
	l.settle(t, m)
	r := read{appended: l.cache(t).State}
	if _, err := l.pool.Exec(t.Context(), `UPDATE skill_states SET learner_model_version = 'v0.1.3' WHERE profile_id = $1`, l.profile); err != nil {
		t.Fatal(err)
	}
	l.settle(t, m)
	r.recomputed = l.cache(t).State
	journal, err := store.Journal(t.Context(), l.pool, l.profile, 0)
	if err != nil {
		t.Fatal(err)
	}
	if r.traps, err = m.RepeatingTraps(journal, ""); err != nil {
		t.Fatal(err)
	}
	r.levels = model.LevelsOf(journal)
	return r
}

// A goal set moves nothing: a journal with one at its start, in its middle or
// at its end gives the state, appended and recomputed, the traps that repeat
// and the levels that the journal without it gives. It goes to the journal and
// to the cache at once, under the next number, a goal removed too.
func TestAGoalSetMovesNothing(t *testing.T) {
	t.Parallel()

	m := base(t)
	pool := storetest.DB(t)
	at := time.Now().UTC().Truncate(time.Second).Add(-time.Hour)
	wrong := [][]byte{answer(1, []slot{{"not_yet", "", "five"}}), answer(1, []slot{{"correct", "", "three and four"}})}
	items := []learnermodel.GoalItem{{Skill: "example/choices/skill/adding"}, {Area: "numbers"}}
	const steps = 4
	journalOf := func(goalAt int) read {
		l := newLearner(t, pool, 1)
		for i := 0; i <= steps; i++ {
			when := at.Add(time.Duration(i) * time.Minute)
			if i == goalAt {
				if s := l.goal(t, m, items, when); s.LastSeq != int64(i+1) || l.cache(t).LastSeq != s.LastSeq {
					t.Errorf("the goal set at step %d took %d, the cache %d; want %d", i, s.LastSeq, l.cache(t).LastSeq, i+1)
				}
			}
			switch i {
			case 0, 1:
				l.attempt(t, closed{pkg: current, task: "pick", reason: "correct", wrong: 1, at: when, answers: wrong})
				l.settle(t, m)
			case 2:
				l.correct(t, m, current, when)
			case 3:
				l.attempt(t, closed{pkg: current, task: "pairs", reason: "correct", at: when, answers: right("pairs")})
				l.settle(t, m)
			}
		}
		return l.readOf(t, m)
	}
	without := journalOf(-1)
	if len(without.traps) != 1 || len(without.levels) != 1 || !bytes.Equal(without.appended, without.recomputed) {
		t.Fatalf("the journal without a goal set = %+v", without)
	}
	for _, goalAt := range []int{0, 2, steps} {
		got := journalOf(goalAt)
		if !bytes.Equal(got.appended, without.appended) || !bytes.Equal(got.recomputed, without.recomputed) {
			t.Errorf("a goal set at step %d changed the state", goalAt)
		}
		if !slices.Equal(got.traps, without.traps) || !slices.Equal(got.levels, without.levels) {
			t.Errorf("a goal set at step %d: the traps %+v and the levels %+v, want %+v and %+v",
				goalAt, got.traps, got.levels, without.traps, without.levels)
		}
	}

	removed := newLearner(t, pool, nil)
	removed.goal(t, m, items, at)
	if s := removed.goal(t, m, nil, at.Add(time.Minute)); s.LastSeq != 2 || len(s.State.Modules) != 0 {
		t.Errorf("the goal removed = %+v, want the second row and no state", s)
	}
	journal, err := store.Journal(t.Context(), pool, removed.profile, 0)
	if err != nil || len(journal) != 2 || !journal[0].GoalSet || !journal[1].GoalSet {
		t.Fatalf("the journal of two goal sets = %+v, %v", journal, err)
	}
	var log []learnermodel.Evidence
	for _, e := range journal {
		decoded, err := learnermodel.DecodeEvidence(e.Evidence)
		if err != nil {
			t.Fatal(err)
		}
		log = append(log, decoded)
	}
	if goal := learnermodel.GoalBefore(log[:1], learnermodel.NoBound); len(goal) != 2 || goal[0].Item != items[0] ||
		goal[1].Item != items[1] || goal[0].SetAt != at.Unix() {
		t.Errorf("the goal of the first goal set = %+v, want %+v at %d", goal, items, at.Unix())
	}
	if goal := learnermodel.GoalBefore(log, learnermodel.NoBound); len(goal) != 0 {
		t.Errorf("the goal after it was removed = %+v, want none", goal)
	}
}

// A goal set learner-model refuses writes nothing, and a statement that fails
// is its failure.
func TestAGoalSetThatCannotBeWrittenIsAFailure(t *testing.T) {
	t.Parallel()

	m := base(t)
	pool := storetest.DB(t)
	l := newLearner(t, pool, nil)
	at := time.Now().UTC()
	for _, items := range [][]learnermodel.GoalItem{
		{{Area: "numbers"}, {Area: "space"}, {Area: "logic"}, {Area: "strategy"}},
		{{Area: "numbers"}, {Area: "numbers"}},
		{{Skill: "adding"}},
		{{}},
	} {
		err := pgx.BeginFunc(t.Context(), pool, func(tx pgx.Tx) error {
			s, err := m.Settle(t.Context(), tx, l.profile, at)
			if err != nil {
				return err
			}
			_, err = m.SetGoal(t.Context(), tx, l.profile, s, items, at)
			return err
		})
		if err == nil {
			t.Errorf("the goal %+v was written", items)
		}
	}
	if journal, err := store.Journal(t.Context(), pool, l.profile, 0); err != nil || len(journal) != 0 {
		t.Errorf("the journal after the goals refused = %+v, %v; want none", journal, err)
	}

	for _, failOn := range []string{"goal_set_id", "UPDATE skill_states"} {
		tx, err := pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		s, err := m.Settle(t.Context(), tx, l.profile, at)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := m.SetGoal(t.Context(), failingTx{Tx: tx, failOn: failOn}, l.profile, s, nil, at); !errors.Is(err, errDown) {
			t.Errorf("on %q: %v, want the failure", failOn, err)
		}
		_ = tx.Rollback(t.Context())
	}
}
