package learning_test

import (
	"bytes"
	"testing"

	"connectrpc.com/connect/v2"
	learnermodel "github.com/altnovatrail/learner-model"
	v1 "github.com/altnovatrail/spec/contracts/novatrail/api/v1"
	"github.com/google/uuid"

	"github.com/altnovatrail/api/internal/config"
	"github.com/altnovatrail/api/internal/learning"
	"github.com/altnovatrail/api/internal/packages/packagestest"
	"github.com/altnovatrail/tutor"
)

// startOf is how the open attempt of the profile begins, read now by the route
// of provider.
func (w *world) startOf(t *testing.T, l learner, profile, attempt, provider string) *v1.AttemptStart {
	t.Helper()
	res, err := w.learning.GetOpenAttempt(l.ctx, &v1.GetOpenAttemptRequest{ProfileId: profile, AttemptId: attempt, OwnKeyProvider: provider})
	if err != nil {
		t.Fatal(err)
	}
	return res.GetAttempt().GetStart()
}

// slotOf is the answer slot of the attempt's task in its evidence.
func (w *world) slotOf(t *testing.T, attempt string) learnermodel.Slot {
	t.Helper()
	var written []byte
	if err := w.pool.QueryRow(t.Context(), `SELECT evidence FROM evidence WHERE attempt_id = $1`, attempt).Scan(&written); err != nil {
		t.Fatal(err)
	}
	e, err := learnermodel.DecodeEvidence(written)
	if err != nil {
		t.Fatal(err)
	}
	return e.Task.Items[0].Slots[0]
}

// A child whom no AI is admitted for solves a task whose answer is a number by
// a tap of its options: the task is in the skill's pool and in a lesson, its
// attempt says that a tap alone answers it and that no model words the hints,
// and the program judges the tap by the key. A task bound choice goes as it
// did.
func TestAChildWithNoAIAnswersANumberByATap(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	l := w.learner(t)
	if adding := w.skillMapOf(t, l, l.child, module)["adding"]; adding.GetNoTasks() || adding.GetPoolTasks() != 2 {
		t.Errorf("adding = %v, want its two tasks, the number among them", adding)
	}
	start := w.begin(t, l, l.child, "apples")
	if !start.GetByTap() || !start.GetWordsNotAdmitted() || len(start.GetAnswerOptions()) != 3 {
		t.Errorf("the attempt = %v, want answered by a tap of three options, its words not admitted", start)
	}
	if again := w.startOf(t, l, l.child, start.GetAttemptId(), ""); !again.GetByTap() || !again.GetWordsNotAdmitted() {
		t.Errorf("the attempt read again = %v, want the same", again)
	}
	res, err := w.submit(l, l.child, start.GetAttemptId(), tap(1, 1, "3"))
	if err != nil || res.GetWrongAnswers() != 1 || len(res.GetLastAnswer().GetAnswerOptions()) != 2 {
		t.Fatalf("a wrong tap = %v, %v; want the last answer", res, err)
	}
	if res, err = w.submit(l, l.child, start.GetAttemptId(), tap(1, 1, "7")); err != nil || res.GetSolved() == nil {
		t.Fatalf("the key tapped = %v, %v; want the task solved", res, err)
	}
	if pick := w.begin(t, l, l.child, "pick"); pick.GetByTap() || !pick.GetWordsNotAdmitted() {
		t.Errorf("a task bound choice = %v, want by_tap unset", pick)
	}
	_, err = w.learning.GetOpenAttempt(l.ctx, &v1.GetOpenAttemptRequest{ProfileId: l.child, OwnKeyProvider: "anthropic"})
	refusedAs(t, err, connect.CodeInvalidArgument, v1.Cause_CAUSE_KEY_NOT_FOR_PROFILE)
}

