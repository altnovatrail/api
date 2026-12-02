package model_test

import (
	"bytes"
	"testing"
	"time"

	learnermodel "github.com/altnovatrail/learner-model"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/altnovatrail/api/internal/model"
	"github.com/altnovatrail/api/internal/packages/packagestest"
	"github.com/altnovatrail/api/internal/store/storetest"
)

// BenchmarkTheHistory is the history of a large synthetic journal: 10,000
// pieces of evidence of three modules over twelve weeks, eleven of them past —
// replayed every week from the journal, cold, and from the cache of the
// history, alone and with the start of the window of the indicators replayed
// beside it. Run it by: go test -run '^$' -bench TheHistory -benchmem ./internal/model
func BenchmarkTheHistory(b *testing.B) {
	built(b)
	// Two more modules: the module choices under IDs of the same length, so
	// that its evidence names them by a change of its bytes alone.
	others := []string{"example/choicea", "example/choiceb"}
	entries := []packagestest.Entry{{Pkg: current, Release: "v0.2.0"}}
	for _, id := range others {
		entries = append(entries, packagestest.Entry{Pkg: packagestest.OwnEdited(b, "choices", "1.0.0",
			packagestest.As(id, "[under_13, from_consent_to_18, adult]")), Release: "v0.2.0"})
	}
	set := packagestest.Set(b, entries...)
	m, err := model.New(set, version)
	if err != nil {
		b.Fatal(err)
	}
	pool := storetest.DB(b)
	l := newLearner(b, pool, 3)
	now := time.Now().UTC().Truncate(time.Second)
	start := now.AddDate(0, 0, -84)
	var templates []learnermodel.Evidence
	for _, task := range []string{"pick", "pairs", "apples"} {
		l.attempt(b, closed{pkg: current, task: task, reason: "correct", at: start, answers: right(task)})
	}
	l.settle(b, m)
	journal, _ := l.journal(b)
	for _, e := range journal {
		templates = append(templates, e)
	}
	const pieces = 10000
	rows := make([][]any, 0, pieces)
	for i := range pieces {
		e := templates[i%len(templates)]
		e.PracticeTime = start.Add(time.Duration(i) * now.Sub(start) / pieces).Unix()
		data, err := learnermodel.EncodeEvidence(e)
		if err != nil {
			b.Fatal(err)
		}
		module := "example/choices"
		if k := i % 3; k > 0 {
			module = others[k-1]
			data = bytes.ReplaceAll(data, []byte("example/choices"), []byte(module))
		}
		// A row of no attempt: what the fold reads of it is its evidence alone.
		rows = append(rows, []any{l.profile, int64(len(journal) + 1 + i), uuid.NewString(), module, string(current.Digest), data})
	}
	if _, err := pool.CopyFrom(b.Context(), pgx.Identifier{"evidence"},
		[]string{"profile_id", "seq", "correction_id", "module_id", "package_digest", "evidence"}, pgx.CopyFromRows(rows)); err != nil {
		b.Fatal(err)
	}
	l.settle(b, m)
	var ends []time.Time
	for week := 11; week >= 1; week-- {
		ends = append(ends, now.AddDate(0, 0, -7*week))
	}

	history := func(at []time.Time, moments ...time.Time) model.History {
		var h model.History
		if err := pgx.BeginTxFunc(b.Context(), pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly},
			func(tx pgx.Tx) error {
				var err error
				h, err = m.History(b.Context(), tx, l.profile, at, moments...)
				return err
			}); err != nil {
			b.Fatal(err)
		}
		return h
	}
	b.Run("cold", func(b *testing.B) {
		i := 0
		for b.Loop() {
			// Other ends each time: the cache is never the request's.
			i++
			shifted := make([]time.Time, len(ends))
			for j, end := range ends {
				shifted[j] = end.Add(-time.Duration(i) * time.Second)
			}
			if h := history(shifted); !h.Keeps() {
				b.Fatal("the cold history did not replay")
			}
		}
	})
	cold := history(ends)
	read, err := m.Read(cold.Weeks[10], ends[10], append([]string{"example/choices"}, others...))
	if err != nil {
		b.Fatal(err)
	}
	for _, module := range read.Modules {
		n := int64(0)
		for _, skill := range module.Skills {
			n += skill.EvidenceCount
		}
		if n < pieces/4 {
			b.Fatalf("the last past week has %d pieces of evidence of %s, want about a third of the journal", n, module.Module)
		}
	}
	l.keep(b, m, cold)
	b.Run("cached", func(b *testing.B) {
		for b.Loop() {
			if h := history(ends); h.Keeps() {
				b.Fatal("the cached history replayed")
			}
		}
	})
	// The indicators: the weeks from the cache, and the start of their window
	// replayed from the log read whole.
	windowStart := now.AddDate(0, 0, -27)
	b.Run("cached with the window", func(b *testing.B) {
		for b.Loop() {
			if h := history(ends, windowStart); h.Keeps() || len(h.At) != 1 {
				b.Fatal("the cached history replayed, or not the window")
			}
		}
	})
}
