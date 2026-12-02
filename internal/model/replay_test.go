package model_test

import (
	"bytes"
	"errors"
	"reflect"
	"testing"
	"time"

	learnermodel "github.com/altnovatrail/learner-model"
	"github.com/jackc/pgx/v5"

	"github.com/altnovatrail/api/internal/model"
	"github.com/altnovatrail/api/internal/packages/packagestest"
	"github.com/altnovatrail/api/internal/store"
	"github.com/altnovatrail/api/internal/store/storetest"
)

// logOf is the learner's log on m, read in a read-only snapshot.
func (l learner) logOf(t *testing.T, m *model.Model) model.Log {
	t.Helper()
	var out model.Log
	if err := pgx.BeginTxFunc(t.Context(), l.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly},
		func(tx pgx.Tx) error {
			var err error
			out, err = m.Log(t.Context(), tx, l.profile)
			return err
		}); err != nil {
		t.Fatal(err)
	}
	return out
}

// counts is the count of the evidence of each skill a readout gives.
func counts(r learnermodel.Readout) map[string]int {
	out := map[string]int{}
	for _, m := range r.Modules {
		for _, s := range m.Skills {
			out[s.Skill] = int(s.EvidenceCount)
		}
	}
	return out
}

// The log replayed up to a moment takes the records before it, in the order of
// the log, as the fold takes them — a goal set, a piece that does not decode
// and the evidence of a wrong key left out, the evidence owed taken after the
// journal —, and writes nothing; with no record after the moment it reads as
// the look does.
func TestALogIsReplayedUpToAMoment(t *testing.T) {
	t.Parallel()

	m := base(t)
	pool := storetest.DB(t)
	l := newLearner(t, pool, 1)
	at := time.Now().UTC().Truncate(time.Second).Add(-3 * time.Hour)
	l.attempt(t, closed{pkg: current, task: "pick", reason: "correct", at: at, answers: right("pick")})
	l.settle(t, m)
	l.goal(t, m, []learnermodel.GoalItem{{Area: "numbers"}}, at.Add(10*time.Minute))
	l.attempt(t, closed{pkg: earlier, task: "pick", reason: "correct", at: at.Add(20 * time.Minute), answers: right("pick")})
	l.settle(t, m)
	junk := l.attempt(t, closed{pkg: current, task: "pick", reason: "done", at: at.Add(30 * time.Minute)})
	if _, err := pool.Exec(t.Context(), `INSERT INTO evidence (profile_id, seq, attempt_id, package_digest, module_id, evidence)
		VALUES ($1, 4, $2, $3, 'example/choices', '\xff')`, l.profile, junk, current.Digest); err != nil {
		t.Fatal(err)
	}
	l.attempt(t, closed{pkg: current, task: "pairs", reason: "correct", at: at.Add(time.Hour), answers: right("pairs")})
	l.settle(t, m)
	// Owed: closed with no request after it.
	l.attempt(t, closed{pkg: current, task: "apples", reason: "correct", at: at.Add(2 * time.Hour), answers: right("apples")})

	before := l.cache(t)
	var journal int
	if err := pool.QueryRow(t.Context(), `SELECT count(*) FROM evidence WHERE profile_id = $1`, l.profile).Scan(&journal); err != nil {
		t.Fatal(err)
	}
	log := l.logOf(t, m)
	engine := []string{"example/choices"}
	comparing, adding := "example/choices/skill/comparing", "example/choices/skill/adding"
	for _, c := range []struct {
		name   string
		moment time.Time
		want   map[string]int
	}{
		{"before every record", at, map[string]int{}},
		{"after the first", at.Add(time.Second), map[string]int{adding: 1}},
		{"at the second, which it leaves out", at.Add(time.Hour), map[string]int{adding: 1}},
		{"after the journal", at.Add(time.Hour + time.Second), map[string]int{adding: 1, comparing: 1}},
		{"after the evidence owed", at.Add(2*time.Hour + time.Second), map[string]int{adding: 2, comparing: 1}},
	} {
		read, err := m.Before(log, c.moment, engine)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		got := counts(read)
		for skill, n := range got {
			if n == 0 {
				delete(got, skill)
			}
		}
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: the evidence = %v, want %v", c.name, got, c.want)
		}
	}

	later := time.Now().Add(time.Hour)
	replayed, err := m.Before(log, later, engine)
	if err != nil {
		t.Fatal(err)
	}
	looked, err := m.Read(l.look(t, m), later, engine)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(replayed.Modules, looked.Modules) {
		t.Errorf("the log replayed whole = %+v, want the look's %+v", replayed.Modules, looked.Modules)
	}
	after := l.cache(t)
	var journalAfter int
	if err := pool.QueryRow(t.Context(), `SELECT count(*) FROM evidence WHERE profile_id = $1`, l.profile).Scan(&journalAfter); err != nil {
		t.Fatal(err)
	}
	if journalAfter != journal || after.LastSeq != before.LastSeq || string(after.State) != string(before.State) {
		t.Errorf("reading the log wrote: the journal %d to %d, the cache through %d to %d", journal, journalAfter, before.LastSeq, after.LastSeq)
	}
}

