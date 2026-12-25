package store_test

import (
	"errors"
	"io/fs"
	"os"
	"slices"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/altnovatrail/api/internal/store"
	"github.com/altnovatrail/api/internal/store/storetest"
)

// stop is the task sum of the module example/m stopped at the version for the
// reason.
func stop(version, reason string) store.StoppedTask {
	return store.StoppedTask{ModuleID: "example/m", ModuleVersion: version, TaskID: "sum", Reason: reason}
}

// stopTasks adds the stops in a transaction of its own.
func stopTasks(t *testing.T, pool *pgxpool.Pool, tasks ...store.StoppedTask) []store.StoppedTask {
	t.Helper()
	var added []store.StoppedTask
	if err := pgx.BeginFunc(t.Context(), pool, func(tx pgx.Tx) (err error) {
		added, err = store.StopTasks(t.Context(), tx, tasks)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return added
}

// The list of stops holds each version of a task once a reason, in the order of
// their numbers: the same stop again adds nothing, another reason or version
// adds its own. It is only added to, and takes no reason but the index's.
func TestTheStopsAreOnlyAddedTo(t *testing.T) {
	t.Parallel()

	pool := storetest.DB(t)
	ctx := t.Context()
	if none, err := store.StoppedTasks(ctx, pool); err != nil || len(none) != 0 {
		t.Fatalf("the stops of a new database = %+v, %v; want none", none, err)
	}
	first := stopTasks(t, pool, stop("0.1.0", "answer_leak"), stop("0.2.0", "answer_leak"))
	again := stopTasks(t, pool, stop("0.1.0", "answer_leak"))
	second := stopTasks(t, pool, stop("0.1.0", "wrong_key"), stop("0.2.0", "answer_leak"))
	if len(first) != 2 || len(again) != 0 || len(second) != 1 {
		t.Fatalf("added %+v, then %+v and %+v; want two, none and the one of another reason", first, again, second)
	}
	list, err := store.StoppedTasks(ctx, pool)
	if err != nil || !slices.Equal(list, append(first, second...)) {
		t.Errorf("the stops = %+v, %v; want those added, in their order", list, err)
	}
	if !slices.IsSortedFunc(list, func(a, b store.StoppedTask) int { return int(a.Number - b.Number) }) || list[0].Number < 1 {
		t.Errorf("the numbers of %+v do not grow from 1", list)
	}

	for _, sql := range []string{`UPDATE stopped_tasks SET reason = 'wrong_key'`, `DELETE FROM stopped_tasks`, `TRUNCATE stopped_tasks`,
		`INSERT INTO stopped_tasks (module_id, module_version, task_id, reason) VALUES ('example/m', '0.1.0', 'sum', 'dangerous_bundle')`} {
		if _, err := pool.Exec(ctx, sql); err == nil {
			t.Errorf("%s: no failure", sql)
		}
	}
	if kept, err := store.StoppedTasks(ctx, pool); err != nil || !slices.Equal(kept, list) {
		t.Errorf("the stops after the changes refused = %+v, %v; want them as they were", kept, err)
	}
}

// Of two writers at once the second waits for the first, so that the numbers
// are committed in their order; a reader waits for none.
func TestTwoStopsAtOnceAreNumberedInTheOrderTheyAreCommitted(t *testing.T) {
	t.Parallel()

	pool := storetest.DB(t)
	ctx := t.Context()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	first, err := store.StopTasks(ctx, tx, []store.StoppedTask{stop("0.1.0", "wrong_key")})
	if err != nil {
		t.Fatal(err)
	}
	second := make(chan []store.StoppedTask, 1)
	go func() {
		var added []store.StoppedTask
		err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) (err error) {
			added, err = store.StopTasks(ctx, tx, []store.StoppedTask{stop("0.2.0", "wrong_key")})
			return err
		})
		if err != nil {
			t.Error(err)
		}
		second <- added
	}()
	// The second writer stands at the lock before the first commits.
	for waiting := 0; waiting == 0; {
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM pg_locks WHERE relation = 'stopped_tasks'::regclass AND NOT granted`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Millisecond)
	}
	if read, err := store.StoppedTasks(ctx, pool); err != nil || len(read) != 0 {
		t.Errorf("a reader beside both reads %+v, %v; want none committed yet", read, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if got := <-second; len(got) != 1 || got[0].Number <= first[0].Number {
		t.Errorf("the second writer's stops = %+v, want a number after %d", got, first[0].Number)
	}
}

// A statement of the stops that fails is its failure.
func TestTheStatementsOfTheStopsFail(t *testing.T) {
	t.Parallel()

	pool := storetest.DB(t)
	for failOn, call := range map[string]func(tx pgx.Tx) error{
		"FROM stopped_tasks": func(tx pgx.Tx) error {
			_, err := store.StoppedTasks(t.Context(), tx)
			return err
		},
		"LOCK TABLE stopped_tasks": func(tx pgx.Tx) error {
			_, err := store.StopTasks(t.Context(), tx, nil)
			return err
		},
		"INSERT INTO stopped_tasks": func(tx pgx.Tx) error {
			_, err := store.StopTasks(t.Context(), tx, []store.StoppedTask{stop("0.1.0", "wrong_key")})
			return err
		},
	} {
		tx, err := (&flaky{Pool: pool, failOn: failOn}).Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if err := call(tx); !errors.Is(err, errDown) {
			t.Errorf("on %q: %v, want the failure", failOn, err)
		}
		_ = tx.Rollback(t.Context())
	}
}

// migratedTo is a database at the schema before the migration of the number
// given, and the function that runs that migration alone: those after it are
// not its test's.
func migratedTo(t *testing.T, number string) (*pgxpool.Pool, func()) {
	t.Helper()
	url := storetest.URL(t, false)
	before, with := fstest.MapFS{}, fstest.MapFS{}
	files := os.DirFS("migrations")
	entries, err := fs.ReadDir(files, ".")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.Name()[:len(number)] > number {
			continue
		}
		data, err := fs.ReadFile(files, e.Name())
		if err != nil {
			t.Fatal(err)
		}
		with[e.Name()] = &fstest.MapFile{Data: data}
		if e.Name() < number {
			before[e.Name()] = with[e.Name()]
		}
	}
	if _, _, err := store.MigrateFiles(t.Context(), url, before); err != nil {
		t.Fatal(err)
	}
	pool, err := pgxpool.New(t.Context(), url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool, func() {
		t.Helper()
		if applied, _, err := store.MigrateFiles(t.Context(), url, with); err != nil || applied != 1 {
			t.Fatalf("the migration applied %d, %v; want itself alone", applied, err)
		}
	}
}

// The migration of the stops leaves the caches of the learner model as they
// were, on no stop, and a choice made before it with none named; an attempt may
// then close for its task stopped, which leaves its lesson run open and owes no
// evidence.
func TestTheMigrationOfTheStopsKeepsTheRowsThereAre(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	pool, migrate := migratedTo(t, "0054")
	accountID := account(t, pool)
	e := &e3{pool: pool, accountID: accountID, profileID: ownerProfile(t, pool, accountID, time.Now())}
	choice := e.choice(t, "task")
	for _, sql := range []string{
		`INSERT INTO skill_states (profile_id, state, learner_model_version, modules_release, format_window, last_seq)
			VALUES ($1, '\x01', 'v0.1.4', 'v0.1.0', '0.4', 3)
			ON CONFLICT (profile_id) DO UPDATE SET state = EXCLUDED.state, learner_model_version = EXCLUDED.learner_model_version,
				modules_release = EXCLUDED.modules_release, format_window = EXCLUDED.format_window, last_seq = EXCLUDED.last_seq`,
		`INSERT INTO map_history (profile_id, learner_model_version, modules_release, format_window, last_seq, week_ends, states)
			VALUES ($1, 'v0.1.4', 'v0.1.0', '0.4', 3, ARRAY[now()], ARRAY['\x01'::bytea])`,
	} {
		if _, err := pool.Exec(ctx, sql, e.profileID); err != nil {
			t.Fatal(err)
		}
	}
	migrate()

	mark := store.Mark{LearnerModel: "v0.1.4", Release: "v0.1.0", Window: "0.4"}
	if s, err := store.SkillStateOf(ctx, pool, e.profileID); err != nil || s.Mark != mark || s.LastSeq != 3 {
		t.Errorf("the cache of the state = %+v, %v; want it under %+v", s, err, mark)
	}
	if h, err := store.MapHistoryOf(ctx, pool, e.profileID); err != nil || h.Mark != mark || h.LastSeq != 3 {
		t.Errorf("the cache of the history = %+v, %v; want it under %+v", h, err, mark)
	}
	var named bool
	if err := pool.QueryRow(ctx, `SELECT stops IS NOT NULL FROM engine_choices WHERE id = $1`, choice).Scan(&named); err != nil || named {
		t.Errorf("the choice made before names its stops %v, %v; want none", named, err)
	}

	run, err := e.run(t, "example/m/lesson/l1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.attempt(t, "lesson_run_id, segment, close_reason, closed_at, wrong_answers", run, 1, "task_stopped", time.Now(), 2); err != nil {
		t.Fatal(err)
	}
	var open bool
	if err := pool.QueryRow(ctx, `SELECT ended_at IS NULL FROM lesson_runs WHERE id = $1`, run).Scan(&open); err != nil || !open {
		t.Errorf("the run whose attempt closed for its task stopped is open %v, %v; want it open", open, err)
	}
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		owed, err := store.OwedAttempts(ctx, tx, e.profileID, []string{digest})
		if len(owed) != 0 {
			t.Errorf("the attempt owes %+v, want no evidence", owed)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

// The marks of both caches and the record of a choice keep the number of the
// last stop, and a module that left resets the cache's.
func TestTheMarksAndTheChoiceKeepTheLastStop(t *testing.T) {
	t.Parallel()

	e := newE3(t)
	ctx := t.Context()
	mark := store.Mark{LearnerModel: "v0.1.4", Release: "v0.1.0", Window: "0.4", Stops: 7}
	var choice string
	if err := pgx.BeginFunc(ctx, e.pool, func(tx pgx.Tx) (err error) {
		if _, err = store.HoldSkillState(ctx, tx, e.profileID); err != nil {
			return err
		}
		if err = store.WriteSkillState(ctx, tx, e.profileID, store.SkillState{State: []byte{1}, Mark: mark}); err != nil {
			return err
		}
		if err = store.WriteMapHistory(ctx, tx, e.profileID, store.MapHistory{Mark: mark, Ends: []time.Time{time.Now()}, States: [][]byte{{1}}}); err != nil {
			return err
		}
		choice, err = store.WriteChoice(ctx, tx, e.profileID, store.NewChoice{Kind: "task", ModuleID: "example/m", TaskID: "sum", ReasonCode: 6,
			PackageDigest: digest, AgeCategory: "adult", Mark: mark, EngineVersion: "v0.1.4"}, time.Now())
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if s, err := store.SkillStateOf(ctx, e.pool, e.profileID); err != nil || s.Mark != mark {
		t.Errorf("the mark of the state = %+v, %v; want %+v", s.Mark, err, mark)
	}
	if h, err := store.MapHistoryOf(ctx, e.pool, e.profileID); err != nil || h.Mark != mark {
		t.Errorf("the mark of the history = %+v, %v; want %+v", h.Mark, err, mark)
	}
	var kept *int64
	if err := e.pool.QueryRow(ctx, `SELECT stops FROM engine_choices WHERE id = $1`, choice).Scan(&kept); err != nil || kept == nil || *kept != 7 {
		t.Errorf("the choice keeps the stop %v, %v; want 7", kept, err)
	}
	if err := pgx.BeginFunc(ctx, e.pool, func(tx pgx.Tx) error {
		held, err := store.HoldMapHistory(ctx, tx, e.profileID)
		if err != nil || held != mark {
			t.Errorf("the mark held = %+v, %v; want %+v", held, err, mark)
		}
		_, err = store.ForgetModule(ctx, tx, e.profileID, "example/m")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if s, err := store.SkillStateOf(ctx, e.pool, e.profileID); err != nil || s.Mark != (store.Mark{}) {
		t.Errorf("the mark after a module left = %+v, %v; want none", s.Mark, err)
	}
}
