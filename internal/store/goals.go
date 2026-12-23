package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// GoalItem is the item of the goal for the tutor a choice toward the goal led
// to, as the goal held it: exactly one of an area, by its code in the module
// format's closed list, and a skill, by its full ID, which only a choice made
// toward a goal of several items, before a goal held one area, has.
type GoalItem struct {
	Area  string `json:"area"`
	Skill string `json:"skill"`
}

// Goal is a profile's goal for the tutor: its area, when its month began and
// when it ends, both in whole seconds.
type Goal struct {
	Area  string    `json:"area"`
	SetAt time.Time `json:"set_at"`
	Until time.Time `json:"until"`
}

// The reasons a goal for the tutor ends, as the schema and the export write
// them.
const (
	GoalReached     = "reached"
	GoalNothingLeft = "nothing_left"
	GoalMonthOver   = "month_over"
	GoalRemoved     = "removed"
)

// GoalEnd is an end of a profile's goal for the tutor: its area, why — a word
// of the reasons above — and when.
type GoalEnd struct {
	Area    string    `json:"area"`
	Reason  string    `json:"reason"`
	EndedAt time.Time `json:"ended_at"`
}

// GoalEndsKept is how long an end of a goal is kept from its moment: one at it
// or older is deleted when the ends are written or read, and by the daily job.
const GoalEndsKept = 30 * 24 * time.Hour

// HeldGoal is a profile's goal for the tutor with the profile's age category,
// which the check of its end reads the modules by.
type HeldGoal struct {
	Goal
	AgeCategory string
}

// GoalOf is the profile's goal for the tutor, and false while it has none.
func GoalOf(ctx context.Context, db Querier, profileID string) (HeldGoal, bool, error) {
	var g HeldGoal
	err := db.QueryRow(ctx, `SELECT g.area, g.set_at, g.until, p.age_category FROM goals g JOIN profiles p ON p.id = g.profile_id
		WHERE g.profile_id = $1`, profileID).Scan(&g.Area, &g.SetAt, &g.Until, &g.AgeCategory)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return HeldGoal{}, false, nil
	case err != nil:
		return HeldGoal{}, false, fmt.Errorf("store: read the goal: %w", err)
	}
	return g, true, nil
}

// WriteGoal makes goal the profile's goal for the tutor in tx, in place of the
// one it had, with no end of that one.
func WriteGoal(ctx context.Context, tx pgx.Tx, profileID string, goal Goal) error {
	if _, err := tx.Exec(ctx, `INSERT INTO goals (profile_id, area, set_at, until) VALUES ($1, $2, $3, $4)
		ON CONFLICT (profile_id) DO UPDATE SET area = excluded.area, set_at = excluded.set_at, until = excluded.until`,
		profileID, goal.Area, goal.SetAt, goal.Until); err != nil {
		return fmt.Errorf("store: write the goal: %w", err)
	}
	return nil
}

// EndGoal removes the profile's goal for the tutor in tx and records its end,
// dropping the profile's ends kept their term by now.
func EndGoal(ctx context.Context, tx pgx.Tx, profileID string, end GoalEnd, now time.Time) error {
	if _, err := tx.Exec(ctx, `DELETE FROM goals WHERE profile_id = $1`, profileID); err != nil {
		return fmt.Errorf("store: remove the goal: %w", err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO goal_ends (profile_id, area, reason, ended_at) VALUES ($1, $2, $3, $4)`,
		profileID, end.Area, end.Reason, end.EndedAt); err != nil {
		return fmt.Errorf("store: record the end of the goal: %w", err)
	}
	return dropGoalEnds(ctx, tx, `profile_id = $1`, profileID, now)
}

// DropGoalEnds deletes the ends of the goals of the account's profiles kept
// their term by now.
func DropGoalEnds(ctx context.Context, db Querier, accountID string, now time.Time) error {
	return dropGoalEnds(ctx, db, `profile_id IN (SELECT id FROM profiles WHERE account_id = $1)`, accountID, now)
}

// DropOldGoals deletes the ends of the goals of every profile kept their term by
// now, a batch at a time, and the goals whose month ended as long ago: a goal is
// ended when its profile is read, by the time its month was over, so that of a
// profile nobody reads it would leave no end that is kept.
func DropOldGoals(ctx context.Context, db Querier, now time.Time) (int64, error) {
	before := now.Add(-GoalEndsKept)
	ends, err := inBatches(ctx, db, `DELETE FROM goal_ends WHERE ctid IN (
		SELECT ctid FROM goal_ends WHERE ended_at <= $1 LIMIT $2)`, before, "drop the old ends of the goals")
	if err != nil {
		return ends, err
	}
	goals, err := inBatches(ctx, db, `DELETE FROM goals WHERE ctid IN (
		SELECT ctid FROM goals WHERE until <= $1 LIMIT $2)`, before, "drop the goals whose month is long over")
	return ends + goals, err
}

func dropGoalEnds(ctx context.Context, db Querier, where, id string, now time.Time) error {
	if _, err := db.Exec(ctx, `DELETE FROM goal_ends WHERE `+where+` AND ended_at <= $2`, id, now.Add(-GoalEndsKept)); err != nil {
		return fmt.Errorf("store: drop the old ends of the goal: %w", err)
	}
	return nil
}

// LiveGoalEnds is of ends, the newest first, those their term has not taken by
// now.
func LiveGoalEnds(ends []GoalEnd, now time.Time) []GoalEnd {
	var out []GoalEnd
	for _, e := range ends {
		if now.Before(e.EndedAt.Add(GoalEndsKept)) {
			out = append(out, e)
		}
	}
	return out
}

// area is the item's area, empty for no item or an item of a skill.
func (g *GoalItem) area() string {
	if g == nil {
		return ""
	}
	return g.Area
}

// skill is the item's skill, empty for no item or an item of an area.
func (g *GoalItem) skill() string {
	if g == nil {
		return ""
	}
	return g.Skill
}

// goalItemOf is the item of a choice's columns of it, none when both are NULL.
func goalItemOf(area, skill *string) *GoalItem {
	if area == nil && skill == nil {
		return nil
	}
	return &GoalItem{Area: deref(area), Skill: deref(skill)}
}
