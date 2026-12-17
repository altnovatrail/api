package store_test

import (
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/altnovatrail/api/internal/store"
	"github.com/altnovatrail/api/internal/store/storetest"
)

// The children of an account are its children's profiles and its consents for
// a child with no profile, waiting or confirmed: not the owner's profile, not
// the consent of a profile counted already, not an adult's own consent and not
// another account's.
func TestTheChildrenAreTheProfilesAndTheConsentsWithNoProfile(t *testing.T) {
	t.Parallel()

	pool := storetest.DB(t)
	id, other := account(t, pool), account(t, pool)
	if _, err := pool.Exec(t.Context(), `INSERT INTO consents (account_id, subject, state, age_category, country, confirmed_at)
		VALUES ($1, 'child', 'waiting', 'under_13', 'US', NULL), ($1, 'child', 'confirmed', 'under_13', 'US', now()),
			($1, 'adult', 'confirmed', 'adult', 'US', now()), ($2, 'child', 'waiting', 'under_13', 'US', NULL)`,
		id, other); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), `INSERT INTO profiles
		(account_id, owner, pseudonym, age_category, country, voicing_enabled, default_mode, ask_before_showing)
		VALUES ($1, true, 'Owl', 'adult', 'US', false, 'self', false),
			($1, false, 'Fox', 'under_13', 'US', true, 'by_steps', true)`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), `INSERT INTO consents (account_id, profile_id, subject, state, age_category, country,
		confirmed_at) SELECT $1, id, 'child', 'confirmed', 'under_13', 'US', now() FROM profiles WHERE account_id = $1 AND NOT owner`,
		id); err != nil {
		t.Fatal(err)
	}
	var children int
	err := pgx.BeginFunc(t.Context(), pool, func(tx pgx.Tx) error {
		var err error
		children, err = store.Children(t.Context(), tx, id)
		return err
	})
	if err != nil || children != 3 {
		t.Errorf("Children = %d, %v; want a profile and two consents with none", children, err)
	}

	err = pgx.BeginFunc(t.Context(), &flaky{Pool: pool, failOn: "FROM consents"}, func(tx pgx.Tx) error {
		_, err := store.Children(t.Context(), tx, id)
		return err
	})
	if !errors.Is(err, errDown) {
		t.Errorf("Children on a failing statement = %v, want the failure", err)
	}
}
