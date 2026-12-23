package main

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/altnovatrail/api/internal/store/storetest"
)

// A parent's consent is the owner's mark, with no form for an operator to
// check: api has no command consents.
func TestNoCommandJudgesTheForms(t *testing.T) {
	t.Parallel()

	if code, _, stderr := runCommand(t.Context(), nil, "consents", "list"); code != exitUsage || !strings.Contains(stderr, `unknown command "consents"`) {
		t.Errorf("consents list = %d, %q; want an unknown command", code, stderr)
	}
}

// The operator lists the reports not reviewed, with what each says, and marks
// one reviewed; one reviewed already is said so and exits 1.
func TestTheOperatorReviewsTheReports(t *testing.T) {
	t.Parallel()

	url := storetest.URL(t, true)
	conn, err := pgx.Connect(t.Context(), url)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	var id string
	if err := conn.QueryRow(t.Context(), `INSERT INTO problem_reports (reply, rung, words, kind, text, created_at)
		VALUES ('rung', 2, 'The words of the rung.', 'harmful', 'What we saw.', now()) RETURNING id`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	environ := []string{"API_DATABASE_URL=" + url}
	code, stdout, stderr := runCommand(t.Context(), environ, "reports", "list")
	if code != exitOK || !strings.HasPrefix(stdout, id+"\t") || !strings.Contains(stdout, "rung 2\tharmful") ||
		!strings.Contains(stdout, `"The words of the rung."`) || !strings.Contains(stdout, `"What we saw."`) {
		t.Fatalf("reports list = %d, %q; want the report", code, stdout)
	}
	if !strings.Contains(stderr, "CyberTipline") || !strings.Contains(stderr, "emergency services") {
		t.Errorf("reports list says on stderr %q; want what does not wait for the review", stderr)
	}
	if code, stdout, _ := runCommand(t.Context(), environ, "reports", "review", id); code != exitOK || stdout != id+" reviewed\n" {
		t.Errorf("reports review = %d, %q", code, stdout)
	}
	if code, stdout, _ := runCommand(t.Context(), environ, "reports", "review", id); code != exitFailure || !strings.Contains(stdout, "no report") {
		t.Errorf("a second review = %d, %q; want 1 and no report", code, stdout)
	}
	if code, stdout, stderr := runCommand(t.Context(), environ, "reports", "list"); code != exitOK || stdout != "" || stderr != "" {
		t.Errorf("reports list after = %d, %q, %q; want nothing", code, stdout, stderr)
	}
}

func TestTheOperatorsCommandsRefuseWhatTheyMayNotDo(t *testing.T) {
	t.Parallel()

	url := "API_DATABASE_URL=" + storetest.URL(t, true)
	missing := "API_DATABASE_URL=" + strings.Replace(storetest.URL(t, false), "/test_", "/missing_", 1)
	for _, tc := range []struct {
		environ []string
		args    []string
		exit    int
		says    string
	}{
		{[]string{url}, []string{"reports", "review"}, exitUsage, "list or review"},
		{[]string{url}, []string{"reports", "review", "nope"}, exitUsage, "no ID of a report"},
		{nil, []string{"reports", "list"}, exitFailure, "API_DATABASE_URL"},
		{[]string{missing}, []string{"reports", "list"}, exitFailure, ""},
		{[]string{missing}, []string{"reports", "review", "00000000-0000-0000-0000-000000000000"}, exitFailure, ""},
	} {
		code, _, stderr := runCommand(t.Context(), tc.environ, tc.args...)
		if code != tc.exit || !strings.Contains(stderr, tc.says) {
			t.Errorf("%v = %d, %q; want %d and %q", tc.args, code, stderr, tc.exit, tc.says)
		}
	}
}
