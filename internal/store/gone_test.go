package store_test

import (
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/altnovatrail/api/internal/store"
	"github.com/altnovatrail/api/internal/store/storetest"
)

// The modules gone are those a profile's row names and the index does not, a
// page at a time past the last key seen; with no module kept, none.
func TestTheModulesGoneArePaged(t *testing.T) {
	t.Parallel()

	pool := storetest.DB(t)
	var account string
	if err := pool.QueryRow(t.Context(), `INSERT INTO accounts (auth_uid, last_request_on) VALUES ('uid', $1) RETURNING id`,
		today).Scan(&account); err != nil {
		t.Fatal(err)
	}
	profile := ownerProfile(t, pool, account, today)
	for _, module := range []string{"example/a", "example/kept", "example/c"} {
		if _, err := pool.Exec(t.Context(), `INSERT INTO connected_modules (profile_id, module_id) VALUES ($1, $2)`, profile, module); err != nil {
			t.Fatal(err)
		}
	}
	if gone, err := store.GoneModules(t.Context(), pool, nil, "", 10); err != nil || gone != nil {
		t.Fatalf("no module kept: %v, %v; want none", gone, err)
	}
	kept := []string{"example/kept"}
	first, err := store.GoneModules(t.Context(), pool, kept, "", 1)
	if err != nil {
		t.Fatal(err)
	}
	want := store.GoneOn{ProfileID: profile, AccountID: account, ModuleID: "example/a"}
	if len(first) != 1 || first[0] != want {
		t.Fatalf("the first page is %+v, want %+v", first, want)
	}
	next, err := store.GoneModules(t.Context(), pool, kept, first[0].Key(), 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(next) != 1 || next[0].ModuleID != "example/c" {
		t.Fatalf("the next page is %+v, want example/c alone", next)
	}

	// A profile with no row of the module has nothing to forget; a transaction
	// that ended forgets nothing and says so.
	err = pgx.BeginFunc(t.Context(), pool, func(tx pgx.Tx) error {
		named, err := store.ForgetModule(t.Context(), tx, profile, "example/none")
		if err == nil && named {
			t.Error("a module with no row is said to have had one")
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	// An attempt of a module kept that began again from one of the module gone
	// holds it: the delete fails, and so does the forgetting.
	var choice, goneAttempt string
	if err := pool.QueryRow(t.Context(), `INSERT INTO engine_choices (profile_id, kind, module_id, task_id)
		VALUES ($1, 'task', 'example/a', 'pick') RETURNING id`, profile).Scan(&choice); err != nil {
		t.Fatal(err)
	}
	const digest = "sha256:cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"
	if err := pool.QueryRow(t.Context(), `INSERT INTO attempts (profile_id, package_digest, module_id, module_version,
		module_format_version, module_kit_version, task_id, seed, choice_id, closed_at, close_reason)
		VALUES ($1, $2, 'example/a', '1.0.0', '0.4', 'v0.3.0', 'pick', 1, $3, now(), 'left') RETURNING id`, profile, digest, choice).Scan(&goneAttempt); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), `INSERT INTO attempts (profile_id, package_digest, module_id, module_version,
		module_format_version, module_kit_version, task_id, seed, previous_attempt_id)
		VALUES ($1, $2, 'example/kept', '1.0.0', '0.4', 'v0.3.0', 'pick', 1, $3)`, profile, digest, goneAttempt); err != nil {
		t.Fatal(err)
	}
	if err := pgx.BeginFunc(t.Context(), pool, func(tx pgx.Tx) error {
		_, err := store.ForgetModule(t.Context(), tx, profile, "example/a")
		return err
	}); err == nil {
		t.Error("an attempt held by another module's was deleted")
	}

	tx, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := store.ForgetModule(t.Context(), tx, profile, "example/a"); err == nil {
		t.Error("a transaction that ended forgot a module")
	}
}
