package learning_test

import (
	"slices"
	"testing"

	"connectrpc.com/connect/v2"
	learnermodel "github.com/altnovatrail/learner-model"
	v1 "github.com/altnovatrail/spec/contracts/novatrail/api/v1"
	observationv1 "github.com/altnovatrail/spec/contracts/novatrail/observation/v1"
	"github.com/altnovatrail/tutor"
	"github.com/google/uuid"
	"google.golang.org/protobuf/proto"

	"github.com/altnovatrail/api/internal/config"
	"github.com/altnovatrail/api/internal/learning"
)

// An attempt gives the options of its answer at its beginning and every time it
// is read again, in the same order: the key and the trap values the module
// writes, none added, and the options of a slot bound choice.
func TestAnAttemptGivesTheOptionsOfItsAnswer(t *testing.T) {
	t.Parallel()

	w := worldOf(t, gate(t, adultFacts, config.RungAuthor), []learning.Option{learning.WithAdmits(func(tutor.Call) bool { return true })})
	l := w.learner(t)
	for task, want := range map[string][]string{
		"apples": {"7", "3", "34"},
		"pick":   {"three and four", "five", "six"},
	} {
		start := w.begin(t, l, l.adult, task)
		got := start.GetAnswerOptions()
		if !slices.Equal(slices.Sorted(slices.Values(got)), slices.Sorted(slices.Values(want))) {
			t.Errorf("%s: answer options = %q, want %q in some order", task, got, want)
		}
		open, err := w.learning.GetOpenAttempt(l.ctx, &v1.GetOpenAttemptRequest{ProfileId: l.adult, AttemptId: start.GetAttemptId()})
		if err != nil || !slices.Equal(open.GetAttempt().GetStart().GetAnswerOptions(), got) {
			t.Errorf("%s: read again = %q (%v), want %q", task, open.GetAttempt().GetStart().GetAnswerOptions(), err, got)
		}
	}
}

// An option tapped on a task whose slot AI reads is judged by the key, with no
// work and no reading: a wrong one is a wrong answer, whose rung's words take
// the strokes on the sheet under "Show where" alone, for the line marker under
// the mistake behind the tap, and none under "Questions only"; the key solves
// the task, whose words after it take no work
// either. A tap that is none of the options, beside the work, twice or on
// another slot is malformed.
func TestAnOptionTappedIsJudgedByTheKey(t *testing.T) {
	t.Parallel()

	ts, rs := &tellers{}, &readers{}
	w := newWordsWorld(t, ts, rs)
	l := w.learner(t)
	a := w.begin(t, l, l.adult, "apples").GetAttemptId()
	for name, req := range map[string]*v1.SubmitWorkRequest{
		"none of the options": {TappedChoices: []*v1.TappedChoice{tap(1, 1, "9")}},
		"beside the work":     {TappedChoices: []*v1.TappedChoice{tap(1, 1, "7")}, Work: sheet(crop(t))},
		"twice":               {TappedChoices: []*v1.TappedChoice{tap(1, 1, "3"), tap(1, 1, "7")}},
		"another slot":        {TappedChoices: []*v1.TappedChoice{tap(1, 2, "7")}},
	} {
		req.ProfileId, req.AttemptId, req.IdempotencyKey = l.adult, a, uuid.NewString()
		_, err := w.attempts.SubmitWork(l.ctx, req)
		if connect.CodeOf(err) != connect.CodeInvalidArgument {
			t.Errorf("%s: %v, want invalid_argument", name, err)
		}
	}

	res, err := w.submit(l, l.adult, a, tap(1, 1, "3"))
	if err != nil {
		t.Fatal(err)
	}
	slot := res.GetItems()[0].GetAnswerSlots()[0]
	if res.GetWrongAnswers() != 1 || slot.GetVerdict() != "not_yet" || slot.GetValue() != "3" || res.GetSolved() != nil ||
		res.GetClosed() != v1.CloseReason_CLOSE_REASON_UNSPECIFIED || res.GetLastAnswer().GetRemovedOption() != "3" {
		t.Errorf("a wrong option = %v, want not_yet on 3, one wrong answer and the last answer", res)
	}
	var observed bool
	if err := w.pool.QueryRow(t.Context(), `SELECT observation IS NOT NULL FROM submissions WHERE attempt_id = $1`, a).
		Scan(&observed); err != nil || observed {
		t.Errorf("the submission keeps an observation: %v (%v)", observed, err)
	}

	box := &observationv1.CropBox{Ymin: 5, Xmin: 6, Ymax: 7, Xmax: 8}
	ts.say("Which number did you start from?", box)
	one := int32(1)
	png := crop(t)
	withWork := func() (*v1.GetRungWordsResponse, error) {
		return w.attempts.GetRungWords(l.ctx, &v1.GetRungWordsRequest{ProfileId: l.adult, AttemptId: a,
			IdempotencyKey: uuid.NewString(), WrongAnswers: &one, Work: sheet(png)})
	}
	w.exec(t, `UPDATE profiles SET hint_mode = 'questions_only' WHERE id = $1`, l.adult)
	_, err = withWork()
	refusedAs(t, err, connect.CodeInvalidArgument, v1.Cause_CAUSE_UNSPECIFIED)
	w.exec(t, `UPDATE profiles SET hint_mode = 'show_where' WHERE id = $1`, l.adult)
	words, err := withWork()
	if err != nil || words.GetWords() != "Which number did you start from?" || !lineMarked(words.GetMarks(), box) {
		t.Fatalf("the words of the rung with the strokes = %v (%v), want the line marker", words, err)
	}
	if asked := ts.last(); string(asked.Crop) != string(png) || asked.Found != "first-seen" || asked.Key != "7" {
		t.Errorf("the call = %+v, want the crop, the trap found and the key", asked)
	}
	if again, err := w.rungWords(l, l.adult, a, 1); err != nil || again.GetWords() != words.GetWords() || !again.GetRepeated() {
		t.Errorf("the words again with no work = %v (%v), want them kept", again, err)
	}

	res, err = w.submit(l, l.adult, a, tap(1, 1, "7"))
	if err != nil || res.GetSolved() == nil || res.GetWrongAnswers() != 1 ||
		res.GetItems()[0].GetAnswerSlots()[0].GetValue() != "7" || res.GetClosed() != v1.CloseReason_CLOSE_REASON_CORRECT {
		t.Fatalf("the key = %v (%v), want the task solved, closed correct", res, err)
	}
	if rs.count() != 0 {
		t.Errorf("AI read %d times, want none", rs.count())
	}
	_, err = w.attempts.GetCorrectAnswerWords(l.ctx, &v1.GetCorrectAnswerWordsRequest{ProfileId: l.adult, AttemptId: a,
		IdempotencyKey: uuid.NewString(), Work: sheet(crop(t))})
	refusedAs(t, err, connect.CodeInvalidArgument, v1.Cause_CAUSE_UNSPECIFIED)
	if _, err := w.attempts.GetCorrectAnswerWords(l.ctx, &v1.GetCorrectAnswerWordsRequest{ProfileId: l.adult, AttemptId: a,
		IdempotencyKey: uuid.NewString()}); err != nil {
		t.Errorf("the words after the key with no work: %v", err)
	}
}

