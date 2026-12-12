package store

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
)

// GoneOn is a module of a profile that the image's index no longer names,
// with the profile's account, which the job takes the module's rows under.
type GoneOn struct {
	ProfileID string
	AccountID string
	ModuleID  string
}

// Key is the place of g in the order GoneModules pages by.
func (g GoneOn) Key() string { return g.ProfileID + " " + g.ModuleID }

// GoneModules is up to limit modules of profiles, of accounts no deletion
// marked, that a row of the profile names and kept does not: its connection,
// an attempt or the module of the sheet of a paper attempt, a lesson run, an
// engine's choice, an evidence or a goal item. They come in the order of Key,
// after after. An empty kept gives none: an image that names no module is no
// reason to delete every learner's data.
func GoneModules(ctx context.Context, db Lister, kept []string, after string, limit int) ([]GoneOn, error) {
	if len(kept) == 0 {
		return nil, nil
	}
	rows, err := db.Query(ctx, `WITH named (profile_id, module_id) AS (
			SELECT profile_id, module_id FROM connected_modules
			UNION SELECT profile_id, module_id FROM attempts WHERE module_id IS NOT NULL
			UNION SELECT profile_id, sheet_module FROM attempts WHERE sheet_module IS NOT NULL
			UNION SELECT profile_id, module_id FROM lesson_runs
			UNION SELECT profile_id, module_id FROM engine_choices WHERE module_id IS NOT NULL
			UNION SELECT profile_id, scope_module FROM engine_choices WHERE scope_module IS NOT NULL
			UNION SELECT profile_id, module_id FROM evidence WHERE module_id IS NOT NULL
			UNION SELECT profile_id, split_part(skill, '/', 1) || '/' || split_part(skill, '/', 2)
				FROM goal_items WHERE skill IS NOT NULL)
		SELECT n.profile_id, p.account_id, n.module_id FROM named n
		JOIN profiles p ON p.id = n.profile_id JOIN accounts a ON a.id = p.account_id
		WHERE a.deleting_at IS NULL AND NOT n.module_id = ANY($1)
			AND n.profile_id::text || ' ' || n.module_id > $2
		ORDER BY n.profile_id::text || ' ' || n.module_id LIMIT $3`, kept, after, limit)
	if err != nil {
		return nil, fmt.Errorf("store: choose the modules gone: %w", err)
	}
	gone, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (GoneOn, error) {
		var g GoneOn
		err := row.Scan(&g.ProfileID, &g.AccountID, &g.ModuleID)
		return g, err
	})
	if err != nil {
		return nil, fmt.Errorf("store: choose the modules gone: %w", err)
	}
	return gone, nil
}

// ForgetModule deletes in tx every row of the profile that names the module:
// the evidence of its attempts, their submissions and, by their cascade, their
// stored works, hint rungs and idempotency keys; its attempts, and the paper
// attempts on its sheet; its lesson runs; its engine's choices, and those for
// its goal skill that nothing begun of another module stands on; its goal
// items; its connection; and a portrait letter whose hard skill is of it. A
// choice made after one of its attempts or runs keeps no link to it, and one that shows a skill of it on the map no longer names the
// skill. The caches of the learner model and of the map's history are reset,
// so that they are rebuilt from the evidence left. It says whether the profile
// had any such row.
func ForgetModule(ctx context.Context, tx pgx.Tx, profileID, moduleID string) (bool, error) {
	// The journal gives up the module's rows only in a transaction that names it. Every choice made
	// after an attempt or a run of the module is unlinked first, its own too: the link cascades, and a
	// choice of a lesson that a run still stands on would go before the run.
	if _, err := tx.Exec(ctx, `SELECT set_config('api.gone_module', $1, true)`, moduleID); err != nil {
		return false, fmt.Errorf("store: name the module gone: %w", err)
	}
	prefix := moduleID + "/"
	statements := []struct {
		what, sql string
		// prefix says that $2 is the prefix of the module's full IDs rather than its ID.
		prefix bool
	}{
		{"unlink the choices after its attempts", `UPDATE engine_choices c SET after_attempt_id = NULL
			FROM attempts a WHERE c.profile_id = $1 AND a.profile_id = $1 AND a.id = c.after_attempt_id
				AND (a.module_id = $2 OR a.sheet_module = $2)`, false},
		{"unlink the choices after its lesson runs", `UPDATE engine_choices c SET after_lesson_run_id = NULL
			FROM lesson_runs r WHERE c.profile_id = $1 AND r.profile_id = $1 AND r.id = c.after_lesson_run_id
				AND r.module_id = $2`, false},
		{"delete its evidence", `DELETE FROM evidence WHERE profile_id = $1 AND module_id = $2`, false},
		{"delete the submissions of its attempts", `DELETE FROM submissions s USING attempts a
			WHERE s.profile_id = $1 AND a.profile_id = $1 AND a.id = s.attempt_id
				AND (a.module_id = $2 OR a.sheet_module = $2)`, false},
		{"delete its attempts", `DELETE FROM attempts WHERE profile_id = $1 AND (module_id = $2 OR sheet_module = $2)`, false},
		{"delete its lesson runs", `DELETE FROM lesson_runs WHERE profile_id = $1 AND module_id = $2`, false},
		{"unname its skills on the map", `UPDATE engine_choices SET map_skill = NULL
			WHERE profile_id = $1 AND starts_with(map_skill, $2)`, true},
		{"delete its choices", `DELETE FROM engine_choices c WHERE c.profile_id = $1
			AND (c.module_id = $2 OR c.scope_module = $2 OR starts_with(c.goal_skill, $3))
			AND NOT EXISTS (SELECT 1 FROM attempts a WHERE a.profile_id = $1 AND a.choice_id = c.id)
			AND NOT EXISTS (SELECT 1 FROM lesson_runs r WHERE r.profile_id = $1 AND r.choice_id = c.id)`, false},
		{"delete its goal items", `DELETE FROM goal_items WHERE profile_id = $1 AND starts_with(skill, $2)`, true},
		{"delete its connection", `DELETE FROM connected_modules WHERE profile_id = $1 AND module_id = $2`, false},
		{"delete the letter of its skill", `DELETE FROM portrait_letters WHERE profile_id = $1 AND starts_with(hard_skill, $2)`, true},
	}
	named := false
	for _, s := range statements {
		args := []any{profileID, moduleID}
		switch {
		case s.prefix:
			args = []any{profileID, prefix}
		case strings.Contains(s.sql, "$3"):
			args = append(args, prefix)
		}
		tag, err := tx.Exec(ctx, s.sql, args...)
		if err != nil {
			return false, fmt.Errorf("store: %s: %w", s.what, err)
		}
		named = named || tag.RowsAffected() > 0
	}
	if _, err := tx.Exec(ctx, `UPDATE skill_states SET state = NULL, learner_model_version = NULL,
		modules_release = NULL, format_window = NULL, last_seq = 0 WHERE profile_id = $1`, profileID); err != nil {
		return false, fmt.Errorf("store: reset the cache of the skill state: %w", err)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM map_history WHERE profile_id = $1`, profileID); err != nil {
		return false, fmt.Errorf("store: drop the cache of the map's history: %w", err)
	}
	return named, nil
}
