package learning_test

import (
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	v1 "github.com/altnovatrail/spec/contracts/novatrail/api/v1"
	"github.com/altnovatrail/tutor"
	"github.com/google/uuid"

	"github.com/altnovatrail/api/internal/store"
)

// A call of AI on an own key that its provider refused is a check of the key:
// ten in an hour leave no room for the next, which does not go, as an outcome or
// as a refusal, with when it may; a call that ends otherwise counts none.
func TestTheCallsOnARefusedKeyAreChecksOfIt(t *testing.T) {
	t.Parallel()

	ts, rs := &tellers{}, &readers{}
	w := newQuotaWorld(t, ts, rs)
	l := w.learner(t)
	start := time.Now().UTC().Truncate(time.Microsecond)
	w.clock.set(start)
	own := &v1.OwnKey{Provider: "anthropic", Key: "sk-synthetic"}
	a := w.begin(t, l, l.adult, "apples").GetAttemptId()
	png := crop(t)
	read := func() *v1.Outcome {
		t.Helper()
		res, err := w.attempts.SubmitWork(l.ctx, &v1.SubmitWorkRequest{ProfileId: l.adult, AttemptId: a,
			IdempotencyKey: uuid.NewString(), Work: sheet(png), OwnKey: own})
		if err != nil {
			t.Fatal(err)
		}
		return res.GetOutcome()
	}
	rs.give(tutor.SheetRead{Outcome: tutor.Outcome{Kind: tutor.Failed}})
	for i := range store.MaxKeyChecks + 1 {
		if o := read(); o.GetCause() != v1.Cause_CAUSE_AI_FAILURE {
			t.Fatalf("call %d that failed = %v, want an AI failure: it is no check of the key", i+1, o)
		}
	}
	rs.give(tutor.SheetRead{Outcome: tutor.Outcome{Kind: tutor.KeyRefused}})
	for i := range store.MaxKeyChecks {
		if o := read(); o.GetCause() != v1.Cause_CAUSE_KEY_REFUSED {
			t.Fatalf("refused call %d = %v, want the key refused", i+1, o)
		}
	}
	calls, opens := rs.count(), start.Add(store.KeyCheckWindow)
	if o := read(); o.GetCause() != v1.Cause_CAUSE_KEY_CHECKS_EXHAUSTED || !o.GetNextKeyCheck().AsTime().Equal(opens) || rs.count() != calls {
		t.Errorf("the call past the checks = %v, %d calls more; want them exhausted until %v, and no call", o, rs.count()-calls, opens)
	}

	b := w.begin(t, l, l.adult, "pairs").GetAttemptId()
	w.wrongs(t, l, l.adult, b, []*v1.TappedChoice{tap(1, 1, "12"), tap(2, 1, "30")})
	wrong := int32(1)
	_, err := w.attempts.ExplainDifferently(l.ctx, &v1.ExplainDifferentlyRequest{ProfileId: l.adult, AttemptId: b,
		IdempotencyKey: uuid.NewString(), WrongAnswers: &wrong, OwnKey: own})
	r := refusedAs(t, err, connect.CodeResourceExhausted, v1.Cause_CAUSE_KEY_CHECKS_EXHAUSTED)
	if !r.GetNextKeyCheck().AsTime().Equal(opens) || ts.count() != 0 {
		t.Errorf("explain differently past the checks = %v, %d calls; want the time the next opens, and no call", r, ts.count())
	}

	w.clock.set(opens)
	ts.say("Which of the two numbers has more tens?", nil)
	if res, err := w.attempts.GetRungWords(l.ctx, &v1.GetRungWordsRequest{ProfileId: l.adult, AttemptId: b, IdempotencyKey: uuid.NewString(),
		WrongAnswers: &wrong, OwnKey: own}); err != nil || res.GetOutcome() != nil || ts.count() != 1 {
		t.Errorf("the words an hour later = %v (%v), want the model's", res, err)
	}
}

