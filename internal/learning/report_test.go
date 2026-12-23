package learning_test

import (
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	v1 "github.com/altnovatrail/spec/contracts/novatrail/api/v1"
	"google.golang.org/protobuf/proto"
)

// An adult reports a problem with a reply of the tutor on an attempt, open or
// closed, which is kept with its words and text to be reviewed in 3 days; a
// repeat is the same report, an opening question and an answer to a question
// are reported on a task from paper alone, and the deletion of the profile keeps it with no ID.
func TestAProblemIsReported(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	l := w.learner(t)
	a := w.begin(t, l, l.adult, "pick").GetAttemptId()
	report := func(key string, req *v1.ReportProblemRequest) (*v1.ReportProblemResponse, error) {
		req.ProfileId, req.IdempotencyKey = l.adult, key
		if req.AttemptId == "" {
			req.AttemptId = a
		}
		return w.attempts.ReportProblem(l.ctx, req)
	}
	ok := &v1.ReportProblemRequest{Reply: v1.TutorReply_TUTOR_REPLY_RUNG, Rung: 1, Words: "The words of the rung.",
		Kind: v1.ProblemKind_PROBLEM_KIND_UNCLEAR, Text: "Not clear to us."}
	before := time.Now()
	got, err := report("k-1", proto.Clone(ok).(*v1.ReportProblemRequest))
	if err != nil || got.GetReportId() == "" || got.GetReviewBy().AsTime().Sub(before) < 71*time.Hour {
		t.Fatalf("ReportProblem = %v, %v; want a report to be reviewed in 3 days", got, err)
	}
	if again, err := report("k-1", proto.Clone(ok).(*v1.ReportProblemRequest)); err != nil || again.GetReportId() != got.GetReportId() {
		t.Errorf("the repeat = %v, %v; want the same report", again, err)
	}
	other := proto.Clone(ok).(*v1.ReportProblemRequest)
	other.Kind = v1.ProblemKind_PROBLEM_KIND_WRONG
	_, err = report("k-1", other)
	refusedAs(t, err, connect.CodeInvalidArgument, v1.Cause_CAUSE_KEY_ALREADY_USED)
	if _, err := report("k-2", &v1.ReportProblemRequest{Reply: v1.TutorReply_TUTOR_REPLY_CORRECT_ANSWER, Words: "Well done.",
		Kind: v1.ProblemKind_PROBLEM_KIND_OTHER}); err != nil {
		t.Errorf("a report on the words after a correct answer = %v", err)
	}
	// The opening question is a task from paper's alone.
	var paper string
	if err := w.pool.QueryRow(t.Context(), `INSERT INTO attempts (profile_id, kind, paper_page, started_at, last_action_at)
		VALUES ($1, 'paper', 'page', now(), now()) RETURNING id`, l.adult).Scan(&paper); err != nil {
		t.Fatal(err)
	}
	if _, err := report("k-3", &v1.ReportProblemRequest{AttemptId: paper, Reply: v1.TutorReply_TUTOR_REPLY_OPENING, Words: "Where do you begin?",
		Kind: v1.ProblemKind_PROBLEM_KIND_UNCLEAR}); err != nil {
		t.Errorf("a report on an opening question = %v", err)
	}
	_, err = report("k-4", &v1.ReportProblemRequest{Reply: v1.TutorReply_TUTOR_REPLY_OPENING, Words: "Where do you begin?",
		Kind: v1.ProblemKind_PROBLEM_KIND_UNCLEAR})
	refusedAs(t, err, connect.CodeInvalidArgument, v1.Cause_CAUSE_UNSPECIFIED)
	if _, err := report("k-5", &v1.ReportProblemRequest{AttemptId: paper, Reply: v1.TutorReply_TUTOR_REPLY_ANSWER, Words: "Look at the tens.",
		Kind: v1.ProblemKind_PROBLEM_KIND_WRONG}); err != nil {
		t.Errorf("a report on an answer to a question = %v", err)
	}
	_, err = report("k-6", &v1.ReportProblemRequest{Reply: v1.TutorReply_TUTOR_REPLY_ANSWER, Words: "Look at the tens.",
		Kind: v1.ProblemKind_PROBLEM_KIND_WRONG})
	refusedAs(t, err, connect.CodeInvalidArgument, v1.Cause_CAUSE_UNSPECIFIED)
	// So are the words of a Check, which name no rung.
	if _, err := report("k-7", &v1.ReportProblemRequest{AttemptId: paper, Reply: v1.TutorReply_TUTOR_REPLY_CHECK, Words: "The tens are right.",
		Kind: v1.ProblemKind_PROBLEM_KIND_WRONG}); err != nil {
		t.Errorf("a report on a Check's words = %v", err)
	}
	_, err = report("k-8", &v1.ReportProblemRequest{Reply: v1.TutorReply_TUTOR_REPLY_CHECK, Words: "The tens are right.",
		Kind: v1.ProblemKind_PROBLEM_KIND_WRONG})
	refusedAs(t, err, connect.CodeInvalidArgument, v1.Cause_CAUSE_UNSPECIFIED)
	for _, bad := range []*v1.ReportProblemRequest{
		{Reply: v1.TutorReply_TUTOR_REPLY_CHECK, Words: "w", Kind: v1.ProblemKind_PROBLEM_KIND_WRONG, Rung: 1},
		{Reply: v1.TutorReply_TUTOR_REPLY_UNSPECIFIED, Words: "w", Kind: v1.ProblemKind_PROBLEM_KIND_WRONG},
		{Reply: v1.TutorReply_TUTOR_REPLY_RUNG, Words: "w", Kind: v1.ProblemKind_PROBLEM_KIND_UNSPECIFIED, Rung: 1},
		{Reply: v1.TutorReply_TUTOR_REPLY_RUNG, Words: "w", Kind: v1.ProblemKind_PROBLEM_KIND_WRONG},
		{Reply: v1.TutorReply_TUTOR_REPLY_CORRECT_ANSWER, Words: "w", Kind: v1.ProblemKind_PROBLEM_KIND_WRONG, Rung: 2},
		{Reply: v1.TutorReply_TUTOR_REPLY_OPENING, Words: "w", Kind: v1.ProblemKind_PROBLEM_KIND_WRONG, Rung: 1},
		{Reply: v1.TutorReply_TUTOR_REPLY_ANSWER, Words: "w", Kind: v1.ProblemKind_PROBLEM_KIND_WRONG, Rung: 1},
		{Reply: v1.TutorReply_TUTOR_REPLY_CORRECT_ANSWER, Kind: v1.ProblemKind_PROBLEM_KIND_WRONG},
		{Reply: v1.TutorReply_TUTOR_REPLY_CORRECT_ANSWER, Words: strings.Repeat("w", 4001), Kind: v1.ProblemKind_PROBLEM_KIND_WRONG},
		{Reply: v1.TutorReply_TUTOR_REPLY_CORRECT_ANSWER, Words: "w", Text: strings.Repeat("t", 1001), Kind: v1.ProblemKind_PROBLEM_KIND_WRONG},
	} {
		_, err := report("k-bad", bad)
		refusedAs(t, err, connect.CodeInvalidArgument, v1.Cause_CAUSE_UNSPECIFIED)
	}
	for _, attempt := range []string{"not an ID", "00000000-0000-0000-0000-000000000000"} {
		_, err := report("k-"+attempt, &v1.ReportProblemRequest{AttemptId: attempt, Reply: v1.TutorReply_TUTOR_REPLY_CORRECT_ANSWER,
			Words: "w", Kind: v1.ProblemKind_PROBLEM_KIND_WRONG})
		refusedAs(t, err, connect.CodeNotFound, v1.Cause_CAUSE_NOT_FOUND)
	}
	w.exec(t, `DELETE FROM profiles WHERE id = $1`, l.adult)
	var kept int
	if err := w.pool.QueryRow(t.Context(), `SELECT count(*) FROM problem_reports
		WHERE profile_id IS NULL AND attempt_id IS NULL AND words = 'The words of the rung.'`).Scan(&kept); err != nil || kept != 1 {
		t.Errorf("reports kept with no ID = %d, %v; want the first", kept, err)
	}
}

