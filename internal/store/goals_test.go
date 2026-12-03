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

// A profile's goal is written whole, in order, replaces the one before, and is
// read with the profile; the schema holds up to three items, each exactly one
// of an area and a skill, none twice; and the goal goes with the profile.
func TestAGoalIsWrittenWholeAndGoesWithTheProfile(t *testing.T) {
	t.Parallel()

	pool := storetest.DB(t)
	ctx := t.Context()
	accountID := account(t, pool)
	profileID := ownerProfile(t, pool, accountID, time.Now())
	write := func(goal []store.GoalItem) error {
		return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error { return store.WriteGoal(ctx, tx, profileID, goal) })
	}
	if goal, err := store.Goal(ctx, pool, profileID); err != nil || goal != nil {
		t.Fatalf("a new profile's goal = %v, %v; want none", goal, err)
	}

	goal := []store.GoalItem{{Area: "numbers"}, {Skill: "example/choices/skill/adding"}, {Area: "logic"}}
	if err := write(goal); err != nil {
		t.Fatal(err)
	}
	if got, err := store.Goal(ctx, pool, profileID); err != nil || !slices.Equal(got, goal) {
		t.Errorf("the goal = %v, %v; want %v", got, err, goal)
	}
	if p, err := store.ProfileWithConsent(ctx, pool, accountID, profileID); err != nil || !slices.Equal(p.Goal, goal) {
		t.Errorf("the profile's goal = %v, %v; want %v", p.Goal, err, goal)
	}
	view, err := store.AccountView(ctx, pool, accountID)
	if err != nil || len(view.Profiles) != 1 || !slices.Equal(view.Profiles[0].Goal, goal) {
		t.Errorf("the account's view = %+v, %v; want the goal %v", view.Profiles, err, goal)
	}
	reordered := []store.GoalItem{goal[2], goal[0]}
	if err := write(reordered); err != nil {
		t.Fatal(err)
	}
	if got, err := store.Goal(ctx, pool, profileID); err != nil || !slices.Equal(got, reordered) {
		t.Errorf("the goal rewritten = %v, %v; want %v", got, err, reordered)
	}

	for name, bad := range map[string][]store.GoalItem{
		"four items":    {{Area: "logic"}, {Area: "numbers"}, {Area: "space"}, {Area: "language"}},
		"an area twice": {{Area: "logic"}, {Area: "logic"}},
		"a skill twice": {{Skill: "a/b/skill/c"}, {Skill: "a/b/skill/c"}},
		"both":          {{Area: "logic", Skill: "a/b/skill/c"}},
		"neither":       {{}},
	} {
		if err := write(bad); err == nil {
			t.Errorf("the schema kept a goal of %s", name)
		}
	}
	if got, err := store.Goal(ctx, pool, profileID); err != nil || !slices.Equal(got, reordered) {
		t.Errorf("the goal after the refusals = %v, %v; want %v", got, err, reordered)
	}

	// The export gives the goal in force, each item an area or a skill.
	var exported store.ExportedProfile
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) (err error) {
		exported, err = store.ExportProfile(ctx, tx, accountID, profileID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if g := exported.Profile.Goal; len(g) != 2 || g[0].Area == nil || *g[0].Area != "logic" || g[0].Skill != nil ||
		g[1].Area == nil || *g[1].Area != "numbers" {
		t.Errorf("the exported goal = %+v, want the areas logic and numbers", g)
	}
	if err := write([]store.GoalItem{{Skill: "example/choices/skill/adding"}}); err != nil {
		t.Fatal(err)
	}
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) (err error) {
		exported, err = store.ExportProfile(ctx, tx, accountID, profileID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if g := exported.Profile.Goal; len(g) != 1 || g[0].Skill == nil || *g[0].Skill != "example/choices/skill/adding" || g[0].Area != nil {
		t.Errorf("the exported goal = %+v, want the skill adding", g)
	}

	if err := write(nil); err != nil {
		t.Fatal(err)
	}
	if got, err := store.Goal(ctx, pool, profileID); err != nil || got != nil {
		t.Errorf("the goal removed = %v, %v; want none", got, err)
	}
	if err := write(goal); err != nil {
		t.Fatal(err)
	}
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error { return store.DeleteProfileRows(ctx, tx, profileID) }); err != nil {
		t.Fatal(err)
	}
	if n := count(t, pool, "goal_items"); n != 0 {
		t.Errorf("the profile deleted left %d items of its goal", n)
	}
}

// A goal on a database that fails is the failure, wherever it fails, and the
// goal stays as it was.
func TestAGoalOnADatabaseThatFailsIsItsFailure(t *testing.T) {
	t.Parallel()

	pool := storetest.DB(t)
	ctx := t.Context()
	profileID := ownerProfile(t, pool, account(t, pool), time.Now())
	goal := []store.GoalItem{{Area: "logic"}}
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error { return store.WriteGoal(ctx, tx, profileID, goal) }); err != nil {
		t.Fatal(err)
	}
	for _, failOn := range []string{"DELETE FROM goal_items", "INSERT INTO goal_items"} {
		err := pgx.BeginFunc(ctx, &flaky{Pool: pool, failOn: failOn}, func(tx pgx.Tx) error {
			return store.WriteGoal(ctx, tx, profileID, []store.GoalItem{{Area: "numbers"}})
		})
		if !errors.Is(err, errDown) {
			t.Errorf("%s: %v, want the failure", failOn, err)
		}
	}
	err := pgx.BeginFunc(ctx, &flaky{Pool: pool, failOn: "FROM goal_items"}, func(tx pgx.Tx) error {
		_, err := store.Goal(ctx, tx, profileID)
		return err
	})
	if !errors.Is(err, errDown) {
		t.Errorf("the reading = %v, want the failure", err)
	}
	if got, err := store.Goal(ctx, pool, profileID); err != nil || !slices.Equal(got, goal) {
		t.Errorf("the goal after the failures = %v, %v; want %v", got, err, goal)
	}
}
