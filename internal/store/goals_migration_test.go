package store_test

import (
	"bytes"
	"io/fs"
	"os"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	learnermodel "github.com/altnovatrail/learner-model"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/altnovatrail/api/internal/store"
	"github.com/altnovatrail/api/internal/store/storetest"
)

// The migration that makes a goal one area with its month removes every goal
// saved before, of up to three items, each an area or a skill: the profile
// that had one gets a goal of none in its journal, after its last evidence,
// as learner-model encodes it at the migration's time in whole seconds, and no
// end, and has no goal; a profile with none gets nothing. Then goal_items takes
// no row, as the release before it would write during the rollout.
func TestTheMigrationRemovesEveryGoalSaved(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	url := storetest.URL(t, false)
	// The migration alone, on the schema before it: the migrations after it are not this test's.
	before, with := fstest.MapFS{}, fstest.MapFS{}
	files := os.DirFS("migrations")
	entries, err := fs.ReadDir(files, ".")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.Name() < "0042" {
			data, err := fs.ReadFile(files, e.Name())
			if err != nil {
				t.Fatal(err)
			}
			with[e.Name()] = &fstest.MapFile{Data: data}
			if e.Name() < "0041" {
				before[e.Name()] = with[e.Name()]
			}
		}
	}
	if _, version, err := store.MigrateFiles(ctx, url, before); err != nil || version != 40 {
		t.Fatalf("the migrations before = %d, %v; want 40", version, err)
	}
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)

	withGoal := ownerProfile(t, pool, account(t, pool), time.Now())
	without := ownerProfile(t, pool, account(t, pool), time.Now())
	items := []learnermodel.GoalItem{{Area: "numbers"}, {Skill: "example/choices/skill/adding"}, {Skill: "example/choices/skill/comparing"}}
	set, err := learnermodel.EncodeEvidence(learnermodel.GoalSet(items, time.Now().Add(-time.Hour).Unix()))
	if err != nil {
		t.Fatal(err)
	}
	for _, sql := range []string{
		`INSERT INTO skill_states (profile_id) VALUES ($1)`,
		`INSERT INTO evidence (profile_id, seq, goal_set_id, recorded_at, evidence) VALUES ($1, 1, gen_random_uuid(), now(), $2)`,
		`INSERT INTO goal_items (profile_id, place, area) VALUES ($1, 1, 'numbers')`,
		`INSERT INTO goal_items (profile_id, place, skill) VALUES ($1, 2, 'example/choices/skill/adding')`,
		`INSERT INTO goal_items (profile_id, place, skill) VALUES ($1, 3, 'example/choices/skill/comparing')`,
	} {
		args := []any{withGoal}
		if strings.Contains(sql, "$2") {
			args = append(args, set)
		}
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}

	if applied, version, err := store.MigrateFiles(ctx, url, with); err != nil || applied != 1 || version != 41 {
		t.Fatalf("the migration = %d at %d, %v; want one, at 41", applied, version, err)
	}
	if n, g, e := count(t, pool, "goal_items"), count(t, pool, "goals"), count(t, pool, "goal_ends"); n != 0 || g != 0 || e != 0 {
		t.Errorf("after the migration goal_items holds %d rows, goals %d and goal_ends %d; want none", n, g, e)
	}
	journal, err := store.Journal(ctx, pool, withGoal, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(journal) != 2 || !journal[1].GoalSet || journal[1].Seq != 2 {
		t.Fatalf("the journal = %+v, want the goal set and a goal set of none after it", journal)
	}
	var at time.Time
	if err := pool.QueryRow(ctx, `SELECT recorded_at FROM evidence WHERE profile_id = $1 AND seq = 2`, withGoal).Scan(&at); err != nil {
		t.Fatal(err)
	}
	// The migration writes the bytes of a goal set of kind 4, the kind learner-model wrote then.
	const migrationKind = 4
	none := learnermodel.GoalSet(nil, at.Unix())
	none.Kind = migrationKind
	want, err := learnermodel.EncodeEvidence(none)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(journal[1].Evidence, want) || !at.Equal(at.Truncate(time.Second)) {
		t.Errorf("the goal set of none = %x at %v, want %x, in whole seconds", journal[1].Evidence, at, want)
	}
	var log []learnermodel.Evidence
	for _, entry := range journal {
		e, err := learnermodel.DecodeEvidence(entry.Evidence)
		if err != nil {
			t.Fatal(err)
		}
		log = append(log, e)
	}
	if goal := learnermodel.GoalBefore(log, learnermodel.NoBound); goal != nil {
		t.Errorf("the journal's goal after the migration = %+v, want none", goal)
	}
	if other, err := store.Journal(ctx, pool, without, 0); err != nil || len(other) != 0 {
		t.Errorf("the journal of a profile with no goal = %+v, %v; want none", other, err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO goal_items (profile_id, place, area) VALUES ($1, 1, 'logic')`, withGoal); err == nil {
		t.Error("goal_items took a row after the migration")
	}
}
