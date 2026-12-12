package store_test

import (
	"io/fs"
	"os"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/altnovatrail/api/internal/store"
	"github.com/altnovatrail/api/internal/store/storetest"
)

// The migration that takes the essays away deletes every row of their own with
// its data — a submission of an essay, a stored work of an essay, a report on
// the feedback of an essay —, while a submission with a verdict, a work of
// handwriting, a report on a rung and the letter stay. Then the schema takes
// neither a work nor a report of an essay, and a letter that names no count of
// essays has 0, as the release before reads it.
func TestTheMigrationTakesTheEssaysAway(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	url := storetest.URL(t, false)
	// The migration alone, on the schema before it: the migrations after it are not this test's.
	before, with := fstest.MapFS{}, fstest.MapFS{}
	files := os.DirFS("migrations")
	entries, err := fs.ReadDir(files, ".")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.Name() < "0046" {
			data, err := fs.ReadFile(files, e.Name())
			if err != nil {
				t.Fatal(err)
			}
			with[e.Name()] = &fstest.MapFile{Data: data}
			if e.Name() < "0045" {
				before[e.Name()] = with[e.Name()]
			}
		}
	}
	if _, version, err := store.MigrateFiles(ctx, url, before); err != nil || version != 44 {
		t.Fatalf("the migrations before = %d, %v; want 44", version, err)
	}
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)

	profile := ownerProfile(t, pool, account(t, pool), time.Now())
	attempt := func(task string) string {
		var choice, id string
		if err := pool.QueryRow(ctx, `INSERT INTO engine_choices (profile_id, kind, module_id, task_id)
			VALUES ($1, 'task', 'example/m', $2) RETURNING id`, profile, task).Scan(&choice); err != nil {
			t.Fatal(err)
		}
		if err := pool.QueryRow(ctx, `INSERT INTO attempts (profile_id, package_digest, module_id, module_version,
				module_format_version, module_kit_version, task_id, seed, choice_id, closed_at, close_reason)
			VALUES ($1, 'sha256:' || repeat('a', 64), 'example/m', '0.1.0', '0.4', 'v0.3.0', $2, 7, $3, now(), 'left')
			RETURNING id`, profile, task, choice).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	written, sheet := attempt("story"), attempt("sum")
	for _, row := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO submissions (profile_id, attempt_id, number, answer, essay_end, marks, words_source)
			VALUES ($1, $2, 1, '\x07', 'feedback', ARRAY['met', 'not_assessed'], 'model'),
				($1, $2, 2, '\x08', 'unreadable', NULL, NULL)`, []any{profile, written}},
		{`INSERT INTO submissions (profile_id, attempt_id, number, answer, observation) VALUES ($1, $2, 1, '\x09', '\x0a')`, []any{profile, sheet}},
		{`INSERT INTO works (profile_id, attempt_id, kind, size_bytes, work, stored_at)
			VALUES ($1, $2, 'essay', 1, '\x01', now()), ($1, $3, 'handwriting', 1, '\x02', now())`, []any{profile, written, sheet}},
		{`INSERT INTO problem_reports (profile_id, attempt_id, reply, words, kind, text, created_at)
			VALUES ($1, $2, 'essay_feedback', 'Synthetic feedback.', 'unclear', '', now())`, []any{profile, written}},
		{`INSERT INTO problem_reports (profile_id, attempt_id, reply, rung, words, kind, text, created_at)
			VALUES ($1, $2, 'rung', 1, 'A synthetic rung.', 'wrong', '', now())`, []any{profile, sheet}},
		{`INSERT INTO portrait_letters (profile_id, written_at, language, paragraphs, books, task_count, essay_count)
			VALUES ($1, now(), 'en', '[[], [], []]', '[]', 3, 1)`, []any{profile}},
	} {
		if _, err := pool.Exec(ctx, row.sql, row.args...); err != nil {
			t.Fatalf("%s: %v", row.sql, err)
		}
	}

	if applied, version, err := store.MigrateFiles(ctx, url, with); err != nil || applied != 1 || version != 45 {
		t.Fatalf("the migration = %d at %d, %v; want one, at 45", applied, version, err)
	}
	for _, check := range []struct {
		what, sql, want string
	}{
		{"the submissions", `SELECT string_agg(attempt_id::text || ' ' || number, ',') FROM submissions`, sheet + " 1"},
		{"the works", `SELECT string_agg(kind, ',') FROM works`, "handwriting"},
		{"the reports", `SELECT string_agg(reply, ',') FROM problem_reports`, "rung"},
		{"the letters", `SELECT string_agg(task_count::text, ',') FROM portrait_letters`, "3"},
	} {
		var got *string
		if err := pool.QueryRow(ctx, check.sql).Scan(&got); err != nil || got == nil || *got != check.want {
			t.Errorf("%s after the migration = %v, %v; want %q", check.what, got, err, check.want)
		}
	}
	var count int
	if err := pool.QueryRow(ctx, `SELECT essay_count FROM portrait_letters`).Scan(&count); err != nil || count != 1 {
		t.Errorf("the letter's count of essays after the migration = %d, %v; want its own", count, err)
	}
	if _, err := pool.Exec(ctx, `DELETE FROM portrait_letters WHERE profile_id = $1`, profile); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `INSERT INTO portrait_letters (profile_id, written_at, language, paragraphs, books, task_count)
		VALUES ($1, now(), 'en', '[[], [], []]', '[]', 4) RETURNING essay_count`, profile).Scan(&count); err != nil || count != 0 {
		t.Errorf("the count of essays of a letter that names none = %d, %v; want 0", count, err)
	}
	for _, sql := range []string{
		`INSERT INTO works (profile_id, attempt_id, kind, size_bytes, work, stored_at) VALUES ($1, $2, 'essay', 1, '\x01', now())`,
		`INSERT INTO problem_reports (profile_id, attempt_id, reply, words, kind, text, created_at)
			VALUES ($1, $2, 'essay_feedback', 'Synthetic feedback.', 'unclear', '', now())`,
	} {
		if _, err := pool.Exec(ctx, sql, profile, written); err == nil {
			t.Errorf("%s: taken after the migration", sql)
		}
	}
}
