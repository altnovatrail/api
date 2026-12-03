package store_test

import (
	"reflect"
	"testing"
	"time"

	"github.com/altnovatrail/api/internal/store"
)

// The practice is the attempts of tasks of modules begun in the period, open or
// closed, in the order they began: those that give evidence, but for one closed
// "unchecked", count for the answers, those closed correct with no wrong
// answer are so, and a wrong answer, a technique or the leading question on
// request is help. An attempt from paper is none of them.
func TestThePracticeIsTheAttemptsOfModulesBegunInThePeriod(t *testing.T) {
	t.Parallel()

	e := newE3(t)
	from := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	at := func(minutes int) time.Time { return from.Add(time.Duration(minutes) * time.Minute) }
	var first string
	for i, a := range []struct {
		started           time.Time
		reason            any
		wrong             int
		techniques, grown any
		leading           any
	}{
		{at(-1), "correct", 0, nil, nil, nil},         // before the period
		{at(0), "correct", 0, nil, nil, nil},          // the first try
		{at(1), "correct", 0, at(1), nil, nil},        // a technique on request
		{at(2), "left", 0, nil, nil, nil},             // no evidence
		{at(3), "left", 1, nil, nil, nil},             // a wrong answer
		{at(4), "unchecked", 0, nil, nil, nil},        // no outcome of the learner's
		{at(5), "correct", 0, nil, at(5), nil},        // grown-up mode
		{at(6), "solution_shown", 0, nil, nil, at(6)}, // the leading question on request
		{at(7), nil, 0, nil, nil, nil},                // open
		{at(60), "correct", 0, nil, nil, nil},         // after the period
	} {
		var closed any
		if a.reason != nil {
			closed = a.started.Add(time.Minute)
		}
		id, err := e.attempt(t, `choice_id, started_at, last_action_at, close_reason, closed_at, wrong_answers,
			requested_techniques_at, grown_up_at, leading_question_at`, e.choice(t, "task"), a.started, a.started.Add(time.Minute),
			a.reason, closed, a.wrong, a.techniques, a.grown, a.leading)
		if err != nil {
			t.Fatal(err)
		}
		if i == 1 {
			first = id
		}
	}
	if _, err := e.pool.Exec(t.Context(), `INSERT INTO evidence (profile_id, seq, attempt_id, module_id, package_digest, evidence)
		VALUES ($1, 1, $2, 'example/m', $3, '\x00')`, e.profileID, first, digest); err != nil {
		t.Fatal(err)
	}
	if _, err := e.pool.Exec(t.Context(), `INSERT INTO attempts (profile_id, kind, paper_page, started_at, last_action_at)
		VALUES ($1, 'paper', 'page', $2, $2)`, e.profileID, at(8)); err != nil {
		t.Fatal(err)
	}
	got, err := store.PracticeOf(t.Context(), e.pool, e.profileID, from, at(60))
	if err != nil {
		t.Fatal(err)
	}
	type counted struct{ answered, journaled, firstTry, hinted bool }
	want := []counted{{true, true, true, false}, {true, false, true, true}, {false, false, false, false}, {true, false, false, true},
		{false, false, false, false}, {false, false, true, false}, {true, false, false, true}, {false, false, false, false}}
	var have []counted
	for i, p := range got {
		have = append(have, counted{p.Answered, p.Journaled, p.FirstTry, p.Hinted})
		if !p.StartedAt.Equal(at(i)) || !p.LastActionAt.Equal(at(i+1)) || p.PackageDigest != digest {
			t.Errorf("attempt %d began %v, last acted %v, on %s", i, p.StartedAt, p.LastActionAt, p.PackageDigest)
		}
	}
	if !reflect.DeepEqual(have, want) {
		t.Errorf("the practice = %v, want %v", have, want)
	}
}
