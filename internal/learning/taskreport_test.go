package learning_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	v1 "github.com/altnovatrail/spec/contracts/novatrail/api/v1"
	"github.com/google/uuid"

	"github.com/altnovatrail/api/internal/logging"
)

// taskReport is a report of the task of the attempt, by an adult's action.
func taskReport(profile, attempt string) *v1.ReportProblemRequest {
	return &v1.ReportProblemRequest{ProfileId: profile, AttemptId: attempt, IdempotencyKey: uuid.NewString(),
		Reply: v1.TutorReply_TUTOR_REPLY_TASK, Kind: v1.ProblemKind_PROBLEM_KIND_WRONG_VERDICT, Action: v1.Action_ACTION_ADULT}
}

// lines are the lines of the world's log that hold what.
func (w *world) lines(what string) []string {
	return slices.DeleteFunc(strings.Split(w.log.String(), "\n"), func(l string) bool { return !strings.Contains(l, what) })
}

// A report of a task keeps the module, its version and the task of the attempt,
// with the person's text and no words, and tells the operator by one line of the
// log that holds none of the text and no ID; a repeat under its key is the same
// report and writes no line. The deletion of the profile takes its IDs away and
// leaves the task.
func TestATaskIsReported(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	l := w.learner(t)
	a := w.begin(t, l, l.child, "pick").GetAttemptId()
	req := taskReport(l.child, a)
	req.Text = "Two answers are right."
	before := time.Now()
	got, err := w.attempts.ReportProblem(l.ctx, req)
	if err != nil || got.GetReportId() == "" || got.GetReviewBy().AsTime().Sub(before) < 71*time.Hour {
		t.Fatalf("the report of a task = %v, %v; want one to be reviewed in 3 days", got, err)
	}
	if again, err := w.attempts.ReportProblem(l.ctx, req); err != nil || again.GetReportId() != got.GetReportId() {
		t.Errorf("the repeat = %v, %v; want the same report", again, err)
	}

	version := w.current.Inventory.Version
	lines := w.lines(`"message":"` + logging.EventTaskReported + `"`)
	if len(lines) != 1 {
		t.Fatalf("the lines of the report = %q, want one", lines)
	}
	if want := `"severity":"WARNING","message":"task_reported","module":"` + module + `","module_version":"` + string(version) +
		`","task":"pick","reason":"wrong_verdict"}`; !strings.HasSuffix(lines[0], want) {
		t.Errorf("the line of the report is %s, want it to end %s", lines[0], want)
	}
	for _, secret := range []string{req.Text, l.accountID, l.child, a, got.GetReportId(), req.IdempotencyKey} {
		if strings.Contains(w.log.String(), secret) {
			t.Errorf("the log holds %q", secret)
		}
	}

	of := `SELECT count(*)::text FROM problem_reports WHERE id = $1 AND reply = 'task' AND module_id = $2 AND module_version = $3
		AND task_id = 'pick' AND words = '' AND rung IS NULL AND kind = 'wrong_verdict' AND text = 'Two answers are right.'`
	if n := w.id(t, of+` AND account_id = $4 AND profile_id = $5 AND attempt_id = $6`, got.GetReportId(), module, version,
		l.accountID, l.child, a); n != "1" {
		t.Error("the report is not kept with the task of its attempt")
	}
	if _, err := w.accounts.DeleteProfile(l.ctx, &v1.DeleteProfileRequest{ProfileId: l.child}); err != nil {
		t.Fatal(err)
	}
	if n := w.id(t, of+` AND num_nonnulls(account_id, profile_id, attempt_id) = 0`, got.GetReportId(), module, version); n != "1" {
		t.Error("the report of a profile deleted is not kept with its task alone")
	}
}

// A task is reported by an adult's action at any profile, or by a learning
// action at a profile of the category adult alone: a child's writes nothing,
// and no report waits for a consent.
func TestOnlyAnAdultReportsATask(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	l := w.learner(t)
	child, adult := w.begin(t, l, l.child, "pick").GetAttemptId(), w.begin(t, l, l.adult, "pick").GetAttemptId()
	teen := w.child(t, l, "from_consent_to_18", true)
	teens := w.attempt(t, teen, string(w.current.Digest), "pick")
	for profile, attempt := range map[string]string{l.child: child, teen: teens} {
		req := taskReport(profile, attempt)
		req.Action = v1.Action_ACTION_LEARNING
		_, err := w.attempts.ReportProblem(l.ctx, req)
		refusedAs(t, err, connect.CodePermissionDenied, v1.Cause_CAUSE_UNSPECIFIED)
		req.Action = v1.Action_ACTION_UNSPECIFIED
		_, err = w.attempts.ReportProblem(l.ctx, req)
		refusedAs(t, err, connect.CodeInvalidArgument, v1.Cause_CAUSE_UNSPECIFIED)
	}
	if n := w.id(t, `SELECT count(*)::text FROM problem_reports`); n != "0" || len(w.lines(logging.EventTaskReported)) != 0 {
		t.Errorf("%s reports kept of a learner's own action, want none and no line", n)
	}

	w.exec(t, `UPDATE consents SET state = 'waiting', confirmed_at = NULL, method = NULL WHERE profile_id = $1`, teen)
	for name, req := range map[string]*v1.ReportProblemRequest{
		"an adult's of a child's":                        taskReport(l.child, child),
		"an adult's of a teen's whose consent waits":     taskReport(teen, teens),
		"an adult's of the adult learner's":              taskReport(l.adult, adult),
		"the adult learner's own, by a learning action ": taskReport(l.adult, adult),
	} {
		if strings.HasPrefix(name, "the adult learner's") {
			req.Action = v1.Action_ACTION_LEARNING
		}
		if _, err := w.attempts.ReportProblem(l.ctx, req); err != nil {
			t.Errorf("%s = %v", name, err)
		}
	}
}

