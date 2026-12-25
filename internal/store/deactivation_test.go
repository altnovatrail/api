package store_test

import (
	"errors"
	"testing"
	"time"

	"github.com/altnovatrail/spec/types/exportv15"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/altnovatrail/api/internal/store"
	"github.com/altnovatrail/api/internal/store/storetest"
)

// family is an account with its owner's profile and a child's, each active last
// a long time ago.
func family(t *testing.T, pool *pgxpool.Pool) (accountID, ownerID, childID string) {
	t.Helper()
	if err := pool.QueryRow(t.Context(), `INSERT INTO accounts (auth_uid) VALUES ('uid-family') RETURNING id`).Scan(&accountID); err != nil {
		t.Fatal(err)
	}
	for owner, id := range map[bool]*string{true: &ownerID, false: &childID} {
		category := map[bool]string{true: "adult", false: "under_13"}[owner]
		if err := pool.QueryRow(t.Context(), `INSERT INTO profiles (account_id, owner, pseudonym, age_category, country,
			voicing_enabled, active_on)
			VALUES ($1, $2, 'Owl', $3, 'US', false, DATE '2025-01-01') RETURNING id`, accountID, owner, category).Scan(id); err != nil {
			t.Fatal(err)
		}
	}
	return accountID, ownerID, childID
}

func inTx(t *testing.T, pool *pgxpool.Pool, fn func(pgx.Tx) error) error {
	t.Helper()
	return pgx.BeginFunc(t.Context(), pool, fn)
}