// A slot bound choice of two options keeps its taps: the key solves the task,
// and a wrong option, which would leave the key alone, uses the answers up at
// once, with no key and no last answer; the attempt takes no more.
func TestAChoiceOfTwoIsUsedUpByItsFirstWrongOption(t *testing.T) {
	t.Parallel()

	w := newReadingWorld(t, &readers{})
	l := w.learner(t)
	a := w.begin(t, l, l.adult, "grown-ups").GetAttemptId()
	res, err := w.submit(l, l.adult, a, tap(1, 1, "ten"))
	if err != nil || res.GetWrongAnswers() != 1 || res.GetSolved() != nil || res.GetLastAnswer() != nil ||
		res.GetClosed() != v1.CloseReason_CLOSE_REASON_ANSWERS_USED_UP {
		t.Fatalf("a wrong option = %v (%v), want a wrong answer that uses the answers up", res, err)
	}
	if got := w.closeOf(t, a); got != "answers_used_up" {
		t.Errorf("the attempt closed %q, want answers_used_up", got)
	}
	_, err = w.submit(l, l.adult, a, tap(1, 1, "a dozen"))
	if r := refusedAs(t, err, connect.CodeFailedPrecondition, v1.Cause_CAUSE_ATTEMPT_CLOSED); r.GetCloseReason() != v1.CloseReason_CLOSE_REASON_ANSWERS_USED_UP {
		t.Errorf("the key after = %v, want the attempt closed with its answers used up", r)
	}
	b := w.begin(t, l, l.adult, "grown-ups").GetAttemptId()
	if res, err := w.submit(l, l.adult, b, tap(1, 1, "a dozen")); err != nil || res.GetSolved() == nil ||
		res.GetClosed() != v1.CloseReason_CLOSE_REASON_CORRECT {
		t.Errorf("the key = %v (%v), want the task solved", res, err)
	}
}