// A report of a task has no words and no rung, and names an attempt of the
// profile, of a task that a program judges: one of a page from paper or of a
// module's task on the sheet is invalid_argument. A wrong verdict is reported of
// a task alone.
func TestAReportOfATaskOutOfFormIsRefused(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	l := w.learner(t)
	a, childs := w.begin(t, l, l.adult, "pick").GetAttemptId(), w.begin(t, l, l.child, "pick").GetAttemptId()
	paper := w.id(t, `INSERT INTO attempts (profile_id, kind, paper_page, started_at, last_action_at)
		VALUES ($1, 'paper', 'page', now(), now()) RETURNING id`, l.adult)
	sheet := w.id(t, `INSERT INTO attempts (profile_id, kind, paper_page, started_at, last_action_at, sheet_module, sheet_task)
		VALUES ($1, 'paper', 'sheet', now(), now(), $2, 'pick') RETURNING id`, l.adult, module)
	for name, change := range map[string]func(*v1.ReportProblemRequest){
		"words":               func(r *v1.ReportProblemRequest) { r.Words = "The task." },
		"a rung":              func(r *v1.ReportProblemRequest) { r.Rung = 1 },
		"no kind":             func(r *v1.ReportProblemRequest) { r.Kind = v1.ProblemKind_PROBLEM_KIND_UNSPECIFIED },
		"1001 code points":    func(r *v1.ReportProblemRequest) { r.Text = strings.Repeat("ж", 1001) },
		"a task from paper":   func(r *v1.ReportProblemRequest) { r.AttemptId = paper },
		"a task on the sheet": func(r *v1.ReportProblemRequest) { r.AttemptId = sheet },
		"a wrong verdict's words": func(r *v1.ReportProblemRequest) {
			r.Reply, r.Words = v1.TutorReply_TUTOR_REPLY_CORRECT_ANSWER, "Well done."
		},
	} {
		req := taskReport(l.adult, a)
		change(req)
		if _, err := w.attempts.ReportProblem(l.ctx, req); connect.CodeOf(err) != connect.CodeInvalidArgument {
			t.Errorf("a report of a task with %s = %v, want invalid_argument", name, err)
		}
	}
	for _, attempt := range []string{"", "not an ID", uuid.NewString(), childs} {
		_, err := w.attempts.ReportProblem(l.ctx, taskReport(l.adult, attempt))
		refusedAs(t, err, connect.CodeNotFound, v1.Cause_CAUSE_NOT_FOUND)
	}
	if n := w.id(t, `SELECT count(*)::text FROM problem_reports`); n != "0" || len(w.lines(logging.EventTaskReported)) != 0 {
		t.Errorf("%s reports kept of those refused, want none and no line", n)
	}
}

// A task is reported for every reason of the contract, each a word the log
// takes; when its attempt has closed, the task is stopped or the image no
// longer holds its package, too, at the version the attempt went on.
func TestATaskIsReportedForEveryReasonAndInEveryState(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	l := w.learner(t)
	a := w.attempt(t, l.adult, "sha256:"+strings.Repeat("0", 64), "pick")
	w.exec(t, `UPDATE attempts SET close_reason = 'left', closed_at = now() WHERE id = $1`, a)
	w.exec(t, `INSERT INTO stopped_tasks (module_id, module_version, task_id, reason) VALUES ($1, '1.0.0', 'pick', 'wrong_key')`, module)
	var kinds []v1.ProblemKind
	for n := range v1.ProblemKind_name {
		if kind := v1.ProblemKind(n); kind != v1.ProblemKind_PROBLEM_KIND_UNSPECIFIED {
			kinds = append(kinds, kind)
		}
	}
	for _, kind := range kinds {
		req := taskReport(l.adult, a)
		req.Kind, req.Text = kind, strings.Repeat("ж", 1000)
		if _, err := w.attempts.ReportProblem(l.ctx, req); err != nil {
			t.Fatalf("a report %v = %v", kind, err)
		}
		reason := strings.ToLower(strings.TrimPrefix(kind.String(), "PROBLEM_KIND_"))
		if want := `"module":"` + module + `","module_version":"1.0.0","task":"pick","reason":"` + reason + `"}`; len(w.lines(want)) != 1 {
			t.Errorf("no line of the log ends %s", want)
		}
		if !slices.Contains(logging.ReportReasons, reason) {
			t.Errorf("the log takes no reason %s", reason)
		}
	}
	if len(kinds) != len(logging.ReportReasons) {
		t.Errorf("the log takes the reasons %v, want those of %v alone", logging.ReportReasons, kinds)
	}
}
