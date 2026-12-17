package sweep_test

import (
	"slices"
	"testing"

	"github.com/altnovatrail/api/internal/logging"
)

// The daily job deletes the reports reviewed more than a year ago, and has no
// step of the scans of forms: a parent's consent is the owner's mark.
func TestThePassDeletesTheReportsPastTheirTerm(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	for _, reviewed := range []string{"now() - interval '366 days'", "now() - interval '1 day'", "NULL"} {
		if _, err := w.pool.Exec(t.Context(), `INSERT INTO problem_reports (reply, words, kind, text, created_at, reviewed_at)
			VALUES ('correct_answer', 'w', 'other', '', now() - interval '400 days', `+reviewed+`)`); err != nil {
			t.Fatal(err)
		}
	}
	report := w.run(t)
	if s := step(t, report, logging.StepProblemReports); !s.Finished || s.Done != 1 {
		t.Errorf("%+v, want the report reviewed a year ago deleted", s)
	}
	if n := w.count(t, "problem_reports"); n != 2 {
		t.Errorf("problem_reports = %d, want two", n)
	}
	if slices.Contains(logging.Steps, "consent_forms") {
		t.Errorf("the steps %v hold one of the scans of forms", logging.Steps)
	}
}