// The log is replayed through the current versions: under a major version that
// renamed adding summing, the evidence of adding goes to summing.
func TestALogIsReplayedThroughTheCurrentVersions(t *testing.T) {
	t.Parallel()

	built(t)
	m, _ := modelOf(t, packagestest.Entry{Pkg: current, Release: "v0.2.0"}, packagestest.Entry{Pkg: major, Release: "v0.3.0"})
	l := newLearner(t, storetest.DB(t), nil)
	l.attempt(t, closed{pkg: current, task: "apples", reason: "correct", at: time.Now().Add(-time.Hour), answers: right("apples")})
	read, err := m.Before(l.logOf(t, m), time.Now(), []string{"example/choices"})
	if err != nil {
		t.Fatal(err)
	}
	if got := counts(read); got["example/choices/skill/summing"] != 1 || len(got) != 1 {
		t.Errorf("the replay = %v, want the evidence of adding at summing", got)
	}
}

// A statement of the log that fails is its failure, at each step; a module of
// the engine that is none is refused, as Read refuses it.
func TestALogFailsWithItsStatements(t *testing.T) {
	t.Parallel()

	m := base(t)
	pool := storetest.DB(t)
	l := newLearner(t, pool, nil)
	l.attempt(t, closed{pkg: current, task: "pick", reason: "correct", at: time.Now().Add(-time.Hour), answers: right("pick")})
	for _, failOn := range []string{"SELECT grade", "FROM attempts a WHERE", "DISTINCT module_id", "FROM evidence e LEFT JOIN"} {
		tx, err := pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := m.Log(t.Context(), failingTx{Tx: tx, failOn: failOn}, l.profile); !errors.Is(err, errDown) {
			t.Errorf("on %q: %v, want the failure", failOn, err)
		}
		_ = tx.Rollback(t.Context())
	}
	if _, err := m.Before(l.logOf(t, m), time.Now(), []string{"none"}); err == nil {
		t.Error("a module of the engine that is no module was read")
	}
}

// A look gives each closed attempt that owes its evidence the evidence the
// settling then writes, and leaves the others as the journal has them.
func TestALookGivesTheEvidenceOwedToItsAttempt(t *testing.T) {
	t.Parallel()

	m := base(t)
	pool := storetest.DB(t)
	l := newLearner(t, pool, 1)
	at := time.Now().UTC().Truncate(time.Second).Add(-time.Hour)
	written := l.attempt(t, closed{pkg: current, task: "pick", reason: "correct", at: at, answers: right("pick")})
	l.settle(t, m)
	owed := l.attempt(t, closed{pkg: current, task: "pairs", reason: "correct", at: at.Add(time.Minute), answers: right("pairs")})
	closedOf := func() map[string][]byte {
		t.Helper()
		attempts, err := store.ClosedAttempts(t.Context(), pool, l.profile, "")
		if err != nil {
			t.Fatal(err)
		}
		out := map[string][]byte{}
		for _, a := range l.look(t, m).Closed(attempts) {
			out[a.ID] = a.Evidence
		}
		return out
	}
	looked := closedOf()
	if looked[owed] == nil || looked[written] == nil {
		t.Fatalf("the look gave the attempts %v, want the evidence of both", looked)
	}
	l.settle(t, m)
	if settled := closedOf(); !bytes.Equal(settled[owed], looked[owed]) || !bytes.Equal(settled[written], looked[written]) {
		t.Error("the look gave other evidence than the settling wrote")
	}
}
