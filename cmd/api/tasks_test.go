package main

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/altnovatrail/api/internal/packages"
	"github.com/altnovatrail/api/internal/packages/packagestest"
	"github.com/altnovatrail/api/internal/store/storetest"
)

// leftImage is the digest of the versions of example/choices that left the
// window, which the index names and the image does not hold.
const leftImage = "sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"

// shop is a database of api with learners' work on the module example/choices,
// and the environment of api tasks on it. Every ID in it is synthetic.
type shop struct {
	pool    *pgxpool.Pool
	environ []string
	// first and second are the digests of the versions 1.0.0 and 1.1.0; the
	// second has no task parity.
	first, second string
	profiles      []string
	ids           []string
}

// newShop is the shop of an index that withdraws tasks of 1.0.0, apples when none
// are given.
func newShop(t *testing.T, withdrawn ...map[string]string) *shop {
	t.Helper()
	tasks := map[string]string{"apples": "answer_leak"}
	if len(withdrawn) > 0 {
		tasks = withdrawn[0]
	}
	first := packagestest.Own(t, "choices")
	second := packagestest.OwnEdited(t, "choices", "1.1.0", func(path string, data []byte) []byte {
		if path == "tasks/parity.yaml" {
			return nil
		}
		return data
	})
	entries := []packagestest.Entry{
		{Pkg: first, Release: "v0.1.0", WithdrawnTasks: tasks},
		{Pkg: second, Release: "v0.1.1"},
		{ID: "example/choices", Version: "0.9.0", Format: "0.3", Digest: leftImage, Release: "v0.0.9"},
		{ID: "example/choices", Version: "0.8.0", Format: "0.3", Digest: leftImage, Release: "v0.0.8"},
	}
	set := packagestest.Set(t, entries...)
	pin := `{"release":"` + set.Release + `","index":"` + string(packagestest.DigestOf(packagestest.Index(t, entries...))) + `"}`
	if err := os.WriteFile(filepath.Join(set.Dir, packages.PinFile), []byte(pin), 0o444); err != nil {
		t.Fatal(err)
	}
	url := storetest.URL(t, true)
	pool, err := pgxpool.New(t.Context(), url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	s := &shop{pool: pool, first: string(first.Digest), second: string(second.Digest),
		environ: []string{"API_DATABASE_URL=" + url, "API_PACKAGES_DIR=" + set.Dir, "API_PACKAGES_LOCAL=1"}}
	account := s.id(t, `INSERT INTO accounts (auth_uid, last_request_on) VALUES ('uid-shop', now()) RETURNING id`)
	for range 4 {
		s.profiles = append(s.profiles, s.id(t, `INSERT INTO profiles (account_id, owner, pseudonym, age_category, country, voicing_enabled, active_on)
			VALUES ($1, false, 'Owl', 'under_13', 'US', false, now()) RETURNING id`, account))
	}
	return s
}

func (s *shop) id(t *testing.T, sql string, args ...any) string {
	t.Helper()
	var id string
	if err := s.pool.QueryRow(t.Context(), sql, args...).Scan(&id); err != nil {
		t.Fatal(err)
	}
	s.ids = append(s.ids, id)
	return id
}

func (s *shop) exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	if _, err := s.pool.Exec(t.Context(), sql, args...); err != nil {
		t.Fatal(err)
	}
}

