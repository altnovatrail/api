package store_test

import (
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/altnovatrail/api/internal/store"
)

// The cache of the history is written in place of the one before, read as it
// is and held with its mark, goes into no export — the export reads nothing of
// it, and gives what it gave without it — and goes with its profile, whose
// rows a profile gone cannot hold; a row of no week is refused.
func TestTheCacheOfTheHistoryIsWrittenAndGoesWithTheProfile(t *testing.T) {
	t.Parallel()

	r := newRich(t)
	ctx := t.Context()
	if none, err := store.MapHistoryOf(ctx, r.pool, r.profile); err != nil || none.Ends != nil || none.Mark != (store.Mark{}) {
		t.Errorf("the cache of a profile with none = %+v, %v", none, err)
	}
	export := func(db pgx.Tx) store.ExportedProfile {
		t.Helper()
		out, err := store.ExportProfile(ctx, db, r.account, r.profile)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	var before store.ExportedProfile
	if err := pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error { before = export(tx); return nil }); err != nil {
		t.Fatal(err)
	}
	end := time.Date(2026, 11, 30, 0, 0, 0, 0, time.FixedZone("", 3600))
	write := func(h store.MapHistory) error {
		return pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error { return store.WriteMapHistory(ctx, tx, r.profile, h) })
	}
	first := store.MapHistory{Mark: store.Mark{LearnerModel: "v0.1.23", Release: "v0.2.23", Window: "0.6"}, LastSeq: 1,
		Ends: []time.Time{end.AddDate(0, 0, -7), end}, States: [][]byte{{1}, {2}}}
	second := first
	second.LastSeq, second.Ends, second.States = 2, []time.Time{end}, [][]byte{{3}}
	for _, h := range []store.MapHistory{first, second} {
		if err := write(h); err != nil {
			t.Fatal(err)
		}
	}
	err := pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
		held, err := store.HoldMapHistory(ctx, tx, r.profile)
		if err != nil || held != second.Mark {
			t.Errorf("the mark held = %+v, %v; want the row's", held, err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := store.MapHistoryOf(ctx, r.pool, r.profile)
	if err != nil || got.Mark != second.Mark || got.LastSeq != 2 || !slices.EqualFunc(got.Ends, second.Ends, time.Time.Equal) ||
		!reflect.DeepEqual(got.States, second.States) {
		t.Errorf("the cache = %+v, %v; want the second written", got, err)
	}
	if err := write(store.MapHistory{Mark: first.Mark}); err == nil {
		t.Error("a cache of no week was written")
	}

	err = pgx.BeginFunc(ctx, &flaky{Pool: r.pool, failOn: "map_history"}, func(tx pgx.Tx) error {
		if after := export(tx); !reflect.DeepEqual(after, before) {
			t.Errorf("the export with the cache = %+v, want it as without it %+v", after, before)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	if _, err := r.pool.Exec(ctx, `DELETE FROM profiles WHERE id = $1`, r.profile); err != nil {
		t.Fatal(err)
	}
	if n := count(t, r.pool, "map_history"); n != 0 {
		t.Errorf("the cache of a profile deleted = %d rows, want none", n)
	}
	err = pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
		_, err := store.HoldMapHistory(ctx, tx, r.profile)
		return err
	})
	if !errors.Is(err, store.ErrNoProfile) {
		t.Errorf("the rows of a profile gone held = %v, want no profile", err)
	}
}

// Each statement of the cache of the history and of the goal sets that fails is
// the store's failure.
func TestAFailedStatementOfTheHistoryIsAFailure(t *testing.T) {
	t.Parallel()

	r := newRich(t)
	ctx := t.Context()
	for failOn, call := range map[string]func(tx pgx.Tx) error{
		"FROM map_history": func(tx pgx.Tx) error {
			_, err := store.MapHistoryOf(ctx, tx, r.profile)
			return err
		},
		"FOR KEY SHARE": func(tx pgx.Tx) error {
			_, err := store.HoldMapHistory(ctx, tx, r.profile)
			return err
		},
		"FOR UPDATE": func(tx pgx.Tx) error {
			_, err := store.HoldMapHistory(ctx, tx, r.profile)
			return err
		},
		"INSERT INTO map_history": func(tx pgx.Tx) error {
			return store.WriteMapHistory(ctx, tx, r.profile, store.MapHistory{})
		},
		"goal_set_id IS NOT NULL": func(tx pgx.Tx) error {
			_, err := store.GoalSets(ctx, tx, r.profile)
			return err
		},
	} {
		err := pgx.BeginFunc(ctx, &flaky{Pool: r.pool, failOn: failOn}, call)
		if !errors.Is(err, errDown) {
			t.Errorf("failing on %q = %v, want the failure", failOn, err)
		}
	}
}