// Where the own key closed the call, the fallback text stands in and the attempt
// keeps none of it: a repeat gives that text, a new request calls AI again, of a
// rung "More hint" raised too, and "explain differently" leaves the learner the
// words they read and the right.
func TestAnOwnKeyClosedKeepsNoFallbackText(t *testing.T) {
	t.Parallel()

	ts := &tellers{}
	w := newQuotaWorld(t, ts, &readers{})
	l := w.learner(t)
	own := &v1.OwnKey{Provider: "anthropic", Key: "sk-synthetic"}
	wrong := int32(1)
	for _, tc := range []struct {
		kind  tutor.Kind
		cause v1.Cause
	}{{tutor.LimitReached, v1.Cause_CAUSE_LIMIT_REACHED}, {tutor.KeyRefused, v1.Cause_CAUSE_KEY_REFUSED}} {
		closed := tutor.WordsAnswer{Outcome: tutor.Outcome{Kind: tc.kind}}
		a := w.begin(t, l, l.adult, "pairs").GetAttemptId()
		w.wrongs(t, l, l.adult, a, []*v1.TappedChoice{tap(1, 1, "12"), tap(2, 1, "30")})
		words := func(key string) *v1.GetRungWordsResponse {
			t.Helper()
			res, err := w.attempts.GetRungWords(l.ctx, &v1.GetRungWordsRequest{ProfileId: l.adult, AttemptId: a, IdempotencyKey: key,
				WrongAnswers: &wrong, OwnKey: own})
			if err != nil {
				t.Fatal(err)
			}
			return res
		}
		explain := func() *v1.ExplainDifferentlyResponse {
			t.Helper()
			res, err := w.attempts.ExplainDifferently(l.ctx, &v1.ExplainDifferentlyRequest{ProfileId: l.adult, AttemptId: a,
				IdempotencyKey: uuid.NewString(), WrongAnswers: &wrong, OwnKey: own})
			if err != nil {
				t.Fatal(err)
			}
			return res
		}

		ts.give(closed)
		key := uuid.NewString()
		if res := words(key); res.GetWords() != trapText || res.GetOutcome().GetCause() != tc.cause {
			t.Errorf("the words = %v, want the fallback text with %v", res, tc.cause)
		}
		calls := ts.count()
		if res := words(key); res.GetWords() != trapText || res.GetOutcome().GetCause() != tc.cause || ts.count() != calls {
			t.Errorf("the repeat = %v, %d calls more; want the same and no call", res, ts.count()-calls)
		}
		ts.say("Which of the two numbers has more tens?", nil)
		if res := words(uuid.NewString()); res.GetWords() != "Which of the two numbers has more tens?" || res.GetRepeated() || res.GetOutcome() != nil {
			t.Errorf("the words asked again = %v, want the model's", res)
		}

		ts.give(closed)
		if res := explain(); res.GetWords() != "Which of the two numbers has more tens?" || res.GetOutcome().GetCause() != tc.cause {
			t.Errorf("explain differently = %v, want the words read already with %v", res, tc.cause)
		}
		ts.say("How many tens are there in each number?", nil)
		if res := explain(); res.GetWords() != "How many tens are there in each number?" || res.GetOutcome() != nil {
			t.Errorf("explain differently asked again = %v, want the model's words: the right stayed", res)
		}

		ts.give(closed)
		raised, err := w.attempts.RaiseRung(l.ctx, &v1.RaiseRungRequest{ProfileId: l.adult, AttemptId: a, IdempotencyKey: uuid.NewString(),
			Rung: 1, OwnKey: own})
		if err != nil || raised.GetRung() != 2 || raised.GetWords() == "" || raised.GetOutcome().GetCause() != tc.cause {
			t.Fatalf("More hint = %v (%v), want rung 2 with a fallback text and %v", raised, err, tc.cause)
		}
		ts.say("What does the task ask you to compare?", nil)
		if res := words(uuid.NewString()); res.GetRung() != 2 || res.GetWords() != "What does the task ask you to compare?" || res.GetRepeated() {
			t.Errorf("the words of the rung raised, asked again = %v, want the model's of rung 2", res)
		}
	}
}