// Where AI reads the sheet the learner writes, until platform AI closes: a new
// task and one begun before go by a tap then, and by an own key go on in
// writing. The profile's setting makes it a tap whatever AI is open, and
// taken off gives the writing back.
func TestATapAnswersWhileTheSheetIsNotRead(t *testing.T) {
	t.Parallel()

	ts := &tellers{}
	w := worldOf(t, gate(t, adultFacts, config.RungAuthor), []learning.Option{learning.WithWords(ts.tell),
		learning.WithPrice(func(tutor.Call, tutor.Route) tutor.CallPrice {
			return tutor.CallPrice{ExpectedUSD: expected.Dollars(), Expected: true}
		})})
	l := w.learner(t)
	start := w.begin(t, l, l.adult, "apples")
	if start.GetByTap() || start.GetWordsNotAdmitted() {
		t.Errorf("the attempt with AI open = %v, want it written", start)
	}
	a := start.GetAttemptId()
	is := func(when, provider string, want bool) {
		t.Helper()
		if got := w.startOf(t, l, l.adult, a, provider).GetByTap(); got != want {
			t.Errorf("%s: by a tap = %v, want %v", when, got, want)
		}
	}
	is("AI open", "", false)

	w.exec(t, `UPDATE profiles SET answer_by_tap = true WHERE id = $1`, l.adult)
	is("the setting on", "", true)
	is("the setting on, by an own key", "anthropic", true)
	w.exec(t, `UPDATE profiles SET answer_by_tap = false WHERE id = $1`, l.adult)
	is("the setting off", "", false)

	w.exec(t, `UPDATE platform_ai SET closed_at = now()`)
	is("the platform's limit", "", true)
	is("the platform's limit, by an own key", "anthropic", false)
	is("an own key no model is admitted by", "openai", true)
	w.exec(t, `UPDATE platform_ai SET closed_at = NULL`)

	w.spend(t, l.accountID, 3_000_000)
	is("the quota spent", "", true)
	fresh, err := w.learning.BeginAttempt(l.ctx, &v1.BeginAttemptRequest{ProfileId: l.adult, IdempotencyKey: uuid.NewString(),
		Start: &v1.BeginAttemptRequest_PreviousAttemptId{PreviousAttemptId: a}})
	if err != nil || !fresh.GetAttempt().GetByTap() || fresh.GetAttempt().GetWordsNotAdmitted() {
		t.Errorf("a new task on a spent quota = %v, %v; want it answered by a tap", fresh, err)
	}
}

// A first verdict by a tap is evidence of a choice of the options shown, as a
// guess is right in one of them; one of what AI read is evidence of the check
// itself, whatever was tapped after it.
func TestATapIsEvidenceOfAChoice(t *testing.T) {
	t.Parallel()

	ts, rs := &tellers{}, &readers{}
	w := newWordsWorld(t, ts, rs)
	l := w.learner(t)
	solve := func(attempt, option string) {
		t.Helper()
		if res, err := w.submit(l, l.adult, attempt, tap(1, 1, option)); err != nil || res.GetSolved() == nil {
			t.Fatalf("the tap = %v, %v; want the task solved", res, err)
		}
	}
	tapped := w.begin(t, l, l.adult, "apples").GetAttemptId()
	solve(tapped, "7")
	if got, want := w.slotOf(t, tapped), (learnermodel.Slot{Check: learnermodel.CheckKindChoice, Options: 3, HasOptions: true}); got != want {
		t.Errorf("the slot of a tap = %+v, want %+v", got, want)
	}
	written := w.begin(t, l, l.adult, "apples").GetAttemptId()
	rs.give(answered(read("6"), read("6")))
	if _, err := w.attempts.SubmitWork(l.ctx, &v1.SubmitWorkRequest{ProfileId: l.adult, AttemptId: written,
		IdempotencyKey: uuid.NewString(), Work: sheet(crop(t))}); err != nil {
		t.Fatal(err)
	}
	solve(written, "7")
	if got := w.slotOf(t, written); got != (learnermodel.Slot{Check: learnermodel.CheckKindNumber}) {
		t.Errorf("the slot of an answer written first = %+v, want a number", got)
	}
}

// A skill with no task says why: AI alone could check those that suit the
// learner, or none suits them.
func TestASkillWithNoTasksSaysWhy(t *testing.T) {
	t.Parallel()

	adults := func(tasks ...string) func(string, []byte) []byte {
		return func(path string, data []byte) []byte {
			// The manifest's examples are for every age.
			if path == "manifest.yaml" {
				return bytes.Replace(data, []byte("examples: [pairs, apples]"), []byte("examples: [pairs]"), 1)
			}
			for _, task := range tasks {
				if path == "tasks/"+task+".yaml" {
					data = append(data, "age_categories: [adult]\n"...)
				}
			}
			return data
		}
	}
	for name, tc := range map[string]struct {
		edit func(string, []byte) []byte
		want v1.NoTasksReason
	}{
		"AI alone checks the one that suits": {adults("pick"), v1.NoTasksReason_NO_TASKS_REASON_NEEDS_AI},
		"none suits":                         {adults("pick", "apples", "parity", "table"), v1.NoTasksReason_NO_TASKS_REASON_NONE_FITS},
	} {
		w := editedWorld(t, packagestest.Then(packagestest.Written, tc.edit))
		l := w.learner(t)
		if got := w.skillMapOf(t, l, l.child, module)["adding"]; !got.GetNoTasks() || got.GetNoTasksReason() != tc.want {
			t.Errorf("%s: adding = %v, want no tasks for %v", name, got, tc.want)
		}
	}
}
