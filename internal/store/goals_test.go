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

// A profile's goal is one area with its month, which replaces the one before
// and is read with the profile and its age category; the schema holds an area
// and a month that ends after it begins. An end removes the goal and is kept
// with the profile, the newest first, 30 days: an older one is deleted when an
// end is written, or the account's are read. The export gives the goal and the
// ends of 30 days, one with nothing left to do by its own reason, and the goal
// and its ends go with the profile.
func TestAGoalIsOneAreaWithItsMonthAndItsEnds(t *testing.T) {
	t.Parallel()

	pool := storetest.DB(t)
	ctx := t.Context()
	accountID := account(t, pool)
	profileID := ownerProfile(t, pool, accountID, time.Now())
	write := func(fn func(tx pgx.Tx) error) error { return pgx.BeginFunc(ctx, pool, fn) }
	if _, held, err := store.GoalOf(ctx, pool, profileID); err != nil || held {
		t.Fatalf("a new profile's goal = %v, %v; want none", held, err)
	}

	now := time.Now().UTC().Truncate(time.Second)
	goal := store.Goal{Area: "numbers", SetAt: now, Until: now.AddDate(0, 0, 30)}
	if err := write(func(tx pgx.Tx) error { return store.WriteGoal(ctx, tx, profileID, goal) }); err != nil {
		t.Fatal(err)
	}
	if got, held, err := store.GoalOf(ctx, pool, profileID); err != nil || !held || !sameGoal(got.Goal, goal) || got.AgeCategory != "adult" {
		t.Errorf("the goal = %+v, %v, %v; want %+v of an adult", got, held, err, goal)
	}
	if p, err := store.ProfileWithConsent(ctx, pool, accountID, profileID); err != nil || p.Goal == nil || !sameGoal(*p.Goal, goal) || p.GoalEnds != nil {
		t.Errorf("the profile's goal = %+v, ends %v, %v; want %+v and none", p.Goal, p.GoalEnds, err, goal)
	}
	replaced := store.Goal{Area: "logic", SetAt: now.Add(time.Minute), Until: now.AddDate(0, 1, 0)}
	if err := write(func(tx pgx.Tx) error { return store.WriteGoal(ctx, tx, profileID, replaced) }); err != nil {
		t.Fatal(err)
	}
	view, err := store.AccountView(ctx, pool, accountID)
	if err != nil || len(view.Profiles) != 1 || view.Profiles[0].Goal == nil || !sameGoal(*view.Profiles[0].Goal, replaced) {
		t.Errorf("the account's view = %+v, %v; want the goal %+v", view.Profiles, err, replaced)
	}
	for name, bad := range map[string]store.Goal{
		"no area":            {SetAt: now, Until: now.Add(time.Hour)},
		"a month that ended": {Area: "logic", SetAt: now, Until: now},
	} {
		if err := write(func(tx pgx.Tx) error { return store.WriteGoal(ctx, tx, profileID, bad) }); err == nil {
			t.Errorf("the schema kept a goal of %s", name)
		}
	}

	const keptMargin = 10 * time.Minute
	old := store.GoalEnd{Area: "space", Reason: store.GoalReached, EndedAt: now.Add(-store.GoalEndsKept - time.Second)}
	// The export reads the database's clock, later than now by the test's own run: a margin it never spends.
	kept := store.GoalEnd{Area: "space", Reason: store.GoalMonthOver, EndedAt: now.Add(-store.GoalEndsKept + keptMargin)}
	if _, err := pool.Exec(ctx, `INSERT INTO goal_ends (profile_id, area, reason, ended_at) VALUES ($1, $2, $3, $4), ($1, $5, $6, $7)`,
		profileID, old.Area, old.Reason, old.EndedAt, kept.Area, kept.Reason, kept.EndedAt); err != nil {
		t.Fatal(err)
	}
	removed := store.GoalEnd{Area: "logic", Reason: store.GoalRemoved, EndedAt: now}
	if err := write(func(tx pgx.Tx) error { return store.EndGoal(ctx, tx, profileID, removed, now) }); err != nil {
		t.Fatal(err)
	}
	p, err := store.ProfileWithConsent(ctx, pool, accountID, profileID)
	if want := []store.GoalEnd{removed, kept}; err != nil || p.Goal != nil || !sameEnds(p.GoalEnds, want) {
		t.Errorf("after the end the goal = %+v, ends %+v, %v; want none and %+v", p.Goal, p.GoalEnds, err, want)
	}
	if got := store.LiveGoalEnds(p.GoalEnds, now.Add(keptMargin+time.Second)); !sameEnds(got, []store.GoalEnd{removed}) {
		t.Errorf("the ends of 30 days past the margin = %+v, want the newest alone", got)
	}
	for _, bad := range []store.GoalEnd{{Reason: store.GoalRemoved, EndedAt: now}, {Area: "logic", Reason: "lost", EndedAt: now}} {
		if err := write(func(tx pgx.Tx) error { return store.EndGoal(ctx, tx, profileID, bad, now) }); err == nil {
			t.Errorf("the schema kept the end %+v", bad)
		}
	}

	var exported store.ExportedProfile
	exportOf := func() {
		t.Helper()
		if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) (err error) {
			exported, err = store.ExportProfile(ctx, tx, accountID, profileID)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	exportOf()
	if e := exported.Profile.GoalEnds; exported.Profile.Goal != nil || len(e) != 2 || e[0].Area != "logic" || e[0].Reason != "removed" ||
		e[1].Reason != "month_over" {
		t.Errorf("the exported goal = %+v, ends %+v; want none, and logic removed, space's month over", exported.Profile.Goal, e)
	}
	if err := write(func(tx pgx.Tx) error { return store.WriteGoal(ctx, tx, profileID, goal) }); err != nil {
		t.Fatal(err)
	}
	exportOf()
	if g := exported.Profile.Goal; g == nil || g.Area != "numbers" || string(g.SetAt) != goal.SetAt.Format(time.RFC3339) ||
		string(g.Until) != goal.Until.Format(time.RFC3339) {
		t.Errorf("the exported goal = %+v, want %+v", g, goal)
	}
	left := store.GoalEnd{Area: "numbers", Reason: store.GoalNothingLeft, EndedAt: now.Add(-time.Minute)}
	if err := write(func(tx pgx.Tx) error { return store.EndGoal(ctx, tx, profileID, left, now) }); err != nil {
		t.Fatalf("the schema refused an end with nothing left: %v", err)
	}
	exportOf()
	if e := exported.Profile.GoalEnds; exported.Profile.Goal != nil || len(e) < 2 || e[0].Area != "logic" || e[1].Area != "numbers" ||
		e[1].Reason != "nothing_left" {
		t.Errorf("the exported goal = %+v, ends %+v; want none, and numbers with nothing left after logic", exported.Profile.Goal, e)
	}

	if err := store.DropGoalEnds(ctx, pool, accountID, now.Add(keptMargin+time.Second)); err != nil {
		t.Fatal(err)
	}
	if n := count(t, pool, "goal_ends"); n != 2 {
		t.Errorf("the account's ends dropped by their term left %d, want 2", n)
	}
	if err := write(func(tx pgx.Tx) error { return store.DeleteProfileRows(ctx, tx, profileID) }); err != nil {
		t.Fatal(err)
	}
	if n, m := count(t, pool, "goals"), count(t, pool, "goal_ends"); n != 0 || m != 0 {
		t.Errorf("the profile deleted left %d goals and %d ends", n, m)
	}
}

// sameGoal says whether the goals are of one area and moments.
func sameGoal(a, b store.Goal) bool {
	return a.Area == b.Area && a.SetAt.Equal(b.SetAt) && a.Until.Equal(b.Until)
}

// sameEnds says whether the ends are the same, in order.
func sameEnds(a, b []store.GoalEnd) bool {
	return slices.EqualFunc(a, b, func(x, y store.GoalEnd) bool {
		return x.Area == y.Area && x.Reason == y.Reason && x.EndedAt.Equal(y.EndedAt)
	})
}

// A goal on a database that fails is the failure, wherever it fails, and the
// goal stays as it was.
func TestAGoalOnADatabaseThatFailsIsItsFailure(t *testing.T) {
	t.Parallel()

	pool := storetest.DB(t)
	ctx := t.Context()
	accountID := account(t, pool)
	profileID := ownerProfile(t, pool, accountID, time.Now())
	now := time.Now().UTC().Truncate(time.Second)
	goal := store.Goal{Area: "logic", SetAt: now, Until: now.Add(time.Hour)}
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error { return store.WriteGoal(ctx, tx, profileID, goal) }); err != nil {
		t.Fatal(err)
	}
	for _, failOn := range []string{"INSERT INTO goals", "DELETE FROM goals", "INSERT INTO goal_ends", "DELETE FROM goal_ends"} {
		err := pgx.BeginFunc(ctx, &flaky{Pool: pool, failOn: failOn}, func(tx pgx.Tx) error {
			if err := store.WriteGoal(ctx, tx, profileID, store.Goal{Area: "numbers", SetAt: now, Until: now.Add(time.Hour)}); err != nil {
				return err
			}
			return store.EndGoal(ctx, tx, profileID, store.GoalEnd{Area: "numbers", Reason: store.GoalRemoved, EndedAt: now}, now)
		})
		if !errors.Is(err, errDown) {
			t.Errorf("%s: %v, want the failure", failOn, err)
		}
	}
	err := pgx.BeginFunc(ctx, &flaky{Pool: pool, failOn: "FROM goals g"}, func(tx pgx.Tx) error {
		_, _, err := store.GoalOf(ctx, tx, profileID)
		return err
	})
	if !errors.Is(err, errDown) {
		t.Errorf("the reading = %v, want the failure", err)
	}
	err = pgx.BeginFunc(ctx, &flaky{Pool: pool, failOn: "DELETE FROM goal_ends"}, func(tx pgx.Tx) error {
		return store.DropGoalEnds(ctx, tx, accountID, now)
	})
	if !errors.Is(err, errDown) {
		t.Errorf("the drop of the old ends = %v, want the failure", err)
	}
	if got, held, err := store.GoalOf(ctx, pool, profileID); err != nil || !held || !sameGoal(got.Goal, goal) {
		t.Errorf("the goal after the failures = %+v, %v, %v; want %+v", got, held, err, goal)
	}
}