// "Something is wrong here" under the portrait's letter is a report of no
// attempt, by an adult's action at any profile, or a learning action at a
// profile of the category adult alone: a child, who reads the letter, reports
// none. Its words go up to 8000 code points; an attempt it names, an action
// of neither, a rung and words out of bounds are invalid_argument. A repeat is
// the same report, and the deletion of the profile keeps it with no ID. A
// profile with no letter is not found: there is nothing to report.
func TestAProblemWithTheLetterIsReported(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	l := w.learner(t)
	a := w.begin(t, l, l.adult, "pick").GetAttemptId()
	report := func(key, profile string, action v1.Action, change func(*v1.ReportProblemRequest)) (*v1.ReportProblemResponse, error) {
		req := &v1.ReportProblemRequest{ProfileId: profile, IdempotencyKey: key, Reply: v1.TutorReply_TUTOR_REPLY_PORTRAIT_LETTER,
			Words: strings.Repeat("w", 8000), Kind: v1.ProblemKind_PROBLEM_KIND_WRONG, Action: action}
		if change != nil {
			change(req)
		}
		return w.attempts.ReportProblem(l.ctx, req)
	}
	_, err := report("k-0", l.adult, v1.Action_ACTION_ADULT, nil)
	refusedAs(t, err, connect.CodeNotFound, v1.Cause_CAUSE_NOT_FOUND)
	w.exec(t, `INSERT INTO portrait_letters (profile_id, written_at, language, paragraphs, books, task_count)
		SELECT id, now(), 'en', '[[{"text": "One."}], [{"text": "Two."}], [{"text": "Three."}]]', '[]', 12 FROM profiles WHERE id IN ($1, $2)`, l.adult, l.child)
	got, err := report("k-1", l.adult, v1.Action_ACTION_LEARNING, nil)
	if err != nil || got.GetReportId() == "" {
		t.Fatalf("the adult learner's report of their letter = %v, %v", got, err)
	}
	if again, err := report("k-1", l.adult, v1.Action_ACTION_LEARNING, nil); err != nil || again.GetReportId() != got.GetReportId() {
		t.Errorf("the repeat = %v, %v; want the same report", again, err)
	}
	if _, err := report("k-2", l.child, v1.Action_ACTION_ADULT, nil); err != nil {
		t.Errorf("an adult's report of a child's letter = %v", err)
	}
	if _, err := report("k-3", l.adult, v1.Action_ACTION_ADULT, nil); err != nil {
		t.Errorf("an adult's report of the adult profile's letter = %v", err)
	}
	_, err = report("k-4", l.child, v1.Action_ACTION_LEARNING, nil)
	refusedAs(t, err, connect.CodePermissionDenied, v1.Cause_CAUSE_UNSPECIFIED)
	for name, change := range map[string]func(*v1.ReportProblemRequest){
		"an attempt":       func(r *v1.ReportProblemRequest) { r.AttemptId = a },
		"no action":        func(r *v1.ReportProblemRequest) { r.Action = v1.Action_ACTION_UNSPECIFIED },
		"a rung":           func(r *v1.ReportProblemRequest) { r.Rung = 1 },
		"no words":         func(r *v1.ReportProblemRequest) { r.Words = "" },
		"8001 code points": func(r *v1.ReportProblemRequest) { r.Words = strings.Repeat("ж", 8001) },
	} {
		if _, err := report("k-bad", l.adult, v1.Action_ACTION_ADULT, change); connect.CodeOf(err) != connect.CodeInvalidArgument {
			t.Errorf("a report with %s = %v, want invalid_argument", name, err)
		}
	}
	// The words of a reply of an attempt stay up to 4000 code points.
	_, err = w.attempts.ReportProblem(l.ctx, &v1.ReportProblemRequest{ProfileId: l.adult, IdempotencyKey: "k-5", AttemptId: a,
		Reply: v1.TutorReply_TUTOR_REPLY_CORRECT_ANSWER, Words: strings.Repeat("w", 4001), Kind: v1.ProblemKind_PROBLEM_KIND_WRONG,
		Action: v1.Action_ACTION_ADULT})
	refusedAs(t, err, connect.CodeInvalidArgument, v1.Cause_CAUSE_UNSPECIFIED)
	w.exec(t, `DELETE FROM profiles WHERE id = $1`, l.adult)
	var kept int
	if err := w.pool.QueryRow(t.Context(), `SELECT count(*) FROM problem_reports
		WHERE reply = 'portrait_letter' AND profile_id IS NULL AND attempt_id IS NULL AND char_length(words) = 8000`).Scan(&kept); err != nil || kept != 2 {
		t.Errorf("reports of the letter kept with no ID = %d, %v; want the adult profile's two", kept, err)
	}
}
