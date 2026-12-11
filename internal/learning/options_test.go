package learning_test

import (
	"slices"
	"testing"

	"connectrpc.com/connect/v2"
	v1 "github.com/altnovatrail/spec/contracts/novatrail/api/v1"
	observationv1 "github.com/altnovatrail/spec/contracts/novatrail/observation/v1"
	"github.com/altnovatrail/tutor"
	"github.com/google/uuid"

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
		"pick":   {"three and four", "five"},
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
	if res.GetWrongAnswers() != 1 || slot.GetVerdict() != "not_yet" || slot.GetValue() != "3" || res.GetSolved() != nil {
		t.Errorf("a wrong option = %v, want not_yet on 3 and one wrong answer", res)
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
		res.GetItems()[0].GetAnswerSlots()[0].GetValue() != "7" {
		t.Fatalf("the key = %v (%v), want the task solved", res, err)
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

// A slot bound choice keeps its taps as they were.
func TestAnOptionOfASlotBoundChoiceIsTappedAsBefore(t *testing.T) {
	t.Parallel()

	w := newReadingWorld(t, &readers{})
	l := w.learner(t)
	a := w.begin(t, l, l.adult, "pick").GetAttemptId()
	if res, err := w.submit(l, l.adult, a, tap(1, 1, "five")); err != nil || res.GetWrongAnswers() != 1 {
		t.Errorf("a wrong option = %v (%v), want a wrong answer", res, err)
	}
	res, err := w.submit(l, l.adult, a, tap(1, 1, "three and four"))
	if err != nil || res.GetSolved() == nil {
		t.Errorf("the key = %v (%v), want the task solved", res, err)
	}
}
