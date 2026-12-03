package model_test

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	learnermodel "github.com/altnovatrail/learner-model"
	"github.com/jackc/pgx/v5"

	"github.com/altnovatrail/api/internal/model"
	"github.com/altnovatrail/api/internal/packages/packagestest"
	"github.com/altnovatrail/api/internal/store"
	"github.com/altnovatrail/api/internal/store/storetest"
)

// history is the learner's history on m at the ends, read in a read-only
// snapshot.
func (l learner) history(t *testing.T, m *model.Model, ends []time.Time) model.History {
	t.Helper()
	var out model.History
	if err := pgx.BeginTxFunc(t.Context(), l.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly},
		func(tx pgx.Tx) error {
			var err error
			out, err = m.History(t.Context(), tx, l.profile, ends)
			return err
		}); err != nil {
		t.Fatal(err)
	}
	return out
}

// keep writes the cache of the history h, in a transaction of its own.
func (l learner) keep(t testing.TB, m *model.Model, h model.History) {
	t.Helper()
	if err := pgx.BeginFunc(t.Context(), l.pool, func(tx pgx.Tx) error {
		return m.KeepHistory(t.Context(), tx, l.profile, h)
	}); err != nil {
		t.Fatal(err)
	}
}

// cachedHistory is the learner's row of the cache of the history.
func (l learner) cachedHistory(t *testing.T) store.MapHistory {
	t.Helper()
	h, err := store.MapHistoryOf(t.Context(), l.pool, l.profile)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

// weekCounts is the evidence of each skill of each week of h, read at its end
// on m, without the skills with none.
func weekCounts(t *testing.T, m *model.Model, h model.History, ends []time.Time) []map[string]int {
	t.Helper()
	var out []map[string]int
	for i, week := range h.Weeks {
		read, err := m.Read(week, ends[i], []string{"example/choices"})
		if err != nil {
			t.Fatal(err)
		}
		got := counts(read)
		for skill, n := range got {
			if n == 0 {
				delete(got, skill)
			}
		}
		out = append(out, got)
	}
	return out
}

// The weeks of the history are the log replayed up to each end, as Before
// replays it, and the state now the look's. Replayed, they are kept under the
// image's mark, the journal's last evidence and the ends, and come from the
// cache while the three are the request's; new evidence, other ends and a cache
// that does not decode replay them again.
func TestTheHistoryIsReplayedAndKept(t *testing.T) {
	t.Parallel()

	m := base(t)
	pool := storetest.DB(t)
	l := newLearner(t, pool, 1)
	at := time.Now().UTC().Truncate(time.Second).Add(-72 * time.Hour)
	l.attempt(t, closed{pkg: current, task: "pick", reason: "correct", at: at, answers: right("pick")})
	l.attempt(t, closed{pkg: current, task: "pairs", reason: "correct", at: at.Add(24 * time.Hour), answers: right("pairs")})
	l.settle(t, m)
	ends := []time.Time{at, at.Add(time.Hour), at.Add(48 * time.Hour)}
	adding, comparing := "example/choices/skill/adding", "example/choices/skill/comparing"
	want := []map[string]int{{}, {adding: 1}, {adding: 1, comparing: 1}}

	h := l.history(t, m, ends)
	if got := weekCounts(t, m, h, ends); !reflect.DeepEqual(got, want) || !h.Keeps() {
		t.Fatalf("the weeks = %v, kept %v; want %v, to keep", got, h.Keeps(), want)
	}
	if h.Now.LastSeq != 2 || !reflect.DeepEqual(h.Now.State, l.look(t, m).State) {
		t.Errorf("the state now = %+v, want the look's", h.Now)
	}
	log := l.logOf(t, m)
	for i, end := range ends {
		replayed, err := m.Before(log, end, []string{"example/choices"})
		if err != nil {
			t.Fatal(err)
		}
		read, err := m.Read(h.Weeks[i], end, []string{"example/choices"})
		if err != nil || !reflect.DeepEqual(read.Modules, replayed.Modules) {
			t.Errorf("week %d = %+v, %v; want the replay %+v", i, read.Modules, err, replayed.Modules)
		}
	}
	l.keep(t, m, h)
	cached := l.cachedHistory(t)
	if cached.Mark != m.Mark() || cached.LastSeq != 2 || !slices.EqualFunc(cached.Ends, ends, time.Time.Equal) || len(cached.States) != 3 {
		t.Fatalf("the cache = %+v, want the image's mark, the last evidence and the ends", cached)
	}

	// From the cache: the states it holds, whatever they are.
	last := cached.States[2]
	if _, err := pool.Exec(t.Context(), `UPDATE map_history SET states = ARRAY[$2::bytea, $2, $2] WHERE profile_id = $1`, l.profile, last); err != nil {
		t.Fatal(err)
	}
	hit := l.history(t, m, ends)
	if got := weekCounts(t, m, hit, ends); hit.Keeps() || !reflect.DeepEqual(got, []map[string]int{want[2], want[2], want[2]}) {
		t.Errorf("the weeks of the cache = %v, kept %v; want its states, nothing to keep", got, hit.Keeps())
	}
	l.keep(t, m, hit)

	for name, change := range map[string]func() []time.Time{
		"other ends": func() []time.Time { return []time.Time{at, at.Add(time.Hour), at.Add(49 * time.Hour)} },
		"a state that does not decode": func() []time.Time {
			if _, err := pool.Exec(t.Context(), `UPDATE map_history SET states = ARRAY['\xff'::bytea, '\xff', '\xff'] WHERE profile_id = $1`, l.profile); err != nil {
				t.Fatal(err)
			}
			return ends
		},
		"new evidence": func() []time.Time {
			l.attempt(t, closed{pkg: current, task: "apples", reason: "correct", at: at.Add(30 * time.Hour), answers: right("apples")})
			l.settle(t, m)
			want[2] = map[string]int{adding: 2, comparing: 1}
			return ends
		},
	} {
		if _, err := pool.Exec(t.Context(), `UPDATE map_history SET week_ends = $2, states = ARRAY[$3::bytea, $3, $3], last_seq = $4
			WHERE profile_id = $1`, l.profile, ends, last, l.look(t, m).LastSeq); err != nil {
			t.Fatal(err)
		}
		asked := change()
		again := l.history(t, m, asked)
		got := weekCounts(t, m, again, asked)
		if !again.Keeps() || !reflect.DeepEqual(got[:2], want[:2]) {
			t.Errorf("%s: the weeks = %v, kept %v; want them replayed, to keep", name, got, again.Keeps())
		}
		l.keep(t, m, again)
		if c := l.cachedHistory(t); !slices.EqualFunc(c.Ends, asked, time.Time.Equal) || c.LastSeq != again.Now.LastSeq {
			t.Errorf("%s: the cache kept = %+v", name, c)
		}
	}
}

// The weeks are read through the current versions: a new current version
// replays them again, its mark another, and the evidence of adding goes to
// summing in the past weeks too.
func TestANewCurrentVersionReplaysTheWeeks(t *testing.T) {
	t.Parallel()

	m := base(t)
	// A new current version comes with a new release of modules.
	set := packagestest.Set(t, packagestest.Entry{Pkg: current, Release: "v0.2.0"}, packagestest.Entry{Pkg: major, Release: "v0.3.0"})
	set.Release = "v9.1.0"
	newer, err := model.New(set, version)
	if err != nil {
		t.Fatal(err)
	}
	pool := storetest.DB(t)
	l := newLearner(t, pool, nil)
	at := time.Now().UTC().Truncate(time.Second).Add(-48 * time.Hour)
	l.attempt(t, closed{pkg: current, task: "apples", reason: "correct", at: at, answers: right("apples")})
	l.settle(t, m)
	ends := []time.Time{at.Add(time.Hour)}
	l.keep(t, m, l.history(t, m, ends))

	h := l.history(t, newer, ends)
	if !h.Keeps() {
		t.Error("the history of a new current version is not replayed")
	}
	read, err := newer.Read(h.Weeks[0], ends[0], []string{"example/choices"})
	if err != nil {
		t.Fatal(err)
	}
	if got := counts(read); got["example/choices/skill/summing"] != 1 || got["example/choices/skill/adding"] != 0 {
		t.Errorf("the past week under the new version = %v, want the evidence of adding at summing", got)
	}
	l.keep(t, newer, h)
	if c := l.cachedHistory(t); c.Mark != newer.Mark() {
		t.Errorf("the cache's mark = %+v, want the new one %+v", c.Mark, newer.Mark())
	}
}

// A log with evidence owed is replayed with it and not kept, nor is a cache of
// a later mark overwritten; a history of no past week reads the look alone and
// keeps nothing, and a profile deleted keeps none.
func TestWhatTheHistoryDoesNotKeep(t *testing.T) {
	t.Parallel()

	m := base(t)
	pool := storetest.DB(t)
	l := newLearner(t, pool, 1)
	at := time.Now().UTC().Truncate(time.Second).Add(-48 * time.Hour)
	l.attempt(t, closed{pkg: current, task: "pick", reason: "correct", at: at, answers: right("pick")})
	ends := []time.Time{at.Add(time.Hour)}
	owed := l.history(t, m, ends)
	if got := weekCounts(t, m, owed, ends); owed.Keeps() || got[0]["example/choices/skill/adding"] != 1 {
		t.Errorf("the weeks of a log owing evidence = %v, kept %v; want the evidence owed in them, nothing kept", got, owed.Keeps())
	}

	l.settle(t, m)
	later := store.MapHistory{Mark: store.Mark{LearnerModel: "v9.0.0", Release: "v0.2.0", Window: m.Mark().Window}, LastSeq: 1,
		Ends: ends, States: [][]byte{{0xff}}}
	if err := pgx.BeginFunc(t.Context(), pool, func(tx pgx.Tx) error { return store.WriteMapHistory(t.Context(), tx, l.profile, later) }); err != nil {
		t.Fatal(err)
	}
	if h := l.history(t, m, ends); h.Keeps() || len(h.Weeks) != 1 {
		t.Errorf("a history over a cache of a later mark = %+v, want it replayed and not kept", h)
	}
	// Nor is one written after the history read: it stays.
	if _, err := pool.Exec(t.Context(), `DELETE FROM map_history WHERE profile_id = $1`, l.profile); err != nil {
		t.Fatal(err)
	}
	before := l.history(t, m, ends)
	if err := pgx.BeginFunc(t.Context(), pool, func(tx pgx.Tx) error { return store.WriteMapHistory(t.Context(), tx, l.profile, later) }); err != nil {
		t.Fatal(err)
	}
	l.keep(t, m, before)
	if c := l.cachedHistory(t); !before.Keeps() || c.Mark != later.Mark {
		t.Errorf("the cache after a history read before a later one = %+v, want the later one", c.Mark)
	}

	none := l.history(t, m, nil)
	if none.Keeps() || none.Weeks != nil || none.Now.LastSeq != 1 {
		t.Errorf("a history of no past week = %+v, want the look alone", none)
	}

	h := l.history(t, base(t), []time.Time{at})
	if _, err := pool.Exec(t.Context(), `DELETE FROM profiles WHERE id = $1`, l.profile); err != nil {
		t.Fatal(err)
	}
	l.keep(t, m, h)
	if c := l.cachedHistory(t); c.Ends != nil {
		t.Errorf("a profile deleted kept %+v", c)
	}
}

// The goal of the journal is each item of its last goal set with the moment it
// has stood in the goal from; a goal set that does not decode is left out.
func TestTheGoalOfTheJournalHasItsMoments(t *testing.T) {
	t.Parallel()

	m := base(t)
	pool := storetest.DB(t)
	l := newLearner(t, pool, nil)
	at := time.Now().UTC().Truncate(time.Second).Add(-time.Hour)
	l.goal(t, m, []learnermodel.GoalItem{{Area: "logic"}}, at)
	l.goal(t, m, []learnermodel.GoalItem{{Skill: "example/choices/skill/adding"}, {Area: "logic"}}, at.Add(time.Minute))
	if _, err := pool.Exec(t.Context(), `INSERT INTO evidence (profile_id, seq, goal_set_id, evidence)
		VALUES ($1, 3, gen_random_uuid(), '\xff')`, l.profile); err != nil {
		t.Fatal(err)
	}
	var got []learnermodel.GoalItemSince
	if err := pgx.BeginFunc(t.Context(), pool, func(tx pgx.Tx) error {
		var err error
		got, err = m.Goal(t.Context(), tx, l.profile)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	want := []learnermodel.GoalItemSince{{Item: learnermodel.GoalItem{Skill: "example/choices/skill/adding"}, SetAt: at.Add(time.Minute).Unix()},
		{Item: learnermodel.GoalItem{Area: "logic"}, SetAt: at.Unix()}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("the goal = %+v, want %+v", got, want)
	}
}

// secondTx is a transaction whose statements that hold failOn fail from the
// second on.
type secondTx struct {
	pgx.Tx
	failOn string
	seen   *int
}

func (f secondTx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if strings.Contains(sql, f.failOn) {
		if *f.seen++; *f.seen > 1 {
			return nil, errDown
		}
	}
	return f.Tx.Query(ctx, sql, args...)
}

// A statement of the history, of its cache and of the goal that fails is its
// failure, at each step: the cache read, the look and the log with it, the log
// after the look, the writing of the cache and the goal sets.
func TestAHistoryFailsWithItsStatements(t *testing.T) {
	t.Parallel()

	m := base(t)
	pool := storetest.DB(t)
	l := newLearner(t, pool, nil)
	at := time.Now().UTC().Truncate(time.Second).Add(-time.Hour)
	l.attempt(t, closed{pkg: current, task: "pick", reason: "correct", at: at, answers: right("pick")})
	l.settle(t, m)
	ends := []time.Time{at}
	h := l.history(t, m, ends)
	try := func(name string, tx func(pgx.Tx) pgx.Tx, call func(pgx.Tx) error) {
		t.Helper()
		begun, err := pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = begun.Rollback(t.Context()) }()
		if err := call(tx(begun)); !errors.Is(err, errDown) {
			t.Errorf("on %s: %v, want the failure", name, err)
		}
	}
	history := func(tx pgx.Tx) error {
		_, err := m.History(t.Context(), tx, l.profile, ends)
		return err
	}
	for _, failOn := range []string{"FROM map_history", "FROM skill_states WHERE", "FROM evidence e LEFT JOIN", "SELECT grade"} {
		try(failOn, func(tx pgx.Tx) pgx.Tx { return failingTx{Tx: tx, failOn: failOn} }, history)
	}
	try("goal_set_id IS NOT NULL", func(tx pgx.Tx) pgx.Tx { return failingTx{Tx: tx, failOn: "goal_set_id IS NOT NULL"} }, func(tx pgx.Tx) error {
		_, err := m.Goal(t.Context(), tx, l.profile)
		return err
	})
	for _, failOn := range []string{"FOR KEY SHARE", "FOR UPDATE", "INSERT INTO map_history"} {
		try(failOn, func(tx pgx.Tx) pgx.Tx { return failingTx{Tx: tx, failOn: failOn} }, func(tx pgx.Tx) error {
			return m.KeepHistory(t.Context(), tx, l.profile, h)
		})
	}

	// The cache of the request's mark and ends, and a journal gone on since: the
	// look reads, and the log after it fails.
	l.keep(t, m, h)
	l.attempt(t, closed{pkg: current, task: "pairs", reason: "correct", at: at.Add(time.Minute), answers: right("pairs")})
	l.settle(t, m)
	for _, failOn := range []string{"FROM skill_states WHERE", "FROM evidence e LEFT JOIN"} {
		try("the look of "+failOn, func(tx pgx.Tx) pgx.Tx { return failingTx{Tx: tx, failOn: failOn} }, history)
	}
	try("the log after the look", func(tx pgx.Tx) pgx.Tx { return secondTx{Tx: tx, failOn: "FROM evidence e LEFT JOIN", seen: new(int)} }, history)
}

// The states at the moments asked for beside the weeks are replayed from the
// log as Before replays it, the weeks coming from the cache all the same, and
// are never kept: with weeks from the cache nothing is to keep, and with no
// week neither.
func TestTheMomentsBesideTheWeeksAreReplayedAndNotKept(t *testing.T) {
	t.Parallel()

	m := base(t)
	pool := storetest.DB(t)
	l := newLearner(t, pool, 1)
	at := time.Now().UTC().Truncate(time.Second).Add(-72 * time.Hour)
	l.attempt(t, closed{pkg: current, task: "pick", reason: "correct", at: at, answers: right("pick")})
	l.attempt(t, closed{pkg: current, task: "pairs", reason: "correct", at: at.Add(24 * time.Hour), answers: right("pairs")})
	l.settle(t, m)
	ends := []time.Time{at.Add(time.Hour), at.Add(48 * time.Hour)}
	moment := at.Add(30 * time.Hour)
	l.keep(t, m, l.history(t, m, ends))
	cached := l.cachedHistory(t)

	history := func(ends []time.Time) model.History {
		var out model.History
		if err := pgx.BeginTxFunc(t.Context(), l.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly},
			func(tx pgx.Tx) error {
				var err error
				out, err = m.History(t.Context(), tx, l.profile, ends, moment)
				return err
			}); err != nil {
			t.Fatal(err)
		}
		return out
	}
	replayed, err := m.Before(l.logOf(t, m), moment, []string{"example/choices"})
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range [][]time.Time{ends, nil} {
		h := history(e)
		if len(h.At) != 1 || len(h.Weeks) != len(e) || h.Keeps() {
			t.Fatalf("by the ends %v: %d moments and %d weeks, kept %v; want one, the ends' and none kept", e, len(h.At), len(h.Weeks), h.Keeps())
		}
		read, err := m.Read(h.At[0], moment, []string{"example/choices"})
		if err != nil || !reflect.DeepEqual(read.Modules, replayed.Modules) {
			t.Errorf("by the ends %v the moment = %+v, %v; want the replay %+v", e, read.Modules, err, replayed.Modules)
		}
		if got := weekCounts(t, m, h, e); len(e) > 0 && !reflect.DeepEqual(got, []map[string]int{
			{"example/choices/skill/adding": 1}, {"example/choices/skill/adding": 1, "example/choices/skill/comparing": 1}}) {
			t.Errorf("the weeks from the cache = %v", got)
		}
	}
	if again := l.cachedHistory(t); !reflect.DeepEqual(again, cached) {
		t.Errorf("the cache changed: %+v, was %+v", again, cached)
	}

	// New evidence: the weeks are replayed with the moment, and kept without it.
	l.attempt(t, closed{pkg: current, task: "apples", reason: "correct", at: at.Add(50 * time.Hour), answers: right("apples")})
	l.settle(t, m)
	h := history(ends)
	if !h.Keeps() || len(h.At) != 1 || len(h.Weeks) != 2 {
		t.Errorf("after new evidence: %d moments and %d weeks, kept %v; want one, two and to keep", len(h.At), len(h.Weeks), h.Keeps())
	}
	l.keep(t, m, h)
	if kept := l.cachedHistory(t); len(kept.States) != 2 || kept.LastSeq != 3 {
		t.Errorf("the cache after new evidence = %+v, want the two weeks through the third evidence", kept)
	}
}
