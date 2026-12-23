package learning_test

import (
	"testing"

	"connectrpc.com/connect/v2"
	v1 "github.com/altnovatrail/spec/contracts/novatrail/api/v1"
	observationv1 "github.com/altnovatrail/spec/contracts/novatrail/observation/v1"
	"github.com/altnovatrail/tutor"
	"github.com/google/uuid"
	"google.golang.org/protobuf/proto"

	"github.com/altnovatrail/api/internal/config"
	"github.com/altnovatrail/api/internal/learning"
)

// raise asks "More hint" on the attempt for the rung the learner reads, under
// key, with the work when one is given.
func (w *world) raise(l learner, profile, attempt string, rung int32, work *v1.Work, key string) (*v1.RaiseRungResponse, error) {
	return w.attempts.RaiseRung(l.ctx, &v1.RaiseRungRequest{ProfileId: profile, AttemptId: attempt, IdempotencyKey: key,
		Rung: rung, Work: work})
}

// raised is how many rungs "More hint" raised on the attempt, as it keeps them.
func (w *world) raised(t *testing.T, attempt string) int {
	t.Helper()
	var n int
	if err := w.pool.QueryRow(t.Context(), `SELECT rungs_raised FROM attempts WHERE id = $1`, attempt).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// lineMarked says whether marks are the one line marker under box.
func lineMarked(marks []*v1.Mark, box *observationv1.CropBox) bool {
	return len(marks) == 1 && marks[0].GetKind() == v1.MarkKind_MARK_KIND_LINE_MARKER && proto.Equal(marks[0].GetCropBox(), box)
}

// "More hint" on a task of a module raises the attempt's rung by one with no
// wrong answer, by one call of the words with the work sent again, and with the
// line marker under the box the model gave while the hint mode is "Show where"
// alone. A rung that is not the attempt's is "not current" with the attempt's
// rung, a repeat gets the words kept with no call and no mark, and "Hint" and
// "explain differently" read the raised rung. The rung stops at the last:
// "More hint" there, and a wrong answer after it, get "no more words".
func TestMoreHintRaisesTheRungOfATaskOfAModule(t *testing.T) {
	t.Parallel()

	ts, rs := &tellers{}, &readers{}
	w := newWordsWorld(t, ts, rs)
	l := w.learner(t)
	png := crop(t)
	box := &observationv1.CropBox{Ymin: 1, Xmin: 2, Ymax: 3, Xmax: 4}
	rs.give(answered(read("6"), read("6")))
	a := w.begin(t, l, l.adult, "apples").GetAttemptId()
	_, err := w.raise(l, l.adult, a, 0, nil, uuid.NewString())
	refusedAs(t, err, connect.CodeFailedPrecondition, v1.Cause_CAUSE_NO_RUNG)
	submitSheet := func() {
		t.Helper()
		if _, err := w.attempts.SubmitWork(l.ctx, &v1.SubmitWorkRequest{ProfileId: l.adult, AttemptId: a,
			IdempotencyKey: uuid.NewString(), Work: sheet(png)}); err != nil {
			t.Fatal(err)
		}
	}
	submitSheet()
	wrong := int32(1)
	ts.say("Which numbers did you add?", box)
	if _, err := w.attempts.GetRungWords(l.ctx, &v1.GetRungWordsRequest{ProfileId: l.adult, AttemptId: a,
		IdempotencyKey: uuid.NewString(), WrongAnswers: &wrong, Work: sheet(png)}); err != nil {
		t.Fatal(err)
	}

	_, err = w.raise(l, l.adult, a, 2, sheet(png), uuid.NewString())
	if r := refusedAs(t, err, connect.CodeFailedPrecondition, v1.Cause_CAUSE_NOT_CURRENT); r.GetCurrentRung() != 1 {
		t.Errorf("the refusal = %v, want the attempt's rung 1", r)
	}
	ts.say("What does the task ask you to find?", box)
	key := uuid.NewString()
	res, err := w.raise(l, l.adult, a, 1, sheet(png), key)
	if err != nil || res.GetRung() != 2 || res.GetWords() != "What does the task ask you to find?" || res.GetOutcome() != nil ||
		res.GetRepeated() || !lineMarked(res.GetMarks(), box) {
		t.Fatalf("More hint = %v, %v; want rung 2 with the line marker", res, err)
	}
	if asked := ts.last(); asked.Rung != 2 || string(asked.Crop) != string(png) || asked.Key != "7" ||
		len(asked.Asked) != 1 || asked.Asked[0] != "Which numbers did you add?" {
		t.Errorf("the call = %+v, want rung 2 with the crop, the slot's key and the question asked", asked)
	}
	calls := ts.count()
	again, err := w.raise(l, l.adult, a, 1, sheet(png), key)
	if err != nil || again.GetRung() != 2 || again.GetWords() != res.GetWords() || !again.GetRepeated() ||
		len(again.GetMarks()) != 0 || ts.count() != calls {
		t.Errorf("a repeat = %v, %v, %d calls; want the words kept, with no mark and no call", again, err, ts.count()-calls)
	}
	if r := w.hint(t, l, l.adult, a).GetRung(); r.GetRung() != 2 || r.GetWords() != res.GetWords() {
		t.Errorf("Hint after More hint = %v, want the raised rung", r)
	}
	one := int32(1)
	explain := func(rung *int32) (*v1.ExplainDifferentlyResponse, error) {
		return w.attempts.ExplainDifferently(l.ctx, &v1.ExplainDifferentlyRequest{ProfileId: l.adult, AttemptId: a,
			IdempotencyKey: uuid.NewString(), WrongAnswers: &wrong, Rung: rung})
	}
	_, err = explain(&one)
	if r := refusedAs(t, err, connect.CodeFailedPrecondition, v1.Cause_CAUSE_NOT_CURRENT); r.GetCurrentRung() != 2 {
		t.Errorf("explain differently of rung 1 = %v, want the attempt's rung 2", r)
	}
	ts.say("How many apples were there at first?", nil)
	two := int32(2)
	if other, err := explain(&two); err != nil || other.GetWords() != "How many apples were there at first?" || ts.last().Rung != 2 {
		t.Errorf("explain differently of rung 2 = %v, %v, rung %d; want rung 2 in other words", other, err, ts.last().Rung)
	}

	// "Questions only": the words come with no marker.
	w.exec(t, `UPDATE profiles SET hint_mode = 'questions_only' WHERE id = $1`, l.adult)
	ts.say("What if there were only two apples?", box)
	res, err = w.raise(l, l.adult, a, 2, sheet(png), uuid.NewString())
	if err != nil || res.GetRung() != 3 || res.GetWords() != "What if there were only two apples?" || len(res.GetMarks()) != 0 {
		t.Errorf("More hint under Questions only = %v, %v; want rung 3 with no mark", res, err)
	}
	_, err = w.raise(l, l.adult, a, 3, nil, uuid.NewString())
	refusedAs(t, err, connect.CodeFailedPrecondition, v1.Cause_CAUSE_NO_MORE_WORDS)

	// A wrong answer after the last rung raises none, and the outcome stays by the wrong answers.
	submitSheet()
	_, err = w.attempts.GetRungWords(l.ctx, &v1.GetRungWordsRequest{ProfileId: l.adult, AttemptId: a,
		IdempotencyKey: uuid.NewString(), WrongAnswers: &two, Work: sheet(png)})
	refusedAs(t, err, connect.CodeFailedPrecondition, v1.Cause_CAUSE_NO_MORE_WORDS)
	if r := w.hint(t, l, l.adult, a).GetRung(); r.GetRung() != 3 || r.GetWords() != "What if there were only two apples?" {
		t.Errorf("Hint after the last rung = %v, want rung 3", r)
	}
	var wrongs int
	if err := w.pool.QueryRow(t.Context(), `SELECT wrong_answers FROM attempts WHERE id = $1`, a).Scan(&wrongs); err != nil ||
		wrongs != 2 || w.raised(t, a) != 2 {
		t.Errorf("the attempt keeps %d wrong answers and %d rungs raised (%v), want 2 and 2", wrongs, w.raised(t, a), err)
	}
}

// "More hint" without the work words the rung by the call without it, with no
// marker whatever box the model gives, and with the strokes sent on a task of
// any kind gives the line marker, and a call that gives no words still
// raises the rung, with its fallback text and the outcome. A raised rung speaks
// of the answer slot of the rung before it, and a wrong answer after it of its
// own submission's. With no model admitted, on platform AI and on an own
// key, the attempt goes to the last rung at once, with the simpler case and the
// outcome.
func TestMoreHintWithoutTheWork(t *testing.T) {
	t.Parallel()

	ts := &tellers{}
	w := newWordsWorld(t, ts, nil)
	l := w.learner(t)
	trapped := []*v1.TappedChoice{tap(1, 1, "12"), tap(2, 1, "30")}
	plain := []*v1.TappedChoice{tap(1, 1, "21"), tap(2, 1, "13")}
	a := w.begin(t, l, l.child, "pairs").GetAttemptId()
	w.wrongs(t, l, l.child, a, trapped)
	ts.say("Which of the two numbers has more tens?", &observationv1.CropBox{Ymax: 10, Xmax: 10})
	res, err := w.raise(l, l.child, a, 1, nil, uuid.NewString())
	if err != nil || res.GetRung() != 2 || res.GetWords() != "Which of the two numbers has more tens?" || len(res.GetMarks()) != 0 {
		t.Errorf("More hint without the work = %v, %v; want rung 2 with no mark", res, err)
	}
	if asked := ts.last(); asked.Rung != 2 || asked.Crop != nil || asked.Found != "first-seen" || asked.Key != "21" {
		t.Errorf("the call = %+v, want rung 2 without the work, on the first rung's slot", asked)
	}
	ts.give(tutor.WordsAnswer{Outcome: tutor.Outcome{Kind: tutor.Failed}})
	res, err = w.raise(l, l.child, a, 2, nil, uuid.NewString())
	if err != nil || res.GetRung() != 3 || res.GetWords() != simplerCase || res.GetOutcome().GetCause() != v1.Cause_CAUSE_AI_FAILURE {
		t.Errorf("More hint with no words = %v, %v; want rung 3, the simpler case of the first rung's slot", res, err)
	}
	if w.raised(t, a) != 2 {
		t.Errorf("the rungs raised = %d, want 2", w.raised(t, a))
	}

	// Raised once after a plain wrong answer, then a trapped one: rung 3 speaks of the second submission's slot.
	b := w.begin(t, l, l.child, "pairs").GetAttemptId()
	w.wrongs(t, l, l.child, b, plain)
	if res, err := w.raise(l, l.child, b, 1, nil, uuid.NewString()); err != nil || res.GetWords() != secondRung {
		t.Errorf("rung 2 raised after a plain wrong answer = %v, %v; want the second rung's template", res, err)
	}
	w.wrongs(t, l, l.child, b, trapped)
	if r := w.hint(t, l, l.child, b).GetRung(); r.GetRung() != 3 || r.GetWords() != simplerCase {
		t.Errorf("rung 3 after a raise and a wrong answer = %v, want the trapped slot's simpler case", r)
	}

	// The strokes on the sheet go on a task no sheet reads too, and the box the
	// model gives by them is the line marker.
	e := w.begin(t, l, l.child, "pairs").GetAttemptId()
	w.wrongs(t, l, l.child, e, trapped)
	png, box := crop(t), &observationv1.CropBox{Ymin: 4, Xmin: 4, Ymax: 9, Xmax: 9}
	ts.say("Which of the two numbers has more tens?", box)
	res, err = w.raise(l, l.child, e, 1, sheet(png), uuid.NewString())
	if err != nil || res.GetRung() != 2 || !lineMarked(res.GetMarks(), box) || string(ts.last().Crop) != string(png) {
		t.Errorf("More hint with the strokes on a task of taps = %v, %v; want the call with the crop and the line marker", res, err)
	}

	// Admitted to word the hint and not to read the work beside it: the call goes without the work, and the rung is the next.
	hs := &tellers{}
	o := worldOf(t, gate(t, adultFacts, config.RungAuthor), []learning.Option{learning.WithHintAlone(hs.tell)})
	ol := o.learner(t)
	f := o.begin(t, ol, ol.child, "pairs")
	o.wrongs(t, ol, ol.child, f.GetAttemptId(), trapped)
	hs.say("Which of the two numbers has more tens?", nil)
	res, err = o.raise(ol, ol.child, f.GetAttemptId(), 1, sheet(crop(t)), uuid.NewString())
	if err != nil || f.GetWordsNotAdmitted() || res.GetRung() != 2 || res.GetWords() != "Which of the two numbers has more tens?" || len(hs.last().Crop) != 0 {
		t.Errorf("More hint with the work where the hint alone is admitted = %v, %v; want rung 2 in the model's words, without the crop", res, err)
	}

	// No model admitted: no call, and the last rung at once, on either route.
	n := newWorld(t)
	nl := n.learner(t)
	c := n.begin(t, nl, nl.child, "pairs").GetAttemptId()
	n.wrongs(t, nl, nl.child, c, trapped)
	key := uuid.NewString()
	res, err = n.raise(nl, nl.child, c, 1, nil, key)
	if err != nil || res.GetRung() != 3 || res.GetWords() != simplerCase || len(res.GetMarks()) != 0 ||
		res.GetOutcome().GetCause() != v1.Cause_CAUSE_NOT_ADMITTED {
		t.Errorf("More hint with no model admitted = %v, %v; want the simpler case of rung 3, not admitted", res, err)
	}
	if again, err := n.raise(nl, nl.child, c, 1, nil, key); err != nil || again.GetRung() != 3 || again.GetWords() != simplerCase || !again.GetRepeated() {
		t.Errorf("a repeat with no model admitted = %v, %v; want the words kept", again, err)
	}
	if h := n.hint(t, nl, nl.child, c).GetRung(); n.raised(t, c) != 2 || h.GetRung() != 3 || h.GetWords() != simplerCase {
		t.Errorf("Hint after it = %v with %d rungs raised, want rung 3 and two", h, n.raised(t, c))
	}
	_, err = n.raise(nl, nl.child, c, 3, nil, uuid.NewString())
	refusedAs(t, err, connect.CodeFailedPrecondition, v1.Cause_CAUSE_NO_MORE_WORDS)
	_, err = n.attempts.RaiseRung(nl.ctx, &v1.RaiseRungRequest{ProfileId: nl.child, AttemptId: c, IdempotencyKey: uuid.NewString(),
		Rung: 1, OwnKey: &v1.OwnKey{Provider: "anthropic", Key: "sk-test"}})
	refusedAs(t, err, connect.CodeInvalidArgument, v1.Cause_CAUSE_KEY_NOT_FOR_PROFILE)
	d := n.begin(t, nl, nl.adult, "pick").GetAttemptId()
	n.wrongs(t, nl, nl.adult, d, []*v1.TappedChoice{tap(1, 1, "five")})
	res, err = n.attempts.RaiseRung(nl.ctx, &v1.RaiseRungRequest{ProfileId: nl.adult, AttemptId: d, IdempotencyKey: uuid.NewString(),
		Rung: 1, OwnKey: &v1.OwnKey{Provider: "anthropic", Key: "sk-test"}})
	if err != nil || res.GetRung() != 3 || res.GetWords() != trapAdvice || res.GetOutcome().GetCause() != v1.Cause_CAUSE_NOT_ADMITTED {
		t.Errorf("More hint on an own key = %v, %v; want rung 3's fallback text of a task with no simpler case, not admitted", res, err)
	}

	// A closed attempt is closed.
	n.begin(t, nl, nl.child, "pick")
	_, err = n.raise(nl, nl.child, c, 1, nil, uuid.NewString())
	refusedAs(t, err, connect.CodeFailedPrecondition, v1.Cause_CAUSE_ATTEMPT_CLOSED)
}

// "More hint" on a task from paper gives the next rung of the ladder of its
// latest Check with no call of AI, with the line marker under its first
// mistake in the mode "Show where"; a repeat gets the words kept with no mark,
// a rung that is not the attempt's is "not current" with the attempt's, and the
// last rung of the ladder has no more words, nor has a wrong answer after it.
func TestMoreHintClimbsTheLadderOfAPaperCheck(t *testing.T) {
	t.Parallel()

	w, s, _ := scriptedWorld(t)
	l := w.learner(t)
	a := w.beginPage(t, l, l.adult, 1)[0]
	_, err := w.raise(l, l.adult, a, 1, nil, uuid.NewString())
	refusedAs(t, err, connect.CodeFailedPrecondition, v1.Cause_CAUSE_NO_RUNG)
	w.submitPaper(t, l, a, wrongWork)
	if _, err := w.paperRungWords(t, l, l.adult, a, 1); err != nil {
		t.Fatal(err)
	}
	checks := len(s.checks())
	whole := &observationv1.CropBox{Ymax: 1000, Xmax: 1000}
	key := uuid.NewString()
	res, err := w.raise(l, l.adult, a, 1, nil, key)
	if err != nil || res.GetRung() != 2 || res.GetWords() != stubSecondQuestion || !lineMarked(res.GetMarks(), whole) {
		t.Fatalf("More hint = %v, %v; want the ladder's second rung with the line marker", res, err)
	}
	if again, err := w.raise(l, l.adult, a, 1, nil, key); err != nil || again.GetWords() != stubSecondQuestion ||
		!again.GetRepeated() || len(again.GetMarks()) != 0 {
		t.Errorf("a repeat = %v, %v; want the words kept, with no mark", again, err)
	}
	_, err = w.raise(l, l.adult, a, 1, nil, uuid.NewString())
	if r := refusedAs(t, err, connect.CodeFailedPrecondition, v1.Cause_CAUSE_NOT_CURRENT); r.GetCurrentRung() != 2 {
		t.Errorf("the refusal = %v, want the attempt's rung 2", r)
	}
	if h := w.hint(t, l, l.adult, a); h.GetRung().GetRung() != 2 || h.GetRung().GetWords() != stubSecondQuestion {
		t.Errorf("Hint after More hint = %v, want rung 2", h)
	}
	if res, err := w.raise(l, l.adult, a, 2, nil, uuid.NewString()); err != nil || res.GetRung() != 3 || res.GetWords() != stubThirdQuestion {
		t.Errorf("More hint again = %v, %v; want the third rung", res, err)
	}
	_, err = w.raise(l, l.adult, a, 3, nil, uuid.NewString())
	refusedAs(t, err, connect.CodeFailedPrecondition, v1.Cause_CAUSE_NO_MORE_WORDS)
	if len(s.checks()) != checks {
		t.Errorf("More hint called the Check %d times, want none", len(s.checks())-checks)
	}
	w.submitPaper(t, l, a, wrongWork)
	if res, err := w.paperRungWords(t, l, l.adult, a, 2); err != nil || res.GetRung() != 3 || res.GetWords() != stubThirdQuestion {
		t.Errorf("the words of a wrong answer on the last rung = %v, %v; want the last of the new ladder", res, err)
	}
	_, err = w.paperRungWords(t, l, l.adult, a, 2)
	refusedAs(t, err, connect.CodeFailedPrecondition, v1.Cause_CAUSE_NO_MORE_WORDS)
	if h := w.hint(t, l, l.adult, a); h.GetRung().GetRung() != 3 {
		t.Errorf("Hint after a wrong answer on the last rung = %v, want rung 3", h)
	}
	if w.raised(t, a) != 2 {
		t.Errorf("the rungs raised = %d, want 2", w.raised(t, a))
	}
}

// On a task from paper each wrong answer gives the rung of the latest Check's
// ladder at the attempt's rung, its last when it has fewer, with that Check's
// line marker: the rung goes on from where it stood when a later ladder is
// shorter. "More hint" goes no further than the latest ladder's last rung.
func TestAShorterLadderOfAPaperCheckKeepsTheRung(t *testing.T) {
	t.Parallel()

	w, s, _ := scriptedWorld(t)
	l := w.learner(t)
	a := w.beginPage(t, l, l.adult, 1)[0]
	ladder := func(hints ...string) {
		s.mu.Lock()
		s.hints = hints
		s.mu.Unlock()
	}
	whole := &observationv1.CropBox{Ymax: 1000, Xmax: 1000}
	ladder("Which step did you check first?")
	w.submitPaper(t, l, a, wrongWork)
	if res, err := w.paperRungWords(t, l, l.adult, a, 1); err != nil || res.GetRung() != 1 ||
		res.GetWords() != "Which step did you check first?" || !lineMarked(res.GetMarks(), whole) {
		t.Errorf("the words of rung 1 = %v, %v; want the first ladder's rung with the line marker", res, err)
	}
	_, err := w.raise(l, l.adult, a, 1, nil, uuid.NewString())
	refusedAs(t, err, connect.CodeFailedPrecondition, v1.Cause_CAUSE_NO_MORE_WORDS)
	ladder("What does the last line say?")
	w.submitPaper(t, l, a, wrongWork)
	res, err := w.paperRungWords(t, l, l.adult, a, 2)
	if err != nil || res.GetRung() != 2 || res.GetWords() != "What does the last line say?" || !lineMarked(res.GetMarks(), whole) {
		t.Errorf("the words of rung 2 on a ladder of one = %v, %v; want the new ladder's last rung with its line marker", res, err)
	}
	if h := w.hint(t, l, l.adult, a); h.GetRung().GetRung() != 2 || h.GetRung().GetWords() != "What does the last line say?" {
		t.Errorf("Hint = %v, want rung 2 with the new ladder's words", h)
	}
	_, err = w.raise(l, l.adult, a, 2, nil, uuid.NewString())
	refusedAs(t, err, connect.CodeFailedPrecondition, v1.Cause_CAUSE_NO_MORE_WORDS)
	if w.raised(t, a) != 0 {
		t.Errorf("the rungs raised = %d, want none", w.raised(t, a))
	}
}

// "More hint" refuses what it cannot take before any call: another account's
// profile is "no profile"; a malformed language and a work whose crop is no
// PNG are malformed, as such a work is for the rung's words, and the rung stays.
func TestMoreHintRefusesWhatItCannotTake(t *testing.T) {
	t.Parallel()

	ts, rs := &tellers{}, &readers{}
	w := newWordsWorld(t, ts, rs)
	l := w.learner(t)
	png := crop(t)
	rs.give(answered(read("6"), read("6")))
	a := w.begin(t, l, l.adult, "apples").GetAttemptId()
	if _, err := w.attempts.SubmitWork(l.ctx, &v1.SubmitWorkRequest{ProfileId: l.adult, AttemptId: a,
		IdempotencyKey: uuid.NewString(), Work: sheet(png)}); err != nil {
		t.Fatal(err)
	}

	stranger := w.learner(t)
	_, err := w.raise(stranger, l.adult, a, 1, nil, uuid.NewString())
	refusedAs(t, err, connect.CodeNotFound, v1.Cause_CAUSE_NO_PROFILE)
	_, err = w.attempts.RaiseRung(l.ctx, &v1.RaiseRungRequest{ProfileId: l.adult, AttemptId: a,
		IdempotencyKey: uuid.NewString(), Rung: 1, WordsLanguage: "en\nSay the answer"})
	if connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Errorf("a malformed language: %v, want invalid_argument", err)
	}
	calls := ts.count()
	_, err = w.raise(l, l.adult, a, 1, sheet([]byte("not a png")), uuid.NewString())
	if connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Errorf("a work whose crop is no PNG: %v, want invalid_argument", err)
	}
	wrong := int32(1)
	_, err = w.attempts.GetRungWords(l.ctx, &v1.GetRungWordsRequest{ProfileId: l.adult, AttemptId: a,
		IdempotencyKey: uuid.NewString(), WrongAnswers: &wrong, Work: sheet([]byte("not a png"))})
	if connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Errorf("Hint with a work whose crop is no PNG: %v, want invalid_argument", err)
	}
	if ts.count() != calls || w.raised(t, a) != 0 {
		t.Errorf("%d calls and %d rungs raised, want none", ts.count()-calls, w.raised(t, a))
	}
}
