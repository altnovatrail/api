package learning_test

import (
	"testing"

	"connectrpc.com/connect/v2"
	v1 "github.com/altnovatrail/spec/contracts/novatrail/api/v1"
	"github.com/google/uuid"

	"github.com/altnovatrail/api/internal/learning"
	"github.com/altnovatrail/api/internal/tutorstub"
)

// A learner whose consent was given to a version that names neither a photo of
// a page nor a question of their own is refused both, "not in the consent",
// before any call of AI and with nothing spent: the finding, the page's begin
// and every request on a page begun before; the module's page on the sheet and
// the learner's lessons go on, with the language of a task not kept. A consent
// to a version that names them opens them.
func TestWhatTheConsentDoesNotNameIsRefused(t *testing.T) {
	t.Parallel()

	g := stubGateOf(t, childFacts)
	s := &scripted{Stub: tutorstub.New(g)}
	w := worldOf(t, g, []learning.Option{learning.WithTutor(s)})
	l := w.learner(t)
	page := w.beginPage(t, l, l.child, 1)[0]
	given := func(version int) {
		t.Helper()
		w.exec(t, `UPDATE consents SET text_version = $2 WHERE profile_id = $1`, l.child, version)
	}
	given(2)

	begin := func() (*v1.BeginPaperAttemptsResponse, error) {
		return w.paper.BeginPaperAttempts(l.ctx, &v1.BeginPaperAttemptsRequest{ProfileId: l.child, IdempotencyKey: uuid.NewString(),
			PageId: uuid.NewString(), Tasks: 1})
	}
	work := func() *v1.Work { return paperWork(t, formulaStatement, pngOf(t, rightWork[0], rightWork[1])) }
	module := w.begin(t, l, l.child, "apples").GetAttemptId()
	for name, call := range map[string]func() error{
		"the finding": func() error {
			_, err := w.findTasks(l, l.child, photoOf(t, 30, 40), uuid.NewString())
			return err
		},
		"the page's begin": func() error {
			_, err := begin()
			return err
		},
		"a work of the page": func() error {
			_, err := w.attempts.SubmitWork(l.ctx, &v1.SubmitWorkRequest{ProfileId: l.child, AttemptId: page,
				IdempotencyKey: uuid.NewString(), Work: work()})
			return err
		},
		"a question on the page": func() error {
			_, err := w.attempts.AskTutor(l.ctx, &v1.AskTutorRequest{ProfileId: l.child, AttemptId: page, IdempotencyKey: uuid.NewString(),
				Question: "Where do I start?", Work: work()})
			return err
		},
		"a question on a task of a module": func() error {
			_, err := w.attempts.AskTutor(l.ctx, &v1.AskTutorRequest{ProfileId: l.child, AttemptId: module, IdempotencyKey: uuid.NewString(),
				Question: "Where do I start?"})
			return err
		},
	} {
		err := call()
		if connect.CodeOf(err) != connect.CodeFailedPrecondition {
			t.Errorf("%s = %v, want failed_precondition", name, err)
			continue
		}
		refusedAs(t, err, connect.CodeFailedPrecondition, v1.Cause_CAUSE_NOT_IN_CONSENT)
	}
	if spent, _ := w.counted(t, l.accountID, l.child); spent.Spent != 0 || spent.Reserved != 0 || len(s.checks()) != 0 {
		t.Errorf("the refusals spent %+v and made %d Checks, want nothing", spent, len(s.checks()))
	}

	given(3)
	if found, err := w.findTasks(l, l.child, photoOf(t, 300, 400), uuid.NewString()); err != nil || len(found.GetFrames()) == 0 {
		t.Errorf("the finding under a consent that names it = %v, %v; want frames", found, err)
	}
	if _, err := begin(); err != nil {
		t.Errorf("the page's begin under a consent that names it = %v, want it to go", err)
	}
	if res, err := w.attempts.AskTutor(l.ctx, &v1.AskTutorRequest{ProfileId: l.child, AttemptId: module, IdempotencyKey: uuid.NewString(),
		Question: "Where do I start?"}); err != nil || res.GetWords() == "" {
		t.Errorf("a question under a consent that names it = %v, %v; want words", res, err)
	}
	if n := len(s.checks()); n != 0 {
		t.Errorf("the Checks = %d, want none", n)
	}
}

// The tasks of a module solved on the sheet are the module's and no photo: a
// consent that names no photo of a page leaves them open.
func TestAModulesPageNeedsNoPhotoInTheConsent(t *testing.T) {
	t.Parallel()

	w := newStubSheetWorld(t)
	l := w.learner(t)
	w.exec(t, `UPDATE consents SET giver = 'parent', text_version = 2 WHERE profile_id = $1`, l.adult)
	res, err := w.paper.BeginPaperAttempts(l.ctx, &v1.BeginPaperAttemptsRequest{ProfileId: l.adult, IdempotencyKey: uuid.NewString(),
		PageId: "module.example.choices", ModuleId: module})
	if err != nil {
		t.Fatal(err)
	}
	if v := slotOf(t, w.submitPaper(t, l, res.GetAttemptIds()[0], rightWork)); v.GetVerdict() != "correct" {
		t.Errorf("the Check of a task of the module = %v, want correct", v)
	}
	_, err = w.paper.BeginPaperAttempts(l.ctx, &v1.BeginPaperAttemptsRequest{ProfileId: l.adult, IdempotencyKey: uuid.NewString(),
		PageId: "a-page", Tasks: 1})
	refusedAs(t, err, connect.CodeFailedPrecondition, v1.Cause_CAUSE_NOT_IN_CONSENT)
}

// The language a learner read a task in is kept only where their consent names
// it; the owner's own is kept with no text to name it.
func TestTheLanguageOfATaskIsKeptWhereTheConsentNamesIt(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	l := w.learner(t)
	kept := func(attempt string) (language string) {
		t.Helper()
		if err := w.pool.QueryRow(t.Context(), `SELECT coalesce(text_language, '') FROM submissions WHERE attempt_id = $1`, attempt).Scan(&language); err != nil {
			t.Fatal(err)
		}
		return language
	}
	for _, tc := range []struct {
		name, profile string
		version       int
		want          bool
	}{{"a consent that names it not", l.child, 2, false}, {"a consent that names it", l.child, 3, true}, {"the owner's", l.adult, 0, true}} {
		if tc.version > 0 {
			w.exec(t, `UPDATE consents SET text_version = $2 WHERE profile_id = $1`, tc.profile, tc.version)
		}
		attempt := w.begin(t, l, tc.profile, "pick").GetAttemptId()
		if _, err := w.submit(l, tc.profile, attempt, tap(1, 1, "three and four")); err != nil {
			t.Fatal(err)
		}
		if got := kept(attempt); (got != "") != tc.want {
			t.Errorf("%s: the language kept is %q, want one kept: %v", tc.name, got, tc.want)
		}
	}
}