// DropOldGoals deletes of every profile the ends kept their term and the goals
// whose month ended as long ago, and leaves the younger ones.
func TestTheOldGoalsOfEveryProfileGo(t *testing.T) {
	t.Parallel()

	pool := storetest.DB(t)
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Second)
	due := now.Add(-store.GoalEndsKept)
	for _, until := range []time.Time{due, due.Add(time.Second)} {
		id := ownerProfile(t, pool, account(t, pool), time.Now())
		if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			return store.WriteGoal(ctx, tx, id, store.Goal{Area: "logic", SetAt: until.AddDate(0, -1, 0), Until: until})
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `INSERT INTO goal_ends (profile_id, area, reason, ended_at) VALUES ($1, 'space', 'reached', $2)`, id, until); err != nil {
			t.Fatal(err)
		}
	}
	for _, failOn := range []string{"DELETE FROM goal_ends", "DELETE FROM goals"} {
		err := pgx.BeginFunc(ctx, &flaky{Pool: pool, failOn: failOn}, func(tx pgx.Tx) error {
			_, err := store.DropOldGoals(ctx, tx, now)
			return err
		})
		if !errors.Is(err, errDown) {
			t.Errorf("%s: %v, want the failure", failOn, err)
		}
	}
	if n, err := store.DropOldGoals(ctx, pool, now); err != nil || n != 2 {
		t.Errorf("DropOldGoals = %d, %v; want an end and a goal", n, err)
	}
	if ends, goals := count(t, pool, "goal_ends"), count(t, pool, "goals"); ends != 1 || goals != 1 {
		t.Errorf("left %d ends and %d goals, want the younger of each", ends, goals)
	}
}
