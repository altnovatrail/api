package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// GoalItem is an item of a profile's goal for the tutor: exactly one of an
// area, by its code in the module format's closed list, and a skill, by its
// full ID.
type GoalItem struct {
	Area  string `json:"area"`
	Skill string `json:"skill"`
}

// Goal is the profile's goal for the tutor, its items in order, none while it
// has no goal.
func Goal(ctx context.Context, db Querier, profileID string) ([]GoalItem, error) {
	var goal []GoalItem
	if err := db.QueryRow(ctx, `SELECT `+goalItemsJSON+` FROM goal_items g WHERE g.profile_id = $1`,
		profileID).Scan(&goal); err != nil {
		return nil, fmt.Errorf("store: read the goal: %w", err)
	}
	if len(goal) == 0 {
		return nil, nil
	}
	return goal, nil
}

// WriteGoal makes goal, its items in order, the profile's goal for the tutor in
// tx, in place of the one it had; no items remove it.
func WriteGoal(ctx context.Context, tx pgx.Tx, profileID string, goal []GoalItem) error {
	if _, err := tx.Exec(ctx, `DELETE FROM goal_items WHERE profile_id = $1`, profileID); err != nil {
		return fmt.Errorf("store: remove the goal: %w", err)
	}
	for i, item := range goal {
		if _, err := tx.Exec(ctx, `INSERT INTO goal_items (profile_id, place, area, skill)
			VALUES ($1, $2, nullif($3, ''), nullif($4, ''))`, profileID, i+1, item.Area, item.Skill); err != nil {
			return fmt.Errorf("store: write the goal: %w", err)
		}
	}
	return nil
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