// The first wrong option tapped gives the last answer: the options left, the
// same at every read and in the open attempt, and the one taken out, which a
// tap takes no more. A wrong last answer closes the attempt with its answers
// used up — no key, what comes next beside it, a repeat the same —, its
// evidence a failure; the rung's words are refused then.
func TestAWrongLastAnswerUsesTheAnswersUp(t *testing.T) {
	t.Parallel()

	w := newReadingWorld(t, &readers{})
	l := w.learner(t)
	a := w.begin(t, l, l.adult, "apples").GetAttemptId()
	first := &v1.SubmitWorkRequest{ProfileId: l.adult, AttemptId: a, IdempotencyKey: uuid.NewString(),
		TappedChoices: []*v1.TappedChoice{tap(1, 1, "3")}}
	wrong := twice(t, func() (*v1.SubmitWorkResponse, error) { return w.attempts.SubmitWork(l.ctx, first) })
	last := wrong[0].GetLastAnswer()
	if !slices.Equal(slices.Sorted(slices.Values(last.GetAnswerOptions())), []string{"34", "7"}) || last.GetRemovedOption() != "3" {
		t.Fatalf("the last answer = %v, want 7 and 34 left and 3 taken out", last)
	}
	if !proto.Equal(wrong[1].GetLastAnswer(), last) {
		t.Errorf("the repeat's last answer = %v, want %v", wrong[1].GetLastAnswer(), last)
	}
	open, err := w.learning.GetOpenAttempt(l.ctx, &v1.GetOpenAttemptRequest{ProfileId: l.adult, AttemptId: a})
	if err != nil || !proto.Equal(open.GetAttempt().GetLastAnswer(), last) {
		t.Errorf("the open attempt's last answer = %v (%v), want %v", open.GetAttempt().GetLastAnswer(), err, last)
	}
	for _, value := range []string{"3", "9"} {
		_, err := w.submit(l, l.adult, a, tap(1, 1, value))
		refusedAs(t, err, connect.CodeInvalidArgument, v1.Cause_CAUSE_UNSPECIFIED)
	}

	end := &v1.SubmitWorkRequest{ProfileId: l.adult, AttemptId: a, IdempotencyKey: uuid.NewString(),
		TappedChoices: []*v1.TappedChoice{tap(1, 1, "34")}}
	used := twice(t, func() (*v1.SubmitWorkResponse, error) { return w.attempts.SubmitWork(l.ctx, end) })
	for i, res := range used {
		if res.GetClosed() != v1.CloseReason_CLOSE_REASON_ANSWERS_USED_UP || res.GetSolved() != nil || res.GetWrongAnswers() != 2 ||
			res.GetLastAnswer() != nil || res.GetNext() == nil {
			t.Errorf("answer %d of the wrong last answer = %v, want the answers used up, no key, and what comes next", i, res)
		}
	}
	if !proto.Equal(used[0].GetNext(), used[1].GetNext()) {
		t.Errorf("the repeat's next = %v, want %v", used[1].GetNext(), used[0].GetNext())
	}
	if got := w.closeOf(t, a); got != "answers_used_up" {
		t.Errorf("the attempt closed %q, want answers_used_up", got)
	}
	_, err = w.rungWords(l, l.adult, a, 2)
	refusedAs(t, err, connect.CodeFailedPrecondition, v1.Cause_CAUSE_ATTEMPT_CLOSED)
	var written []byte
	if err := w.pool.QueryRow(t.Context(), `SELECT evidence FROM evidence WHERE attempt_id = $1`, a).Scan(&written); err != nil {
		t.Fatal(err)
	}
	if e, err := learnermodel.DecodeEvidence(written); err != nil || e.Outcome.Kind != learnermodel.OutcomeAnswersUsedUp {
		t.Errorf("the evidence = %+v (%v), want the outcome answers used up", e.Outcome, err)
	}
}

// The last answer is a tap or a Check: a Check read wrong on it uses the answers
// up; one read right solves the task. Wrong answers written before the first
// wrong option tapped go by the ladder and give no last answer.
func TestALastAnswerByACheck(t *testing.T) {
	t.Parallel()

	rs := &readers{}
	w := newReadingWorld(t, rs)
	l := w.learner(t)
	check := func(a string) (*v1.SubmitWorkResponse, error) {
		return w.attempts.SubmitWork(l.ctx, &v1.SubmitWorkRequest{ProfileId: l.adult, AttemptId: a,
			IdempotencyKey: uuid.NewString(), Work: sheet(crop(t))})
	}
	a := w.begin(t, l, l.adult, "apples").GetAttemptId()
	rs.give(answered(read("6"), read("6")))
	if res, err := check(a); err != nil || res.GetWrongAnswers() != 1 || res.GetLastAnswer() != nil || res.GetClosed() != v1.CloseReason_CLOSE_REASON_UNSPECIFIED {
		t.Fatalf("a wrong Check before any tap = %v (%v), want a wrong answer and no last answer", res, err)
	}
	if res, err := w.submit(l, l.adult, a, tap(1, 1, "34")); err != nil || res.GetWrongAnswers() != 2 || res.GetLastAnswer().GetRemovedOption() != "34" {
		t.Fatalf("a wrong option after it = %v (%v), want the last answer", res, err)
	}
	if res, err := check(a); err != nil || res.GetClosed() != v1.CloseReason_CLOSE_REASON_ANSWERS_USED_UP || res.GetSolved() != nil {
		t.Errorf("a wrong Check on the last answer = %v (%v), want the answers used up", res, err)
	}

	b := w.begin(t, l, l.adult, "apples").GetAttemptId()
	if res, err := w.submit(l, l.adult, b, tap(1, 1, "3")); err != nil || res.GetLastAnswer() == nil {
		t.Fatalf("a wrong option = %v (%v), want the last answer", res, err)
	}
	rs.give(answered(read("7"), read("7")))
	if res, err := check(b); err != nil || res.GetSolved() == nil || res.GetClosed() != v1.CloseReason_CLOSE_REASON_CORRECT {
		t.Errorf("a right Check on the last answer = %v (%v), want the task solved", res, err)
	}
}