func (s *shop) count(t *testing.T, sql string, args ...any) int {
	t.Helper()
	var n int
	if err := s.pool.QueryRow(t.Context(), `SELECT count(*) FROM `+sql, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// attempt makes an open attempt of the profile on the task at the version, of
// the run's segment 4 when run is not empty.
func (s *shop) attempt(t *testing.T, profile, task, version, digest, run string) string {
	t.Helper()
	const columns = `INSERT INTO attempts (profile_id, package_digest, module_id, module_version, module_format_version,
		module_kit_version, task_id, seed, `
	if run != "" {
		return s.id(t, columns+`lesson_run_id, segment) VALUES ($1, $2, 'example/choices', $3, '0.4', 'v0.3.0', $4, 1, $5, 4) RETURNING id`,
			profile, digest, version, task, run)
	}
	choice := s.id(t, `INSERT INTO engine_choices (profile_id, kind, module_id, task_id)
		VALUES ($1, 'task', 'example/choices', $2) RETURNING id`, profile, task)
	return s.id(t, columns+`choice_id) VALUES ($1, $2, 'example/choices', $3, '0.4', 'v0.3.0', $4, 1, $5) RETURNING id`,
		profile, digest, version, task, choice)
}

// closed makes an attempt closed "correct", with its evidence in the journal.
func (s *shop) closed(t *testing.T, profile, task, version, digest string) {
	t.Helper()
	id := s.attempt(t, profile, task, version, digest, "")
	s.exec(t, `UPDATE attempts SET close_reason = 'correct', closed_at = now() WHERE id = $1`, id)
	s.exec(t, `INSERT INTO evidence (profile_id, seq, attempt_id, package_digest, module_id, evidence)
		SELECT $1, coalesce(max(seq), 0) + 1, $2, $3, 'example/choices', '\x04' FROM evidence WHERE profile_id = $1`, profile, id, digest)
}

func (s *shop) reason(t *testing.T, attempt string) string {
	t.Helper()
	var reason string
	if err := s.pool.QueryRow(t.Context(), `SELECT coalesce(close_reason, 'open') FROM attempts WHERE id = $1`, attempt).Scan(&reason); err != nil {
		t.Fatal(err)
	}
	return reason
}

// tasks runs api tasks with args, and holds its output to telling of nobody.
func (s *shop) tasks(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	code, stdout, stderr := runCommand(t.Context(), s.environ, append([]string{"tasks"}, args...)...)
	if named := regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-`).FindString(stdout + stderr); named != "" {
		t.Errorf("tasks %v names an ID: %q, %q", args, stdout, stderr)
	}
	for _, never := range append([]string{"Owl", "uid-shop"}, s.ids...) {
		if strings.Contains(stdout+stderr, never) {
			t.Errorf("tasks %v names %s: %q, %q", args, never, stdout, stderr)
		}
	}
	return code, stdout, stderr
}

// says fails for each line that out does not have whole.
func says(t *testing.T, out string, lines ...string) {
	t.Helper()
	for _, line := range lines {
		if !strings.Contains("\n"+out, "\n"+line+"\n") {
			t.Errorf("the output has no line %q:\n%s", line, out)
		}
	}
}

// Without -confirm the command counts what the stop would change, by the
// versions that held the task — one that left the image by the attempts on it —,
// and writes nothing. With it the versions are stopped and the open attempts,
// of a module and on the sheet, closed "task_stopped" while the lesson run goes
// on; a second run says so and counts nothing twice.
func TestTheOperatorStopsATask(t *testing.T) {
	t.Parallel()

	s := newShop(t)
	// Another task of the skill comparing is stopped, so that pairs is the last one
	// for a learner who is no adult.
	s.exec(t, `INSERT INTO stopped_tasks (module_id, module_version, task_id, reason) VALUES ('example/choices', '1.0.0', 'greater', 'answer_leak')`)
	s.closed(t, s.profiles[0], "pairs", "0.9.0", leftImage)
	s.closed(t, s.profiles[0], "pairs", "1.0.0", s.first)
	s.closed(t, s.profiles[1], "pairs", "1.1.0", s.second)
	s.closed(t, s.profiles[1], "pick", "1.1.0", s.second)
	engines := s.attempt(t, s.profiles[0], "pairs", "1.0.0", s.first, "")
	run := s.id(t, `INSERT INTO lesson_runs (profile_id, lesson_id, module_id, module_version, package_digest, choice_id, last_action_at)
		VALUES ($1, 'example/choices/lesson/basics', 'example/choices', '1.1.0', $2, $3, now()) RETURNING id`, s.profiles[1], s.second,
		s.id(t, `INSERT INTO engine_choices (profile_id, kind, module_id, lesson_id)
			VALUES ($1, 'lesson', 'example/choices', 'basics') RETURNING id`, s.profiles[1]))
	lessons := s.attempt(t, s.profiles[1], "pairs", "1.1.0", s.second, run)
	sheet := s.id(t, `INSERT INTO attempts (profile_id, kind, paper_page, started_at, last_action_at, sheet_module, sheet_task)
		VALUES ($1, 'paper', 'page', now(), now(), 'example/choices', 'pairs') RETURNING id`, s.profiles[1])
	other := s.attempt(t, s.profiles[2], "pick", "1.1.0", s.second, "")

	stop := []string{"stop", "-module=example/choices", "-task=pairs", "-reason=wrong_key"}
	code, stdout, stderr := s.tasks(t, stop...)
	if code != exitOK || stderr != "" {
		t.Fatalf("a dry run = %d, %q, %q", code, stdout, stderr)
	}
	changes := []string{
		"task pairs of example/choices, for wrong_key, at 0.9.0, 1.0.0, 1.1.0",
		"version 0.9.0 is no longer in the image, and there are attempts of the task on it",
		"open attempts to close with no verdict: 3, 1 of them on the sheet, of 2 profiles",
		"closed attempts that will count no more: 3, with 3 pieces of evidence, of 2 profiles",
		"lesson basics goes on past the task: 1 open runs",
		"skill comparing has no other task for under_13: it counts as passed, and the skills after it open",
	}
	says(t, stdout, append(changes, "nothing is changed: -confirm stops the task, and no command takes a stop back")...)
	if n := s.count(t, "stopped_tasks"); n != 1 || s.reason(t, engines) != "open" || s.reason(t, sheet) != "open" {
		t.Fatalf("a dry run left %d stops and the attempts %s, %s; want nothing changed", n, s.reason(t, engines), s.reason(t, sheet))
	}

	code, stdout, stderr = s.tasks(t, append(stop, "-confirm")...)
	if code != exitOK {
		t.Fatalf("the stop = %d, %q, %q", code, stdout, stderr)
	}
	says(t, stdout, append(changes, "the task is stopped, and is given to nobody from the next request",
		"open attempts of stopped tasks closed: 3, failed: 0")...)
	if !strings.Contains(stderr, `"step":"stopped_attempts","done":3`) {
		t.Errorf("the log = %q, want the step of the pass", stderr)
	}
	if n := s.count(t, "stopped_tasks WHERE task_id = 'pairs' AND reason = 'wrong_key' AND module_version IN ('0.9.0', '1.0.0', '1.1.0')"); n != 3 {
		t.Errorf("%d versions are stopped, want the three", n)
	}
	for name, attempt := range map[string]string{"the engine's": engines, "the lesson's": lessons, "the sheet's": sheet} {
		if got := s.reason(t, attempt); got != "task_stopped" {
			t.Errorf("%s attempt is %s, want task_stopped", name, got)
		}
	}
	if s.reason(t, other) != "open" || s.count(t, "lesson_runs WHERE ended_at IS NULL") != 1 || s.count(t, "evidence") != 4 {
		t.Error("the attempt of another task closed, the lesson run ended or evidence was written; want each as it was")
	}

	code, stdout, _ = s.tasks(t, append(stop, "-confirm")...)
	if code != exitOK || strings.Count(stdout, "stopped already at ") != 3 {
		t.Errorf("a second stop = %d, %q; want 0 and each version stopped already", code, stdout)
	}
	says(t, stdout, "open attempts to close with no verdict: 0, 0 of them on the sheet, of 0 profiles",
		"closed attempts that will count no more: 0, with 0 pieces of evidence, of 0 profiles",
		"the task was stopped already", "open attempts of stopped tasks closed: 0, failed: 0")
	if n := s.count(t, "stopped_tasks"); n != 4 {
		t.Errorf("%d stops after the second, want 4", n)
	}
}

// The stop holds when the pass after it fails on an attempt: the command exits
// 1, and run again closes what was left.
func TestAStopCutShortIsFinishedByAnother(t *testing.T) {
	t.Parallel()

	s := newShop(t)
	stays := s.attempt(t, s.profiles[0], "pick", "1.1.0", s.second, "")
	closes := s.attempt(t, s.profiles[1], "pick", "1.1.0", s.second, "")
	s.exec(t, `CREATE FUNCTION stuck() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'stuck'; END $$`)
	s.exec(t, `CREATE TRIGGER stuck BEFORE UPDATE ON attempts FOR EACH ROW WHEN (OLD.id = '`+stays+`') EXECUTE FUNCTION stuck()`)

	stop := []string{"stop", "-module=example/choices", "-task=pick", "-reason=answer_leak", "-confirm"}
	code, stdout, stderr := s.tasks(t, stop...)
	if code != exitFailure || !strings.Contains(stderr, `"moment":"tasks","step":"stopped_attempts"`) {
		t.Errorf("a stop whose pass fails = %d, %q; want 1 and the failure logged", code, stderr)
	}
	says(t, stdout, "closed attempts stay as they are", "open attempts of stopped tasks closed: 1, failed: 1",
		"the stop holds, but not every open attempt is closed: run the same command again")
	if s.count(t, "stopped_tasks") != 2 || s.reason(t, stays) != "open" || s.reason(t, closes) != "task_stopped" {
		t.Fatalf("%d stops, the attempts %s and %s; want the stop and one closed", s.count(t, "stopped_tasks"), s.reason(t, stays), s.reason(t, closes))
	}

	s.exec(t, `DROP TRIGGER stuck ON attempts`)
	code, stdout, _ = s.tasks(t, stop...)
	says(t, stdout, "the task was stopped already", "open attempts of stopped tasks closed: 1, failed: 0")
	if code != exitOK || s.reason(t, stays) != "task_stopped" {
		t.Errorf("the stop run again = %d, the attempt %s; want 0 and task_stopped", code, s.reason(t, stays))
	}
}

// The versions named are the ones the work stops counting at: the operator is
// told of one the index does not name, of one that left the image, and of one
// left out.
func TestAStopOfTheVersionsNamed(t *testing.T) {
	t.Parallel()

	s := newShop(t)
	s.closed(t, s.profiles[0], "pick", "1.0.0", s.first)
	s.closed(t, s.profiles[0], "pick", "1.1.0", s.second)
	code, stdout, stderr := s.tasks(t, "stop", "-module=example/choices", "-task=pick", "-reason=wrong_key",
		"-version=2.0.0", "-version=1.0.0", "-version=0.8.0", "-version=1.0.0", "-confirm")
	if code != exitOK {
		t.Fatalf("the stop = %d, %q, %q", code, stdout, stderr)
	}
	says(t, stdout, "task pick of example/choices, for wrong_key, at 0.8.0, 1.0.0, 2.0.0",
		"warning: the index of modules v9.0.0 names no version 2.0.0",
		"warning: version 0.8.0 is no longer in the image, and no attempt says that it had the task",
		"version 1.1.0 has the task too and is not named: the work on it there still counts",
		"closed attempts that will count no more: 1, with 1 pieces of evidence, of 1 profiles")
	if n := s.count(t, "stopped_tasks WHERE module_version IN ('0.8.0', '1.0.0', '2.0.0')"); n != 3 || s.count(t, "stopped_tasks") != 3 {
		t.Errorf("%d versions are stopped, want the three named", n)
	}
	// The work at a version stopped already does not count, whether it is named again
	// or not.
	if _, stdout, _ := s.tasks(t, "stop", "-module=example/choices", "-task=pick", "-reason=wrong_key", "-version=1.1.0"); strings.Contains(stdout, "is not named") {
		t.Errorf("the stop of the version left = %q, want no note of those stopped", stdout)
	}
}

// What there is none of is refused, and nothing is written.
func TestAStopOfWhatThereIsNotIsRefused(t *testing.T) {
	t.Parallel()

	s := newShop(t)
	for name, tc := range map[string]struct {
		args []string
		says string
	}{
		"a module":  {[]string{"-module=example/none", "-task=pick"}, "names no module example/none"},
		"a task":    {[]string{"-module=example/choices", "-task=none"}, "no version of example/choices in the image has a task none"},
		"a version": {[]string{"-module=example/choices", "-task=parity", "-version=1.1.0"}, "version 1.1.0 of example/choices has no task parity"},
	} {
		code, stdout, stderr := s.tasks(t, append([]string{"stop", "-reason=wrong_key", "-confirm"}, tc.args...)...)
		if code != exitFailure || stdout != "" || !strings.HasPrefix(stderr, "api: nothing is changed: ") || !strings.Contains(stderr, tc.says) {
			t.Errorf("%s = %d, %q, %q; want 1 and %q", name, code, stdout, stderr, tc.says)
		}
	}
	if n := s.count(t, "stopped_tasks"); n != 0 {
		t.Errorf("%d stops are written, want none", n)
	}
}

// A task that left the module and that only an attempt on the sheet still holds
// is stopped at a version given, for the sheet keeps none.
func TestATaskOnlyTheSheetHoldsIsStoppedAtTheVersionNamed(t *testing.T) {
	t.Parallel()

	s := newShop(t)
	sheet := s.id(t, `INSERT INTO attempts (profile_id, kind, paper_page, started_at, last_action_at, sheet_module, sheet_task)
		VALUES ($1, 'paper', 'page', now(), now(), 'example/choices', 'gone') RETURNING id`, s.profiles[0])
	stop := []string{"stop", "-module=example/choices", "-task=gone", "-reason=unsuitable_content", "-confirm"}
	if code, _, stderr := s.tasks(t, stop...); code != exitFailure || !strings.Contains(stderr, "name a version that had it by -version") {
		t.Errorf("the stop with no version = %d, %q; want 1 and a version asked for", code, stderr)
	}
	if code, stdout, stderr := s.tasks(t, append(stop, "-version=0.9.0")...); code != exitOK || s.reason(t, sheet) != "task_stopped" {
		t.Errorf("the stop = %d, %q, %q, the attempt %s; want it closed", code, stdout, stderr, s.reason(t, sheet))
	}
}

// What the index withdraws counts as stopped already: the operator is told of it,
// the work it cut is not counted again, and a skill whose other tasks it withdraws
// is one the stop empties.
func TestAStopBesideAWithdrawalOfTheIndex(t *testing.T) {
	t.Parallel()

	s := newShop(t, map[string]string{"pairs": "wrong_key", "greater": "unsuitable_content"})
	s.closed(t, s.profiles[0], "pairs", "1.0.0", s.first)
	s.closed(t, s.profiles[0], "pairs", "1.1.0", s.second)
	code, stdout, stderr := s.tasks(t, "stop", "-module=example/choices", "-task=pairs", "-reason=wrong_key")
	if code != exitOK {
		t.Fatalf("a dry run = %d, %q, %q", code, stdout, stderr)
	}
	says(t, stdout, "the index of modules v9.0.0 withdraws the task already, at 1.0.0, for wrong_key",
		"closed attempts that will count no more: 1, with 1 pieces of evidence, of 1 profiles",
		"skill comparing has no other task for under_13: it counts as passed, and the skills after it open")
}

// The list counts the reports of tasks and names the stops, with whether the
// index of modules holds each for its reason, and what the index alone withdraws;
// it quotes no report.
func TestTheOperatorListsTheTasksReportedAndStopped(t *testing.T) {
	t.Parallel()

	s := newShop(t)
	code, stdout, stderr := s.tasks(t, "list")
	if want := "tasks reported, by the reason: 0\ntasks stopped, by the version and the reason: 0\n" +
		"tasks withdrawn by the index of modules v9.0.0 alone: 1\nexample/choices 1.0.0, task apples: answer_leak\n"; code != exitOK || stdout != want || stderr != "" {
		t.Errorf("the list of nothing = %d, %q, %q; want %q", code, stdout, stderr, want)
	}
	for _, row := range []string{
		`('wrong_verdict', 'My child is right.', '2026-12-20T09:00:00Z', NULL)`,
		`('wrong_verdict', '', '2026-12-21T09:00:00Z', NULL)`,
		`('unclear', '', '2026-12-19T09:00:00Z', now())`,
	} {
		s.id(t, `INSERT INTO problem_reports (reply, words, module_id, module_version, task_id, kind, text, created_at, reviewed_at)
			SELECT 'task', '', 'example/choices', '1.0.0', 'pick', r.kind, r.text, r.at::timestamptz, r.reviewed::timestamptz
			FROM (VALUES `+row+`) AS r (kind, text, at, reviewed) RETURNING id`)
	}
	s.exec(t, `INSERT INTO stopped_tasks (module_id, module_version, task_id, reason, stopped_at) VALUES
		('example/choices', '1.0.0', 'apples', 'answer_leak', '2026-12-22T09:00:00Z'),
		('example/choices', '1.0.0', 'apples', 'wrong_key', '2026-12-22T09:00:00Z'),
		('example/choices', '1.1.0', 'apples', 'answer_leak', '2026-12-22T09:00:00Z')`)
	code, stdout, stderr = s.tasks(t, "list")
	want := `tasks reported, by the reason: 2
example/choices 1.0.0, task pick: unclear, reports: 1, all reviewed, the first on 2026-12-19, the last on 2026-12-19
example/choices 1.0.0, task pick: wrong_verdict, reports: 2, 2 to review by 2026-12-23, the first on 2026-12-20, the last on 2026-12-21
tasks stopped, by the version and the reason: 3
example/choices 1.0.0, task apples: answer_leak, stopped on 2026-12-22, in the index of modules v9.0.0: yes
example/choices 1.0.0, task apples: wrong_key, stopped on 2026-12-22, in the index of modules v9.0.0: no
example/choices 1.1.0, task apples: answer_leak, stopped on 2026-12-22, in the index of modules v9.0.0: no
tasks withdrawn by the index of modules v9.0.0 alone: 0
`
	if code != exitOK || stdout != want || stderr != "" {
		t.Errorf("the list = %d, %q; want\n%s\ngot\n%s", code, stderr, want, stdout)
	}
}

// A command line the command cannot run is refused before the database is
// asked; a database with no schema is one failure of the command, logged.
func TestTasksRefusesWhatItCannotRun(t *testing.T) {
	t.Parallel()

	stop := func(more ...string) []string { return append([]string{"stop"}, more...) }
	for _, tc := range []struct {
		name string
		args []string
		exit int
		says string
	}{
		{"no action", nil, exitUsage, "give list or stop"},
		{"another action", []string{"start"}, exitUsage, "give list or stop"},
		{"help", []string{"-h"}, exitOK, "Usage: api tasks list"},
		{"help of the stop", stop("-h"), exitOK, "Usage: api tasks list"},
		{"a flag of the stop to the list", []string{"list", "-confirm"}, exitUsage, "flag provided but not defined"},
		{"an argument", []string{"list", "now"}, exitUsage, `list takes no argument "now"`},
		{"no module", stop("-task=pick", "-reason=wrong_key"), exitUsage, `-module is the ID of a module, not ""`},
		{"no task", stop("-module=example/choices", "-reason=wrong_key"), exitUsage, `-task is the ID of a task in its module, not ""`},
		{"no reason", stop("-module=example/choices", "-task=pick"), exitUsage, "-reason is wrong_key, answer_leak, unsuitable_content"},
		{"another reason", stop("-module=example/choices", "-task=pick", "-reason=dangerous_bundle"), exitUsage, `not "dangerous_bundle"`},
		{"no version", stop("-version=1.0"), exitUsage, "a version is X.Y.Z"},
		{"no configuration", []string{"list"}, exitFailure, "API_DATABASE_URL"},
	} {
		code, stdout, stderr := runCommand(t.Context(), nil, append([]string{"tasks"}, tc.args...)...)
		if code != tc.exit || stdout != "" || !strings.Contains(stderr, tc.says) {
			t.Errorf("%s: tasks = %d, %q, %q; want %d and %q", tc.name, code, stdout, stderr, tc.exit, tc.says)
		}
	}
	empty := afterEnviron(t, storetest.URL(t, false))
	for _, args := range [][]string{{"list"}, stop("-module=example/older", "-task=pick", "-reason=wrong_key")} {
		code, stdout, stderr := runCommand(t.Context(), empty, append([]string{"tasks"}, args...)...)
		if code != exitFailure || stdout != "" || !strings.Contains(stderr, `"moment":"tasks"`) || strings.Count(stderr, "\n") != 1 {
			t.Errorf("tasks %v on no schema = %d, %q, %q; want one failure logged", args, code, stdout, stderr)
		}
	}
}
