package learning_test

import (
	"fmt"
	"os"
	"testing"
	"time"

	learnermodel "github.com/altnovatrail/learner-model"
	v1 "github.com/altnovatrail/spec/contracts/novatrail/api/v1"
	"github.com/google/uuid"
)

// largeLog is how many attempts the measurement of the profile reads.
const largeLog = 1000

// The profile of abilities on a large synthetic log: 1,000 attempts of the
// module choices with two areas, their evidence in the journal and the cache
// of the state over all of it, spread over 60 days of a profile created 90
// days back, so that the start of the window replays some 28 days less of it.
// It prints the time of GetAbilityProfile through the server, by
// testing.Benchmark, three times, and three times again with the profile
// created inside the window, which replays nothing. ci-test runs with no setting and skips it:
// the log takes its time to write. Run it by:
// API_MEASURE_PROFILE=1 go test -run TheAbilityProfileOnALargeLog -v ./internal/learning
func TestTheAbilityProfileOnALargeLog(t *testing.T) {
	if os.Getenv("API_MEASURE_PROFILE") == "" {
		t.Skip("API_MEASURE_PROFILE asks for no measurement")
	}
	w := areasWorld(t)
	l := w.learner(t)
	now := time.Now().UTC().Truncate(time.Second)
	w.exec(t, `UPDATE profiles SET created_at = $2 WHERE id = $1`, l.child, now.AddDate(0, 0, -90))
	// The templates: a comparison right at once, a sum after the trap's wrong
	// answer and one right at once.
	templates := []string{w.solve(t, l, l.child, "five"), w.solve(t, l, l.child)}
	w.compare(t, l, l.child)
	templates = append(templates, w.id(t, `SELECT id::text FROM attempts WHERE profile_id = $1 AND task_id = 'greater'`, l.child))
	var seq int64
	if err := w.pool.QueryRow(t.Context(), `SELECT max(seq) FROM evidence WHERE profile_id = $1`, l.child).Scan(&seq); err != nil {
		t.Fatal(err)
	}
	// The columns an insert may name: a generated one it may not.
	var columns, values string
	if err := w.pool.QueryRow(t.Context(), `SELECT string_agg(column_name, ', ' ORDER BY ordinal_position),
			string_agg('r.' || column_name, ', ' ORDER BY ordinal_position)
		FROM information_schema.columns WHERE table_name = 'attempts' AND is_generated = 'NEVER'`).Scan(&columns, &values); err != nil {
		t.Fatal(err)
	}
	start := now.AddDate(0, 0, -60)
	for i := range largeLog - len(templates) - 1 {
		from := templates[i%len(templates)]
		at := start.Add(time.Duration(i) * now.Add(-time.Hour).Sub(start) / largeLog)
		id := uuid.NewString()
		w.exec(t, `WITH c AS (INSERT INTO engine_choices (profile_id, kind, module_id, task_id)
				SELECT profile_id, 'task', module_id, task_id FROM attempts WHERE id = $1 RETURNING id)
			INSERT INTO attempts (`+columns+`) SELECT `+values+`
			FROM attempts a, c, jsonb_populate_record(NULL::attempts, to_jsonb(a) || jsonb_build_object('id', $2::uuid, 'choice_id', c.id,
				'started_at', $3::timestamptz, 'last_action_at', $3::timestamptz + interval '1 minute',
				'closed_at', $3::timestamptz + interval '1 minute')) r WHERE a.id = $1`, from, id, at)
		var data []byte
		if err := w.pool.QueryRow(t.Context(), `SELECT evidence FROM evidence WHERE attempt_id = $1`, from).Scan(&data); err != nil {
			t.Fatal(err)
		}
		e, err := learnermodel.DecodeEvidence(data)
		if err != nil {
			t.Fatal(err)
		}
		e.PracticeTime = at.Add(time.Minute).Unix()
		if data, err = learnermodel.EncodeEvidence(e); err != nil {
			t.Fatal(err)
		}
		seq++
		w.exec(t, `INSERT INTO evidence (profile_id, seq, attempt_id, package_digest, module_id, evidence)
			SELECT profile_id, $2, $3, package_digest, module_id, $4 FROM evidence WHERE attempt_id = $1`, from, seq, id, data)
	}
	// The last answer settles the journal into the cache of the state.
	w.compare(t, l, l.child)
	got := w.abilitiesOf(t, l, l.child)
	tasks := got["logic "+module].GetTaskCount() + got["numbers "+module].GetTaskCount()
	if tasks != largeLog || got["logic "+module].WindowStartLevel == nil {
		t.Fatalf("the profile = %v, want %d tasks and a level at the window's start", got, largeLog)
	}
	measure := func(what string) {
		for range 3 {
			r := testing.Benchmark(func(b *testing.B) {
				b.ReportAllocs()
				for b.Loop() {
					if _, err := w.abilityProfile(l, l.child, v1.Action_ACTION_LEARNING, "UTC"); err != nil {
						b.Fatal(err)
					}
				}
			})
			fmt.Printf("GetAbilityProfile of %d attempts, %s: %v %v\n", largeLog, what, r, r.MemString())
		}
	}
	measure("the window's start replayed")
	// A profile created inside the window replays nothing.
	w.exec(t, `UPDATE profiles SET created_at = $2 WHERE id = $1`, l.child, now.AddDate(0, 0, -2))
	measure("no window's start")
}
