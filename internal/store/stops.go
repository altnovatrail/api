package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// StoppedTask is a task of a module stopped at a version, by its local ID — a
// template's own, whichever instance an attempt got —, with the reason, a word
// of the module index's withdrawals, when, and its number in the list of stops,
// from 1.
type StoppedTask struct {
	Number        int64
	ModuleID      string
	ModuleVersion string
	TaskID        string
	Reason        string
	StoppedAt     time.Time
}

// StoppedTasks is every stop there is, in the order of their numbers, read by
// one statement. The writer commits the numbers in their order (StopTasks), so
// the last of them names the whole list.
func StoppedTasks(ctx context.Context, db Querier) ([]StoppedTask, error) {
	var numbers []int64
	var modules, versions, tasks, reasons []string
	var at []time.Time
	if err := db.QueryRow(ctx, `SELECT coalesce(array_agg(number ORDER BY s.number), '{}'),
			coalesce(array_agg(module_id ORDER BY s.number), '{}'), coalesce(array_agg(module_version ORDER BY s.number), '{}'),
			coalesce(array_agg(task_id ORDER BY s.number), '{}'), coalesce(array_agg(reason ORDER BY s.number), '{}'),
			coalesce(array_agg(stopped_at ORDER BY s.number), '{}')
		FROM stopped_tasks s`).Scan(&numbers, &modules, &versions, &tasks, &reasons, &at); err != nil {
		return nil, fmt.Errorf("store: read the stopped tasks: %w", err)
	}
	out := make([]StoppedTask, len(numbers))
	for i, n := range numbers {
		out[i] = StoppedTask{Number: n, ModuleID: modules[i], ModuleVersion: versions[i], TaskID: tasks[i], Reason: reasons[i], StoppedAt: at[i]}
	}
	return out, nil
}

// StopTasks adds the stops tasks to the list in tx, READ COMMITTED, and gives
// those it added, each with its number: one there already, by its module,
// version, task and reason, stays as it is. The table is held to the end of tx
// against another writer, and against no reader, so that no smaller number is
// committed after a larger one.
func StopTasks(ctx context.Context, tx pgx.Tx, tasks []StoppedTask) ([]StoppedTask, error) {
	if _, err := tx.Exec(ctx, `LOCK TABLE stopped_tasks IN SHARE ROW EXCLUSIVE MODE`); err != nil {
		return nil, fmt.Errorf("store: hold the stopped tasks: %w", err)
	}
	var added []StoppedTask
	for _, s := range tasks {
		err := tx.QueryRow(ctx, `INSERT INTO stopped_tasks (module_id, module_version, task_id, reason)
			VALUES ($1, $2, $3, $4) ON CONFLICT DO NOTHING RETURNING number, stopped_at`,
			s.ModuleID, s.ModuleVersion, s.TaskID, s.Reason).Scan(&s.Number, &s.StoppedAt)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			continue
		case err != nil:
			return nil, fmt.Errorf("store: stop a task: %w", err)
		}
		added = append(added, s)
	}
	return added, nil
}
