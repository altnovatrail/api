package learning_test

import (
	"testing"

	"connectrpc.com/connect/v2"
	v1 "github.com/altnovatrail/spec/contracts/novatrail/api/v1"
	observationv1 "github.com/altnovatrail/spec/contracts/novatrail/observation/v1"
	"github.com/google/uuid"
)

// A wrong answer past the last rung gets that rung's words while the attempt
// has not given them, as at a learner's fourth wrong answer with the words of
// none asked: one call of the words on rung 3, whose words the attempt keeps.
// From then on a wrong answer gets "no more words", and "Hint" the words kept.
func TestTheLastRungIsGivenToAWrongAnswerPastIt(t *testing.T) {
	t.Parallel()

	ts := &tellers{}
	w := newWordsWorld(t, ts, nil)
	l := w.learner(t)
	plain := []*v1.TappedChoice{tap(1, 1, "21"), tap(2, 1, "13")}
	trapped := []*v1.TappedChoice{tap(1, 1, "12"), tap(2, 1, "30")}
	a := w.begin(t, l, l.child, "pairs").GetAttemptId()
	w.wrongs(t, l, l.child, a, plain, plain, plain, trapped)
	const said = "What if there were two boxes?"
	ts.say(said, nil)
	wrong := int32(4)
	req := &v1.GetRungWordsRequest{ProfileId: l.child, AttemptId: a, IdempotencyKey: uuid.NewString(), WrongAnswers: &wrong}
	res, err := w.attempts.GetRungWords(l.ctx, req)
	if err != nil || res.GetRung() != 3 || res.GetLastRung() != 3 || res.GetWords() != said || res.GetRepeated() || res.GetOutcome() != nil {
		t.Fatalf("the words of the fourth wrong answer = %v, %v; want the last rung's, by the tutor", res, err)
	}
	// The call is about the fourth wrong answer, whose slot and trap the third
	// did not have.
	if asked := ts.last(); asked.Rung != 3 || asked.Key != "21" || asked.Found != "first-seen" {
		t.Errorf("the call = %+v, want rung 3 of the fourth wrong answer's slot", asked)
	}
	if again, err := w.attempts.GetRungWords(l.ctx, req); err != nil || again.GetWords() != said || !again.GetRepeated() || again.GetLastRung() != 3 {
		t.Errorf("a repeat = %v, %v; want the words kept, with the ladder's last rung", again, err)
	}
	_, err = w.rungWords(l, l.child, a, 4)
	refusedAs(t, err, connect.CodeFailedPrecondition, v1.Cause_CAUSE_NO_MORE_WORDS)
	w.wrongs(t, l, l.child, a, plain)
	_, err = w.rungWords(l, l.child, a, 5)
	refusedAs(t, err, connect.CodeFailedPrecondition, v1.Cause_CAUSE_NO_MORE_WORDS)
	if h := w.hint(t, l, l.child, a).GetRung(); h.GetRung() != 3 || h.GetLastRung() != 3 || h.GetWords() != said {
		t.Errorf("Hint = %v, want the last rung's words kept", h)
	}
}

// On a task from paper every answer with a rung names the last of the ladder
// its latest Check gave, here of two: the words of a wrong answer, "More hint",
// "Hint" and a repeat. A fourth wrong answer whose rung was never given gets
// the ladder's last words, with that Check's line marker, and none after it.
func TestTheRungsOfAPaperLadderNameItsLast(t *testing.T) {
	t.Parallel()

	w, s, _ := scriptedWorld(t)
	l := w.learner(t)
	s.mu.Lock()
	s.hints = []string{"Which step did you check first?", "What does the last line say?"}
	s.mu.Unlock()
	pages := w.beginPage(t, l, l.adult, 2)
	a := pages[0]
	w.submitPaper(t, l, a, wrongWork)
	if res, err := w.paperRungWords(t, l, l.adult, a, 1); err != nil || res.GetRung() != 1 || res.GetLastRung() != 2 {
		t.Errorf("the words of rung 1 = %v, %v; want the last rung 2 named", res, err)
	}
	key := uuid.NewString()
	res, err := w.raise(l, l.adult, a, 1, nil, key)
	if err != nil || res.GetRung() != 2 || res.GetLastRung() != 2 {
		t.Errorf("More hint = %v, %v; want rung 2, the last", res, err)
	}
	if again, err := w.raise(l, l.adult, a, 1, nil, key); err != nil || !again.GetRepeated() || again.GetLastRung() != 2 {
		t.Errorf("a repeat of More hint = %v, %v; want the last rung 2 named", again, err)
	}
	if h := w.hint(t, l, l.adult, a).GetRung(); h.GetRung() != 2 || h.GetLastRung() != 2 {
		t.Errorf("Hint = %v, want rung 2, the last", h)
	}

	b := pages[1]
	for range 4 {
		w.submitPaper(t, l, b, wrongWork)
	}
	whole := &observationv1.CropBox{Ymax: 1000, Xmax: 1000}
	last, err := w.paperRungWords(t, l, l.adult, b, 4)
	if err != nil || last.GetRung() != 3 || last.GetLastRung() != 2 || last.GetWords() != "What does the last line say?" || !lineMarked(last.GetMarks(), whole) {
		t.Errorf("the words of the fourth wrong answer = %v, %v; want the ladder's last with its line marker", last, err)
	}
	_, err = w.paperRungWords(t, l, l.adult, b, 4)
	refusedAs(t, err, connect.CodeFailedPrecondition, v1.Cause_CAUSE_NO_MORE_WORDS)
	if h := w.hint(t, l, l.adult, b).GetRung(); h.GetWords() != "What does the last line say?" {
		t.Errorf("Hint past the ladder = %v, want its last words", h)
	}
}
