package store_test

import (
	"io/fs"
	"os"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/altnovatrail/api/internal/store"
	"github.com/altnovatrail/api/internal/store/storetest"
)

// The migration that drops what no code reads keeps every row that names it,
// but a submission of an essay, which goes, and leaves the columns and the table
// a release still serving reads. While the table of the scans names one, it
// stops and changes nothing.
func TestTheMigrationDropsTheDeadColumns(t *testing.T) {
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
		if e.Name() < "0051" {
			data, err := fs.ReadFile(files, e.Name())
			if err != nil {
				t.Fatal(err)
			}
			with[e.Name()] = &fstest.MapFile{Data: data}
			if e.Name() < "0050" {
				before[e.Name()] = with[e.Name()]
			}
		}
	}
	if _, version, err := store.MigrateFiles(ctx, url, before); err != nil || version != 49 {
		t.Fatalf("the migrations before = %d, %v; want 49", version, err)
	}
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)

	id := account(t, pool)
	owner := ownerProfile(t, pool, id, time.Now())
	var choice, attempt, consent string
	for _, row := range []struct {
		into *string
		sql  string
		args []any
	}{
		{&choice, `INSERT INTO engine_choices (profile_id, kind, module_id, task_id, reason_code, goal_skill)
			VALUES ($1, 'task', 'example/m', 'sum', 11, 'example/m/skill/a') RETURNING id`, []any{owner}},
		{&attempt, `INSERT INTO attempts (profile_id, package_digest, module_id, module_version, module_format_version,
				module_kit_version, task_id, seed, choice_id, step_techniques_at)
			VALUES ($1, 'sha256:' || repeat('a', 64), 'example/m', '0.1.0', '0.4', 'v0.3.0', 'sum', 7, $2, now()) RETURNING id`,
			[]any{owner, &choice}},
		{&consent, `INSERT INTO consents (account_id, subject, state, age_category, country, giver, request_code, form_state)
			VALUES ($1, 'child', 'waiting', 'under_13', 'US', 'parent', 'ABCDE-FGHJK', 'sent') RETURNING id`, []any{id}},
	} {
		if err := pool.QueryRow(ctx, row.sql, row.args...).Scan(row.into); err != nil {
			t.Fatalf("%s: %v", row.sql, err)
		}
	}
	for _, row := range []struct {
		sql  string
		args []any
	}{
		{`UPDATE profiles SET default_mode = 'self' WHERE id = $1`, []any{owner}},
		{`INSERT INTO submissions (profile_id, attempt_id, number, answer, essay_end, marks, words_source)
			VALUES ($1, $2, 1, '\x07', 'feedback', ARRAY['met'], 'model')`, []any{owner, attempt}},
		{`INSERT INTO submissions (profile_id, attempt_id, number, answer, observation) VALUES ($1, $2, 2, '\x09', '\x0a')`,
			[]any{owner, attempt}},
		{`INSERT INTO portrait_letters (profile_id, written_at, language, paragraphs, books, task_count, essay_count)
			VALUES ($1, now(), 'en', '[[], [], []]', '[]', 3, 1)`, []any{owner}},
		{`INSERT INTO consent_forms (object, consent_id, media_type, sent_at) VALUES ('synthetic-scan', $1, 'image/png', now())`,
			[]any{consent}},
	} {
		if _, err := pool.Exec(ctx, row.sql, row.args...); err != nil {
			t.Fatalf("%s: %v", row.sql, err)
		}
	}
	// The columns of every table, "table.column", in order.
	columns := func() []string {
		rows, err := pool.Query(ctx, `SELECT table_name || '.' || column_name FROM information_schema.columns
			WHERE table_schema = 'public' ORDER BY 1`)
		if err != nil {
			t.Fatal(err)
		}
		names, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		return names
	}
	was := columns()

	if _, _, err := store.MigrateFiles(ctx, url, with); err == nil || !strings.Contains(err.Error(), "consent_forms still names scans") {
		t.Fatalf("the migration with a scan named = %v, want it stopped by the scan", err)
	}
	if now := columns(); !slices.Equal(now, was) || count(t, pool, "submissions") != 2 {
		t.Fatal("the migration stopped by a scan changed the schema or the rows")
	}
	if _, err := pool.Exec(ctx, `DELETE FROM consent_forms`); err != nil {
		t.Fatal(err)
	}

	if applied, version, err := store.MigrateFiles(ctx, url, with); err != nil || applied != 1 || version != 50 {
		t.Fatalf("the migration = %d at %d, %v; want one, at 50", applied, version, err)
	}
	// Exactly these went, and nothing beside them.
	now := columns()
	gone := slices.DeleteFunc(slices.Clone(was), func(c string) bool { return slices.Contains(now, c) })
	want := []string{"attempts.step_techniques_at", "consent_forms.consent_id", "consent_forms.keep_until", "consent_forms.media_type",
		"consent_forms.object", "consent_forms.sent_at", "consents.form_state", "consents.request_code", "portrait_letters.essay_count",
		"profiles.ask_before_showing", "profiles.default_mode", "submissions.essay_end", "submissions.marks", "submissions.words_source"}
	slices.Sort(gone)
	if !slices.Equal(gone, want) || len(now) != len(was)-len(want) {
		t.Errorf("the migration dropped %v, want %v", gone, want)
	}
	for _, check := range []struct {
		what, sql, want string
	}{
		{"the submissions", `SELECT string_agg(number::text, ',') FROM submissions`, "2"},
		{"the profiles", `SELECT string_agg(pseudonym, ',') FROM profiles`, "Owl"},
		{"the attempts", `SELECT string_agg(task_id, ',') FROM attempts`, "sum"},
		{"the letters", `SELECT string_agg(task_count::text, ',') FROM portrait_letters`, "3"},
		{"the consents", `SELECT string_agg(giver || ' ' || state, ',') FROM consents`, "parent waiting"},
		{"the goal's skills", `SELECT string_agg(goal_skill, ',') FROM engine_choices`, "example/m/skill/a"},
		{"the functions of the dead", `SELECT count(*)::text FROM pg_proc WHERE proname = 'consent_form_kept'`, "0"},
	} {
		var got *string
		if err := pool.QueryRow(ctx, check.sql).Scan(&got); err != nil || got == nil || *got != check.want {
			t.Errorf("%s after the migration = %v, %v; want %q", check.what, got, err, check.want)
		}
	}
	if tag, err := pool.Exec(ctx, `DELETE FROM consents WHERE id = $1`, consent); err != nil || tag.RowsAffected() != 1 {
		t.Errorf("a consent deleted after the migration = %v, %v; want it gone", tag, err)
	}
}
