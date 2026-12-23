package sweep_test

import (
	"slices"
	"testing"
	"time"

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

// The daily job deletes the ends of the goals older than 30 days, of a profile
// nobody reads too, and with them a goal whose month ended as long ago.
func TestThePassDeletesTheOldEndsOfTheGoals(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	now := time.Now().UTC()
	dormant := w.profile(t, w.account(t, "uid-dormant", now.AddDate(0, -6, 0)), now.AddDate(0, -6, 0), true)
	if _, err := w.pool.Exec(t.Context(), `INSERT INTO goal_ends (profile_id, area, reason, ended_at)
		VALUES ($1, 'logic', 'reached', now() - interval '31 days'), ($1, 'space', 'removed', now() - interval '29 days')`, dormant); err != nil {
		t.Fatal(err)
	}
	if _, err := w.pool.Exec(t.Context(), `INSERT INTO goals (profile_id, area, set_at, until)
		VALUES ($1, 'numbers', now() - interval '62 days', now() - interval '31 days')`, dormant); err != nil {
		t.Fatal(err)
	}
	if s := step(t, w.run(t), logging.StepGoalEnds); !s.Finished || s.Done != 2 {
		t.Errorf("%+v, want the old end and the old goal deleted", s)
	}
	if n, g := w.count(t, "goal_ends"), w.count(t, "goals"); n != 1 || g != 0 {
		t.Errorf("%d ends and %d goals left, want the end of 29 days alone", n, g)
	}
}