// The export says when a child's profile and the account were deactivated, and
// when the job deletes them, 12 months later; the owner's profile, deactivated
// with its account alone, says nothing of its own, and a return leaves nothing.
func TestTheExportSaysADeactivationAndWhenItDeletes(t *testing.T) {
	t.Parallel()

	pool := storetest.DB(t)
	accountID, ownerID, childID := family(t, pool)
	if _, err := pool.Exec(t.Context(), `UPDATE accounts SET adult_stated_at = now(), tariff = 'closed_slice', last_request_on = now() WHERE id = $1`,
		accountID); err != nil {
		t.Fatal(err)
	}
	exported := func() (account, owner, child *exportv15.Deactivation) {
		t.Helper()
		if err := inTx(t, pool, func(tx pgx.Tx) error {
			a, err := store.ExportAccount(t.Context(), tx, accountID)
			if err != nil {
				return err
			}
			o, err := store.ExportProfile(t.Context(), tx, accountID, ownerID)
			if err != nil {
				return err
			}
			c, err := store.ExportProfile(t.Context(), tx, accountID, childID)
			account, owner, child = a.Deactivation, o.Profile.Deactivation, c.Profile.Deactivation
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return account, owner, child
	}
	if a, o, c := exported(); a != nil || o != nil || c != nil {
		t.Errorf("the deactivations of a family with none = %v, %v, %v", a, o, c)
	}
	at := time.Date(2026, 3, 10, 9, 30, 0, 0, time.UTC)
	if err := inTx(t, pool, func(tx pgx.Tx) error {
		if err := store.DeactivateProfile(t.Context(), tx, accountID, childID, at); err != nil {
			return err
		}
		return store.DeactivateAccount(t.Context(), tx, accountID, at.AddDate(0, 0, 1))
	}); err != nil {
		t.Fatal(err)
	}
	account, owner, child := exported()
	if want := (exportv15.Deactivation{DeactivatedAt: "2026-03-11T09:30:00Z", DeletionDue: "2027-03-11T09:30:00Z"}); account == nil || *account != want {
		t.Errorf("the account's deactivation = %v, want %v", account, want)
	}
	if want := (exportv15.Deactivation{DeactivatedAt: "2026-03-10T09:30:00Z", DeletionDue: "2027-03-10T09:30:00Z"}); child == nil || *child != want {
		t.Errorf("the child's deactivation = %v, want %v", child, want)
	}
	if owner != nil {
		t.Errorf("the owner's deactivation = %v, want none of its own", owner)
	}
	if err := inTx(t, pool, func(tx pgx.Tx) error { return store.ReactivateAccount(t.Context(), tx, accountID, time.Now()) }); err != nil {
		t.Fatal(err)
	}
	if a, _, c := exported(); a != nil || c == nil {
		t.Errorf("after the account's return = %v, %v; want the child's alone", a, c)
	}
}

// The account's return counts as the activity of the profiles it returns, and
// not of a child's profile deactivated on its own; the owner's profile is never
// deactivated on its own, and a child's waits for its account's return.
func TestADeactivationKeepsItsRules(t *testing.T) {
	t.Parallel()

	pool := storetest.DB(t)
	accountID, ownerID, childID := family(t, pool)
	at := time.Date(2026, 3, 10, 9, 30, 0, 0, time.UTC)
	if _, err := pool.Exec(t.Context(), `UPDATE profiles SET deactivated_at = now() WHERE id = $1`, ownerID); err == nil {
		t.Error("the owner's profile was deactivated on its own")
	}
	err := inTx(t, pool, func(tx pgx.Tx) error { return store.DeactivateProfile(t.Context(), tx, accountID, ownerID, at) })
	if !errors.Is(err, store.ErrOwnersProfile) {
		t.Errorf("DeactivateProfile of the owner's = %v, want ErrOwnersProfile", err)
	}
	if err := inTx(t, pool, func(tx pgx.Tx) error { return store.DeactivateProfile(t.Context(), tx, accountID, childID, at) }); err != nil {
		t.Fatal(err)
	}
	if err := inTx(t, pool, func(tx pgx.Tx) error { return store.DeactivateAccount(t.Context(), tx, accountID, at) }); err != nil {
		t.Fatal(err)
	}
	err = inTx(t, pool, func(tx pgx.Tx) error { return store.ReactivateProfile(t.Context(), tx, accountID, childID) })
	if !errors.Is(err, store.ErrDeactivated) {
		t.Errorf("ReactivateProfile on a deactivated account = %v, want ErrDeactivated", err)
	}
	if off, err := store.Deactivated(t.Context(), pool, accountID, ownerID); err != nil || !off {
		t.Errorf("Deactivated of the owner's = %v, %v; want it, by its account", off, err)
	}
	if err := inTx(t, pool, func(tx pgx.Tx) error { return store.ReactivateAccount(t.Context(), tx, accountID, time.Now()) }); err != nil {
		t.Fatal(err)
	}
	var ownerToday, childToday bool
	if err := pool.QueryRow(t.Context(), `SELECT
		(SELECT active_on = (now() AT TIME ZONE 'UTC')::date FROM profiles WHERE id = $1),
		(SELECT active_on = (now() AT TIME ZONE 'UTC')::date FROM profiles WHERE id = $2)`, ownerID, childID).
		Scan(&ownerToday, &childToday); err != nil {
		t.Fatal(err)
	}
	if !ownerToday || childToday {
		t.Errorf("active today: the owner's %v, the child's %v; want the profile returned alone", ownerToday, childToday)
	}
	if _, err := store.Deactivated(t.Context(), pool, accountID, "00000000-0000-0000-0000-000000000000"); !errors.Is(err, store.ErrNoProfile) {
		t.Errorf("Deactivated of no profile = %v, want ErrNoProfile", err)
	}
	if _, err := pool.Exec(t.Context(), `UPDATE accounts SET deleting_at = now() WHERE id = $1`, accountID); err != nil {
		t.Fatal(err)
	}
	for name, write := range map[string]func(pgx.Tx) error{
		"DeactivateAccount": func(tx pgx.Tx) error { return store.DeactivateAccount(t.Context(), tx, accountID, at) },
		"ReactivateAccount": func(tx pgx.Tx) error { return store.ReactivateAccount(t.Context(), tx, accountID, time.Now()) },
	} {
		if err := inTx(t, pool, write); !errors.Is(err, store.ErrAccountDeleting) {
			t.Errorf("%s of a marked account = %v, want ErrAccountDeleting", name, err)
		}
	}
	err = inTx(t, pool, func(tx pgx.Tx) error {
		return store.DeactivateAccount(t.Context(), tx, "00000000-0000-0000-0000-000000000000", at)
	})
	if !errors.Is(err, store.ErrNoAccount) {
		t.Errorf("DeactivateAccount of none = %v, want ErrNoAccount", err)
	}
}

// The reads of the deactivations fail as failures, not as none.
func TestAReadOfADeactivationThatFailsIsAnError(t *testing.T) {
	t.Parallel()

	pool := storetest.DB(t)
	pool.Close()
	if _, err := store.Deactivated(t.Context(), pool, "a", "b"); err == nil || errors.Is(err, store.ErrNoProfile) {
		t.Errorf("Deactivated on a closed pool = %v, want a failure", err)
	}
	if _, err := store.DeactivatedAccountsDue(t.Context(), pool, time.Now(), "", 1); err == nil {
		t.Error("DeactivatedAccountsDue on a closed pool: error = nil")
	}
	if _, err := store.DeactivatedProfilesDue(t.Context(), pool, time.Now(), "", 1); err == nil {
		t.Error("DeactivatedProfilesDue on a closed pool: error = nil")
	}
}

// The job deletes a deactivation by its term, read again under the row's lock:
// one not due, or returned, is kept.
func TestTheJobHoldsADeactivationByItsTerm(t *testing.T) {
	t.Parallel()

	pool := storetest.DB(t)
	accountID, _, childID := family(t, pool)
	now := time.Now()
	for _, at := range []time.Time{now.AddDate(0, -11, 0), now.AddDate(-1, 0, -1)} {
		if _, err := pool.Exec(t.Context(), `UPDATE profiles SET deactivated_at = $2 WHERE id = $1`, childID, at); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(t.Context(), `UPDATE accounts SET deactivated_at = $2 WHERE id = $1`, accountID, at); err != nil {
			t.Fatal(err)
		}
		due := at.Before(now.AddDate(-1, 0, 0))
		var held, marked bool
		if err := inTx(t, pool, func(tx pgx.Tx) error {
			var err error
			if held, err = store.ProfileDeactivatedDue(t.Context(), tx, accountID, childID, now); err != nil {
				return err
			}
			marked, err = store.MarkDeactivatedDue(t.Context(), tx, accountID, now)
			return errors.Join(err, tx.Rollback(t.Context()))
		}); err != nil && !errors.Is(err, pgx.ErrTxClosed) {
			t.Fatal(err)
		}
		if held != due || marked != due {
			t.Errorf("deactivated at %v: profile held %v, account marked %v; want %v", at, held, marked, due)
		}
		profiles, err := store.DeactivatedProfilesDue(t.Context(), pool, now, "", 10)
		if err != nil {
			t.Fatal(err)
		}
		chosen := len(profiles) == 1 && profiles[0] == store.ProfileRef{AccountID: accountID, ID: childID}
		if chosen != due || (!due && len(profiles) != 0) {
			t.Errorf("deactivated at %v: the profiles due = %v; want the child's %v", at, profiles, due)
		}
	}
}

// A write in a transaction that has failed is a failure, never "none".
func TestADeactivationInAFailedTransactionIsAnError(t *testing.T) {
	t.Parallel()

	pool := storetest.DB(t)
	accountID, _, childID := family(t, pool)
	at := time.Now()
	for name, write := range map[string]func(pgx.Tx) error{
		"DeactivateAccount": func(tx pgx.Tx) error { return store.DeactivateAccount(t.Context(), tx, accountID, at) },
		"ReactivateAccount": func(tx pgx.Tx) error { return store.ReactivateAccount(t.Context(), tx, accountID, at) },
		"DeactivateProfile": func(tx pgx.Tx) error { return store.DeactivateProfile(t.Context(), tx, accountID, childID, at) },
		"MarkDeactivatedDue": func(tx pgx.Tx) error {
			_, err := store.MarkDeactivatedDue(t.Context(), tx, accountID, at)
			return err
		},
		"ProfileDeactivatedDue": func(tx pgx.Tx) error {
			_, err := store.ProfileDeactivatedDue(t.Context(), tx, accountID, childID, at)
			return err
		},
	} {
		err := inTx(t, pool, func(tx pgx.Tx) error {
			_, _ = tx.Exec(t.Context(), `SELECT 1 / 0`)
			return write(tx)
		})
		if err == nil || errors.Is(err, store.ErrNoAccount) || errors.Is(err, store.ErrNoProfile) {
			t.Errorf("%s in a failed transaction = %v, want a failure", name, err)
		}
	}
}
