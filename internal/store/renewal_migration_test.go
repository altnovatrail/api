package store_test

import (
	"io/fs"
	"os"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/altnovatrail/api/internal/store"
	"github.com/altnovatrail/api/internal/store/storetest"
)

// The migration of a consent asked anew keeps every consent and every text
// accepted, and leaves the release before it at work for the minutes of a
// deployment: the texts it writes with an account, its consent's replacement
// and the return of a profile go as they did.
func TestTheMigrationOfARenewalKeepsTheConsents(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	url := storetest.URL(t, false)
	files := os.DirFS("migrations")
	entries, err := fs.ReadDir(files, ".")
	if err != nil {
		t.Fatal(err)
	}
	before, with := fstest.MapFS{}, fstest.MapFS{}
	for _, e := range entries {
		data, err := fs.ReadFile(files, e.Name())
		if err != nil {
			t.Fatal(err)
		}
		with[e.Name()] = &fstest.MapFile{Data: data}
		if strings.HasSuffix(e.Name(), "_consent_renewal.sql") {
			break
		}
		before[e.Name()] = with[e.Name()]
	}
	if len(with) != len(before)+1 {
		t.Fatal("the migrations hold none of the renewal")
	}
	if _, _, err := store.MigrateFiles(ctx, url, before); err != nil {
		t.Fatal(err)
	}
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)

	id := account(t, pool)
	owner := ownerProfile(t, pool, id, time.Now())
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	exec(`INSERT INTO account_texts (account_id, text_id, version, accepted_at) VALUES
		($1, 'privacy-policy', 6, now()), ($1, 'terms-of-use', 2, now())
		ON CONFLICT (account_id, text_id) DO UPDATE SET version = excluded.version`, id)
	exec(`INSERT INTO consents (account_id, subject, state, age_category, country, giver, text_version, method, confirmed_at)
		VALUES ($1, 'child', 'confirmed', 'under_13', 'US', 'parent', 2, 'owner_statement', now())`, id)
	if applied, _, err := store.MigrateFiles(ctx, url, with); err != nil || applied != 1 {
		t.Fatalf("the migration = %d, %v; want one applied", applied, err)
	}
	if n := count(t, pool, "account_texts"); n != 2 {
		t.Errorf("the texts accepted after the migration = %d, want 2", n)
	}
	if n := count(t, pool, "consents WHERE text_version = 2 AND giver = 'parent' AND state = 'confirmed'"); n != 1 {
		t.Errorf("the consents after the migration = %d, want the parent's to version 2", n)
	}
	// As the release before writes the texts of a new account.
	other := account(t, pool)
	exec(`INSERT INTO account_texts (account_id, text_id, version, accepted_at) VALUES ($1, 'terms-of-use', 2, now())
		ON CONFLICT DO NOTHING`, other)
	// The new release's second version beside the first, and an answer that goes
	// with its profile.
	exec(`INSERT INTO account_texts (account_id, text_id, version, accepted_at) VALUES ($1, 'terms-of-use', 3, now())`, id)
	exec(`INSERT INTO consent_answers (profile_id, giver, text_version, consented, answered_at) VALUES ($1, 'parent', 3, false, now())`, owner)
	exec(`DELETE FROM consents WHERE profile_id = $1`, owner)
	exec(`DELETE FROM profiles WHERE id = $1`, owner)
	if n := count(t, pool, "consent_answers"); n != 0 {
		t.Errorf("the answers of a deleted profile = %d, want none", n)
	}
}
