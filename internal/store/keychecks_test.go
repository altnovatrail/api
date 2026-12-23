package store_test

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/altnovatrail/api/internal/store"
	"github.com/altnovatrail/api/internal/store/storetest"
)

// The checks of a key are none on a new account, and are read as written, in
// their order.
func TestTheChecksOfAKeyAreWrittenAndReadAsTheyAre(t *testing.T) {
	t.Parallel()

	pool := storetest.DB(t)
	id := account(t, pool)
	ctx := t.Context()
	at := time.Date(2026, 11, 15, 12, 0, 0, 0, time.UTC)
	written := []time.Time{at, at.Add(time.Minute), at.Add(time.Hour)}
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		read, err := store.HoldKeyChecks(ctx, tx, id)
		if err != nil {
			return err
		}
		if len(read) != 0 {
			t.Errorf("HoldKeyChecks of a new account = %v, want none", read)
		}
		return store.WriteKeyChecks(ctx, tx, id, written)
	})
	if err != nil {
		t.Fatal(err)
	}
	err = pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		read, err := store.HoldKeyChecks(ctx, tx, id)
		if err != nil {
			return err
		}
		if !slices.EqualFunc(read, written, time.Time.Equal) {
			t.Errorf("HoldKeyChecks = %v, want %v", read, written)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// A statement of the checks of a key that fails is the store's failure, and an
// account that is not there is ErrNoAccount.
func TestAFailedStatementOfTheChecksOfAKeyIsAFailure(t *testing.T) {
	t.Parallel()

	pool := storetest.DB(t)
	id := account(t, pool)
	for _, tc := range []struct {
		failOn string
		run    func(tx pgx.Tx) error
	}{
		{"SELECT key_checked_at", func(tx pgx.Tx) error {
			_, err := store.HoldKeyChecks(t.Context(), tx, id)
			return err
		}},
		{"SET key_checked_at", func(tx pgx.Tx) error {
			return store.WriteKeyChecks(t.Context(), tx, id, []time.Time{time.Now()})
		}},
	} {
		err := pgx.BeginFunc(t.Context(), &flaky{Pool: pool, failOn: tc.failOn}, tc.run)
		if !errors.Is(err, errDown) {
			t.Errorf("failing on %q = %v, want the failure", tc.failOn, err)
		}
	}
	err := pgx.BeginFunc(t.Context(), pool, func(tx pgx.Tx) error {
		_, err := store.HoldKeyChecks(t.Context(), tx, "00000000-0000-0000-0000-000000000000")
		return err
	})
	if !errors.Is(err, store.ErrNoAccount) {
		t.Errorf("HoldKeyChecks of no account = %v, want ErrNoAccount", err)
	}
}

// TakeKeyCheck keeps a check by the clock's time, two at once by one, until MaxKeyChecks of the window leave no room, with when the
// next fits; DropKeyCheck makes room by one check of the time it names.
func TestACheckOfAKeyIsTakenAndDropped(t *testing.T) {
	t.Parallel()

	pool := storetest.DB(t)
	id := account(t, pool)
	at := time.Date(2026, 11, 15, 12, 0, 0, 0, time.UTC)
	take := func(now time.Time) (kept time.Time, err error) {
		err = pgx.BeginFunc(t.Context(), pool, func(tx pgx.Tx) error {
			kept, err = store.TakeKeyCheck(t.Context(), tx, id, func() time.Time { return now })
			return err
		})
		return kept, err
	}
	for i := range store.MaxKeyChecks {
		one, err := take(at)
		if err != nil || !one.Equal(at) {
			t.Fatalf("check %d = %v (%v), want the clock's time", i+1, one, err)
		}
	}
	var full *store.KeyChecksError
	if _, err := take(at.Add(time.Minute)); !errors.As(err, &full) || !full.Next.Equal(at.Add(store.KeyCheckWindow)) || full.Error() == "" {
		t.Fatalf("the check past the limit = %v, want when the first leaves the window", err)
	}
	if err := store.DropKeyCheck(t.Context(), pool, id, at); err != nil {
		t.Fatal(err)
	}
	if err := store.DropKeyCheck(t.Context(), pool, id, at.Add(-time.Minute)); err != nil {
		t.Errorf("a drop of a check not kept = %v", err)
	}
	if _, err := take(at.Add(time.Minute)); err != nil {
		t.Errorf("a check after one was dropped = %v", err)
	}
	if _, err := take(at.Add(time.Minute)); !errors.As(err, &full) {
		t.Errorf("one more = %v, want no room: one check alone was dropped", err)
	}
	if _, err := take(at.Add(store.KeyCheckWindow)); err != nil {
		t.Errorf("a check once the first left the window = %v", err)
	}
	if err := pgx.BeginFunc(t.Context(), &flaky{Pool: pool, failOn: "array_position"}, func(tx pgx.Tx) error {
		return store.DropKeyCheck(t.Context(), tx, id, at)
	}); !errors.Is(err, errDown) {
		t.Errorf("a drop that fails = %v, want the failure", err)
	}
}
