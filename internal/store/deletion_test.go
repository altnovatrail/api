package store_test

import (
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/altnovatrail/api/internal/store"
	"github.com/altnovatrail/api/internal/store/storetest"
)

func TestTheRowsOfAnAccountGoAndTheMinimalRecordsStay(t *testing.T) {
	t.Parallel()

	pool := storetest.DB(t)
	id := account(t, pool)
	ctx := t.Context()
	var profileID, consentID string
	if err := pool.QueryRow(ctx, `INSERT INTO profiles (account_id, owner, pseudonym, age_category, country,
			voicing_enabled, default_mode, ask_before_showing)
		VALUES ($1, false, 'Fox', 'under_13', 'US', true, 'by_steps', true) RETURNING id`, id).Scan(&profileID); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `INSERT INTO consents (account_id, profile_id, subject, state, age_category, country, confirmed_at)
		VALUES ($1, $2, 'child', 'confirmed', 'under_13', 'US', now()) RETURNING id`, id, profileID).Scan(&consentID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO account_texts (account_id, text_id, version, accepted_at) VALUES ($1, 'terms-of-use', 1, now())`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO problem_reports (account_id, reply, words, kind, text, created_at)
		VALUES ($1, 'correct_answer', 'w', 'other', '', now())`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE accounts SET key_checked_at = ARRAY[now()], debug_models = true WHERE id = $1`, id); err != nil {
		t.Fatal(err)
	}
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if err := store.MarkDeleting(ctx, tx, id); err != nil {
			return err
		}
		return store.ClearAccount(ctx, tx, id)
	})
	if err != nil {
		t.Fatal(err)
	}
	var method string
	if err := pool.QueryRow(ctx, `SELECT method FROM child_consent_records WHERE id = $1`, consentID).Scan(&method); err != nil || method != "" {
		t.Errorf("the minimal record = %q, %v; want it, with no method recorded", method, err)
	}
	if n := count(t, pool, "profiles"); n != 0 {
		t.Errorf("profiles = %d after the clearing, want none", n)
	}
	if count(t, pool, "account_texts") != 0 || count(t, pool, "problem_reports WHERE account_id IS NULL") != 1 {
		t.Error("want the texts gone and the report kept with no account")
	}
	// The checks of an own key go with the account's fields.
	if count(t, pool, "accounts WHERE cardinality(key_checked_at) > 0") != 0 {
		t.Error("want the checks of a key gone with the account's fields")
	}
	// So does the right of the debug mode.
	if count(t, pool, "accounts WHERE debug_models") != 0 {
		t.Error("want the right of the debug mode gone with the account's fields")
	}
	// The last step deletes the row, and a repeat finds it gone; the record stays.
	for range 2 {
		if err := store.DeleteAccountRow(ctx, pool, id); err != nil {
			t.Fatal(err)
		}
	}
	if count(t, pool, "accounts") != 0 || count(t, pool, "child_consent_records") != 1 {
		t.Error("want the account gone and its record kept")
	}
}

func TestAFailedStatementOfADeletionIsAFailure(t *testing.T) {
	t.Parallel()

	pool := storetest.DB(t)
	id := account(t, pool)
	for _, tc := range []struct {
		failOn string
		run    func(tx pgx.Tx) error
	}{
		{"INSERT INTO child_consent_records", func(tx pgx.Tx) error { return store.DeleteProfileRows(t.Context(), tx, id) }},
		{"DELETE FROM profiles", func(tx pgx.Tx) error { return store.DeleteProfileRows(t.Context(), tx, id) }},
		{"UPDATE problem_reports", func(tx pgx.Tx) error { return store.DeleteProfileRows(t.Context(), tx, id) }},
		{"UPDATE invite_codes", func(tx pgx.Tx) error { return store.ClearAccount(t.Context(), tx, id) }},
	} {
		if err := pgx.BeginFunc(t.Context(), &flaky{Pool: pool, failOn: tc.failOn}, tc.run); !errors.Is(err, errDown) {
			t.Errorf("failing on %q = %v, want the failure", tc.failOn, err)
		}
	}
	for _, failOn := range []string{"FOR UPDATE", "DELETE FROM consents", "DELETE FROM accounts"} {
		if err := store.DeleteAccountRow(t.Context(), &flaky{Pool: pool, failOn: failOn}, id); !errors.Is(err, errDown) {
			t.Errorf("DeleteAccountRow failing on %q = %v, want the failure", failOn, err)
		}
	}
}

// The deletion of a profile keeps its problem reports to their term with
// neither its ID nor its account's, and leaves the reports of the account's
// other profiles as they are.
func TestTheReportsOfAProfileDeletedKeepNoID(t *testing.T) {
	t.Parallel()

	pool := storetest.DB(t)
	id := account(t, pool)
	ctx := t.Context()
	profiles := make([]string, 2)
	for i := range profiles {
		if err := pool.QueryRow(ctx, `INSERT INTO profiles (account_id, owner, pseudonym, age_category, country,
				voicing_enabled, default_mode, ask_before_showing)
			VALUES ($1, false, 'Fox', 'under_13', 'US', true, 'by_steps', true) RETURNING id`, id).Scan(&profiles[i]); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `INSERT INTO problem_reports (account_id, profile_id, reply, words, kind, text, created_at)
			VALUES ($1, $2, 'portrait_letter', 'The letter.', 'wrong', '', now())`, id, profiles[i]); err != nil {
			t.Fatal(err)
		}
	}
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error { return store.DeleteProfileRows(ctx, tx, profiles[0]) }); err != nil {
		t.Fatal(err)
	}
	if count(t, pool, "problem_reports WHERE account_id IS NULL AND profile_id IS NULL") != 1 ||
		count(t, pool, "problem_reports WHERE account_id IS NOT NULL AND profile_id IS NOT NULL") != 1 {
		t.Error("want the deleted profile's report kept with no ID, and the other's as it was")
	}
}
