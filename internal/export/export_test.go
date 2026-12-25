package export_test

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	learnermodel "github.com/altnovatrail/learner-model"
	"github.com/altnovatrail/module-kit/modulepackage"
	"github.com/altnovatrail/spec"
	v1 "github.com/altnovatrail/spec/contracts/novatrail/api/v1"
	observationv1 "github.com/altnovatrail/spec/contracts/novatrail/observation/v1"
	paperv1 "github.com/altnovatrail/spec/contracts/novatrail/paper/v1"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/santhosh-tekuri/jsonschema/v6"
	"google.golang.org/protobuf/proto"

	"github.com/altnovatrail/api/internal/export"
	"github.com/altnovatrail/api/internal/model"
	"github.com/altnovatrail/api/internal/packages/packagestest"
	"github.com/altnovatrail/api/internal/store"
	"github.com/altnovatrail/api/internal/store/storetest"
)

func TestMain(m *testing.M) { os.Exit(storetest.Main(m)) }

// schemas is the schemas of the part export/ of spec's tag, by the file of an
// export each holds.
func schemas(t *testing.T) map[string]*jsonschema.Schema {
	t.Helper()
	compiler := jsonschema.NewCompiler()
	ids := map[string]string{}
	entries, err := fs.ReadDir(spec.Export, "schemas")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		data, err := fs.ReadFile(spec.Export, "schemas/"+e.Name())
		if err != nil {
			t.Fatal(err)
		}
		doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(data))
		if err != nil {
			t.Fatal(err)
		}
		id := doc.(map[string]any)["$id"].(string)
		if err := compiler.AddResource(id, doc); err != nil {
			t.Fatal(err)
		}
		ids[e.Name()] = id
	}
	out := map[string]*jsonschema.Schema{}
	for _, name := range []string{"account.schema.json", "profile.schema.json"} {
		s, err := compiler.Compile(ids[name])
		if err != nil {
			t.Fatal(err)
		}
		out[name] = s
	}
	return out
}

// answer is a submission's answer of one item of one slot.
func answer(wrong int32, verdict, value string) []byte {
	data, _ := proto.Marshal(&v1.SubmitWorkResponse{WrongAnswers: wrong, Items: []*v1.ItemVerdict{{Verdict: verdict,
		AnswerSlots: []*v1.AnswerSlotVerdict{{AnswerSlot: &observationv1.AnswerSlotPlace{Item: 1, Slot: 1}, Verdict: verdict, Value: &value}}}}})
	return data
}

var choices *modulepackage.Package

// The export of a profile with an attempt, its submissions, its evidence and
// its state, a lesson run, a choice, the storage of works, two stored works, a
// problem report of each kind, an adult's correction of a level — named by its correction_id
// —, a goal for the tutor and its goal set — by its goal_set_id, of no module
// and no package —, the open attempts of a page from paper, with its verdicts
// but none of its Check, and a closed one, which api keeps nothing of, and of
// its account, is api.zip whose every file passes its schema of spec's part
// export/ and keeps its rules of the layout and the .proto files. A stored work
// is written newest first, named without its bytes.
func TestTheExportPassesItsSchemas(t *testing.T) {
	t.Parallel()

	choices = packagestest.Own(t, "choices")
	set := packagestest.Set(t, packagestest.Entry{Pkg: choices, Release: "v0.1.0"})
	m, err := model.New(set, "v0.1.6")
	if err != nil {
		t.Fatal(err)
	}
	x, err := export.New(set, m)
	if err != nil {
		t.Fatal(err)
	}
	pool := storetest.DB(t)
	ctx := t.Context()
	var account, profile, consent string
	if err := pool.QueryRow(ctx, `INSERT INTO accounts (auth_uid, last_request_on, adult_stated_at, tariff) VALUES ('uid-synthetic', now(), now(), 'closed_slice') RETURNING id`).Scan(&account); err != nil {
		t.Fatal(err)
	}
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if err := store.AcceptTexts(ctx, tx, account, []store.TextRef{{ID: "privacy-policy", Version: 2}, {ID: "terms-of-use", Version: 1}}, time.Now()); err != nil {
			return err
		}
		p, err := store.CreateOwnerProfile(ctx, tx, account, store.Profile{Pseudonym: "Owl", Country: "US", VoicingSpeed: "normal"})
		profile = p.ID
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `INSERT INTO consents (account_id, subject, state, age_category, country, giver, applied, text_version,
			method, confirmed_at)
		VALUES ($1, 'child', 'confirmed', 'under_13', 'US', 'parent', 13, 2, 'owner_statement', now()) RETURNING id`, account).Scan(&consent); err != nil {
		t.Fatal(err)
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO consent_answers (profile_id, giver, text_version, consented, answered_at) VALUES
		($1, 'parent', 2, true, now() - interval '2 hours'), ($1, 'parent', 3, false, now() - interval '1 hour')`, profile)
	exec(`INSERT INTO connected_modules (profile_id, module_id, task_skill) VALUES ($1, $2, $2 || '/skill/comparing')`, profile, string(choices.View.Manifest.ID))
	var choice, attempt, run string
	if err := pool.QueryRow(ctx, `INSERT INTO engine_choices (profile_id, kind, module_id, task_id, reason_code, engine_version,
			learner_model_version, modules_release, format_window, last_seq, digests, engine_digests, age_category, pool_limited, scope_module)
		VALUES ($1, 'task', $2, 'pick', 2, 'v0.1.6', 'v0.1.4', 'v0.1.0', '0.4', 0, ARRAY[$3], ARRAY[$3], 'adult', false, $2) RETURNING id`,
		profile, string(choices.View.Manifest.ID), string(choices.Digest)).Scan(&choice); err != nil {
		t.Fatal(err)
	}
	// A choice toward the goal, among all the modules, with the item it led to.
	exec(`INSERT INTO engine_choices (profile_id, kind, module_id, task_id, reason_code, engine_version, learner_model_version,
			modules_release, format_window, last_seq, digests, engine_digests, age_category, pool_limited, goal_skill, stops)
		VALUES ($1, 'task', $2, 'pick', 11, 'v0.1.24', 'v0.1.23', 'v0.1.0', '0.6', 0, ARRAY[$3], ARRAY[$3], 'adult', false,
			$2 || '/skill/adding', 0)`, profile, string(choices.View.Manifest.ID), string(choices.Digest))
	if err := pool.QueryRow(ctx, `INSERT INTO attempts (profile_id, package_digest, module_id, module_version, module_format_version,
			module_kit_version, task_id, seed, choice_id, wrong_answers, requested_techniques_at, leading_question_at)
		VALUES ($1, $2, $3, $4, '0.4', 'v0.3.0', 'pick', 7, $5, 1, now(), now()) RETURNING id`,
		profile, string(choices.Digest), string(choices.View.Manifest.ID), string(choices.Inventory.Version), choice).Scan(&attempt); err != nil {
		t.Fatal(err)
	}
	for i, a := range [][]byte{answer(1, "not_yet", "five"), answer(1, "correct", "three and four")} {
		exec(`INSERT INTO submissions (profile_id, attempt_id, number, answer, text_language) VALUES ($1, $2, $3, $4, 'ru')`, profile, attempt, i+1, a)
	}
	exec(`INSERT INTO attempt_rungs (profile_id, attempt_id, rung, source) VALUES ($1, $2, 1, 'fallback')`, profile, attempt)
	// An attempt on a version that left the image, read by AI: an item never
	// verdicted, and an observation, with no tap.
	var gone string
	if err := pool.QueryRow(ctx, `INSERT INTO attempts (profile_id, package_digest, module_id, module_version, module_format_version,
			module_kit_version, task_id, seed, previous_attempt_id, close_reason, closed_at)
		VALUES ($1, $2, $3, '0.0.1', '0.4', 'v0.3.0', 'pick', 7, $4, 'task_stopped', now()) RETURNING id`,
		profile, "sha256:"+strings.Repeat("c", 64), string(choices.View.Manifest.ID), attempt).Scan(&gone); err != nil {
		t.Fatal(err)
	}
	observation, err := proto.Marshal(&observationv1.Observation{})
	if err != nil {
		t.Fatal(err)
	}
	unreadable, _ := proto.Marshal(&v1.SubmitWorkResponse{Items: []*v1.ItemVerdict{{Verdict: "unreadable",
		AnswerSlots: []*v1.AnswerSlotVerdict{{AnswerSlot: &observationv1.AnswerSlotPlace{Item: 1, Slot: 1}, Verdict: "unreadable", Reason: "illegible"}}}},
		Outcome: &v1.Outcome{Cause: v1.Cause_CAUSE_AI_FAILURE}})
	exec(`INSERT INTO submissions (profile_id, attempt_id, number, answer, observation) VALUES ($1, $2, 1, $3, $4)`, profile, gone, unreadable, observation)
	exec(`UPDATE attempts SET close_reason = 'correct', closed_at = now() WHERE id = $1`, attempt)
	exec(`UPDATE attempts SET grown_up_at = '2026-11-12T10:00:00Z', rungs_raised = 2 WHERE id = $1`, gone)
	exec(`INSERT INTO problem_reports (account_id, profile_id, attempt_id, reply, rung, words, kind, text, created_at)
		VALUES ($1, $2, $3, 'rung', 1, 'The words of the rung.', 'unclear', '', now())`, account, profile, attempt)
	exec(`INSERT INTO work_storage_consents (profile_id, giver, text_version, on_at, off_at) VALUES ($1, 'owner', 1, now(), now())`, profile)
	// Two stored works, the one of the attempt that left the image the newer. The
	// newer one's bytes are no message at all: the export names a work by its
	// columns and never reads them.
	for i, a := range []string{attempt, gone} {
		work, err := proto.Marshal(&v1.StoredWork{AttemptId: a, History: []byte(`[{"kind":"write","t":1}]`),
			Submissions: []*v1.WorkSubmission{{Context: []byte(`{"answer_slot":1}`), HistoryLength: 1}}, Picture: []byte("\x89PNG\r\n\x1a\n")})
		if err != nil {
			t.Fatal(err)
		}
		if a == gone {
			work = []byte("\xff")
		}
		exec(`INSERT INTO works (profile_id, attempt_id, kind, size_bytes, work, stored_at)
			VALUES ($1, $2, 'handwriting', 50, $3, now() - make_interval(mins => $4))`, profile, a, work, 1-i)
	}
	if err := pool.QueryRow(ctx, `WITH c AS (INSERT INTO engine_choices (profile_id, kind, module_id, lesson_id)
			VALUES ($1, 'lesson', $2, 'basics') RETURNING id)
		INSERT INTO lesson_runs (profile_id, lesson_id, module_id, module_version, package_digest, choice_id)
		SELECT $1, $2 || '/lesson/basics', $2, $3, $4, id FROM c RETURNING id`,
		profile, string(choices.View.Manifest.ID), string(choices.Inventory.Version), string(choices.Digest)).Scan(&run); err != nil {
		t.Fatal(err)
	}
	// An adult's correction of the level, a fact of the journal of no attempt.
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		s, err := m.Settle(ctx, tx, profile, time.Now())
		if err != nil {
			return err
		}
		_, err = m.Correct(ctx, tx, profile, s, choices, learnermodel.BandRef{Place: 1, ID: "grades-1-2"}, time.Now())
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var correction string
	if err := pool.QueryRow(ctx, `SELECT correction_id FROM evidence WHERE profile_id = $1 AND correction_id IS NOT NULL`, profile).Scan(&correction); err != nil {
		t.Fatal(err)
	}
	// A goal for the tutor set, a fact of the journal of no attempt and no module,
	// for its month; and the end of a goal before it, an hour ago.
	setAt := time.Now().UTC().Truncate(time.Second)
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		s, err := m.Settle(ctx, tx, profile, time.Now())
		if err != nil {
			return err
		}
		if err := store.EndGoal(ctx, tx, profile, store.GoalEnd{Area: "logic", Reason: store.GoalNothingLeft, EndedAt: setAt.Add(-time.Hour)}, setAt); err != nil {
			return err
		}
		if _, err = m.SetGoal(ctx, tx, profile, s, []learnermodel.GoalItem{{Area: "numbers"}}, setAt); err != nil {
			return err
		}
		return store.WriteGoal(ctx, tx, profile, store.Goal{Area: "numbers", SetAt: setAt, Until: setAt.AddDate(0, 0, 28)})
	}); err != nil {
		t.Fatal(err)
	}
	var goalSet string
	if err := pool.QueryRow(ctx, `SELECT goal_set_id FROM evidence WHERE profile_id = $1 AND goal_set_id IS NOT NULL`, profile).Scan(&goalSet); err != nil {
		t.Fatal(err)
	}
	// A page of three tasks: the first checked twice, a wrong answer and then a
	// solution so far, with its observation, its Check and history and a rung;
	// the second begun alone with its reading of the statement; the third closed,
	// which leaves nothing to export.
	var page []string
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) (err error) {
		page, err = store.BeginPaperAttempts(ctx, tx, profile, "page-1", make([]store.SheetTask, 3), "", nil, time.Now())
		if err != nil {
			return err
		}
		check, _ := proto.Marshal(&paperv1.Check{TutorWords: "Look at the ones.", Hints: []string{"Which digit is last?", "Count on."},
			Slots: []*paperv1.SlotCheck{{Task: 1, Verdict: "incorrect", Read: "8", Solution: "3 + 4 = 7", Answer: "7",
				Errors: []*paperv1.CheckError{{Where: "the ones", Kind: "arithmetic", Note: "one too many"}}}}})
		turn, _ := proto.Marshal(&paperv1.Check{TutorWords: "Begin with the ones.", Slots: []*paperv1.SlotCheck{{Task: 1, Verdict: "no_answer"}}})
		if err := store.KeepPaperCheck(ctx, tx, profile, page[0], check, turn); err != nil {
			return err
		}
		reading, _ := proto.Marshal(&paperv1.Reading{Tasks: []*paperv1.ReadTask{{Statement: "9 - 6 = □", Formula: "x=9-6"}}})
		if err := store.SetPaperReading(ctx, tx, profile, page[1], reading); err != nil {
			return err
		}
		if _, err := store.Submit(ctx, tx, profile, page[0], answer(1, "not_yet", "8"), observation, "", true, time.Now()); err != nil {
			return err
		}
		if err := store.WriteRung(ctx, tx, profile, page[0], 1, store.Words{Source: store.SourceModel, Text: "Count again."}); err != nil {
			return err
		}
		if _, err := store.Submit(ctx, tx, profile, page[0], answer(1, "so_far_correct", ""), nil, "", false, time.Now()); err != nil {
			return err
		}
		if _, err := store.Submit(ctx, tx, profile, page[2], answer(1, "not_yet", "2"), observation, "", true, time.Now()); err != nil {
			return err
		}
		return store.CloseAttempt(ctx, tx, profile, page[2], "left", time.Now())
	}); err != nil {
		t.Fatal(err)
	}
	// Two tasks of a module on the sheet, begun on the same page so that the
	// attempts above stay open: the first solved, the second open; both are kept
	// with their module and task.
	var sheet []string
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) (err error) {
		sheet, err = store.BeginPaperAttempts(ctx, tx, profile, "page-1",
			[]store.SheetTask{{Module: "example/board", Task: "one"}, {Module: "example/board", Task: "two"}}, "", nil, time.Now())
		if err != nil {
			return err
		}
		return store.CloseAttempt(ctx, tx, profile, sheet[0], "correct", time.Now())
	}); err != nil {
		t.Fatal(err)
	}
	// The portrait's letter, the profile's last, naming a skill and an area, with
	// a book and the skill where it is hard; a report of a problem with it, of no
	// attempt and its words longer than a reply's, and one with the tutor's
	// answer to a question on the page.
	module := string(choices.View.Manifest.ID)
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		_, err := store.ReplaceLetter(ctx, tx, profile, nil, store.Letter{Paragraphs: [][]store.LetterPiece{
			{{Text: "It went best in "}, {Text: "adding", Skill: module + "/skill/adding"}, {Text: "."}},
			{{Text: "It was hard in "}, {Text: "numbers", Area: "numbers"}, {Text: "."}},
			{{Text: "Keep a few tasks a day."}},
		}, Books: []store.LetterBook{{Module: module, Title: "A Book of Sums", Author: "A. Writer", Why: "It adds by steps."}},
			HardSkill: module + "/skill/adding", WrittenAt: time.Now(), Language: "en", TaskCount: 12})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO problem_reports (account_id, profile_id, reply, words, kind, text, created_at)
		VALUES ($1, $2, 'portrait_letter', $3, 'wrong', '', now())`, account, profile, strings.Repeat("w", 8000))
	exec(`INSERT INTO problem_reports (account_id, profile_id, attempt_id, reply, words, kind, text, created_at)
		VALUES ($1, $2, $3, 'answer', 'Look at the tens.', 'unclear', '', now()),
			($1, $2, $3, 'check', 'The tens are right.', 'wrong', '', now())`, account, profile, page[0])
	// Of a task itself, one of an attempt, and one whose attempt has gone.
	exec(`INSERT INTO problem_reports (account_id, profile_id, attempt_id, reply, words, kind, text, created_at, module_id, module_version, task_id)
		VALUES ($1, $2, $3, 'task', '', 'wrong_verdict', 'Two are right.', now(), $4, '1.2.0', 'pick'),
			($1, $2, NULL, 'task', '', 'wrong', '', now(), $4, '1.2.0', 'gone')`, account, profile, attempt, module)
	exec(`UPDATE accounts SET deactivated_at = '2026-11-12T11:00:00Z' WHERE id = $1`, account)

	exec(`INSERT INTO stopped_tasks (module_id, module_version, task_id, reason, stopped_at) VALUES
		($1, '0.0.1', 'pick', 'wrong_key', '2026-11-12T12:00:00Z'), ('example/other', '1.0.0', 'one', 'answer_leak', now())`,
		string(choices.View.Manifest.ID))
	exec(`UPDATE skill_states SET stops = 2 WHERE profile_id = $1`, profile)

	checks := schemas(t)
	var part, accountPart []byte
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		var err error
		if part, err = x.Profile(ctx, tx, account, profile); err != nil {
			return err
		}
		accountPart, err = x.Account(ctx, tx, account)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	files := unzip(t, part)
	want := []string{"profiles/" + profile + ".json", "proto/novatrail/learnermodel/v1/common.proto",
		"proto/novatrail/learnermodel/v1/evidence.proto", "proto/novatrail/learnermodel/v1/state.proto",
		"proto/novatrail/observation/v1/observation.proto"}
	if got := slices.Sorted(keys(files)); !slices.Equal(got, want) {
		t.Errorf("the export of the profile holds %v, want %v", got, want)
	}
	var got map[string]any
	if err := json.Unmarshal(files["profiles/"+profile+".json"], &got); err != nil {
		t.Fatal(err)
	}
	if err := checks["profile.schema.json"].Validate(got); err != nil {
		t.Errorf("the profile's file breaks its schema: %v\n%s", err, files["profiles/"+profile+".json"])
	}
	answers, _ := got["consent_answers"].([]any)
	if len(answers) != 2 {
		t.Fatalf("the answers to the consent = %v, want the consent before and the refusal", got["consent_answers"])
	}
	for i, want := range []struct {
		version   float64
		consented bool
	}{{2, true}, {3, false}} {
		answer := answers[i].(map[string]any)
		if text := answer["texts"].([]any)[0].(map[string]any); answer["consented"] != want.consented || text["version"] != want.version ||
			text["id"] != "parent-consent" || answer["giver"] != "parent" {
			t.Errorf("answer %d = %v, want %+v of parent-consent", i, answer, want)
		}
	}
	letter, ok := got["portrait_letter"].(map[string]any)
	if !ok || len(letter["paragraphs"].([]any)) != 3 || len(letter["books"].([]any)) != 1 || letter["hard_skill"] != module+"/skill/adding" ||
		letter["language"] != "en" || letter["task_count"] != float64(12) || letter["essay_count"] != nil || letter["written_at"] == nil {
		t.Fatalf("the portrait's letter = %v", got["portrait_letter"])
	}
	if p := letter["paragraphs"].([]any)[1].(map[string]any)["pieces"].([]any)[1].(map[string]any); p["area"] != "numbers" || p["skill"] != nil {
		t.Errorf("the piece naming an area = %v", p)
	}
	if b := letter["books"].([]any)[0].(map[string]any); b["module_id"] != module || b["why"] != "It adds by steps." {
		t.Errorf("the book = %v", b)
	}
	reports := map[string]map[string]any{}
	for _, r := range got["problem_reports"].([]any) {
		reports[r.(map[string]any)["reply"].(string)] = r.(map[string]any)
	}
	if r := reports["task"]; r["task"] != module+"/task/pick" || r["module_version"] != "1.2.0" || r["attempt_id"] != attempt ||
		r["kind"] != "wrong_verdict" || r["text"] != "Two are right." || r["words"] != nil || r["rung"] != nil {
		t.Errorf("the report of a task = %v, want its task and version with no words", r)
	}
	if len(got["problem_reports"].([]any)) != 5 || reports["rung"] == nil || reports["answer"]["attempt_id"] != page[0] || reports["check"]["attempt_id"] != page[0] ||
		reports["portrait_letter"] == nil || reports["portrait_letter"]["attempt_id"] != nil {
		t.Errorf("the reports = %v, want of the rung, of the task, of the answer and the Check on the page and of the letter with no attempt", reports)
	}
	if c := got["choices"].([]any)[0].(map[string]any); c["module_id"] != string(choices.View.Manifest.ID) || c["goal_item"] != nil {
		t.Errorf("the choice = %v, want the module it was among and no item of a goal", c)
	}
	// The stops are the whole list, of a module the profile has not too; the choice
	// made before there was one names none, and the other and the state the last
	// they were made by.
	stops := got["stopped_tasks"].([]any)
	if len(stops) != 2 || !maps.Equal(stops[0].(map[string]any), map[string]any{"number": 1.0, "module_id": module, "module_version": "0.0.1",
		"task": module + "/task/pick", "reason": "wrong_key", "stopped_at": "2026-11-12T12:00:00Z"}) || stops[1].(map[string]any)["module_id"] != "example/other" {
		t.Errorf("the stopped tasks = %v, want both, by their numbers", stops)
	}
	if made := got["choices"].([]any); made[0].(map[string]any)["stops"] != nil || made[1].(map[string]any)["stops"] != 0.0 ||
		got["state"].(map[string]any)["stops"] != 2.0 {
		t.Errorf("the stops of the choices and the state = %v and %v, want none, 0 and 2", made, got["state"])
	}
	// The profile's goal is the one in force, its area with its month, beside the
	// ends of 30 days; the goal set is an entry of the log with neither module nor package, and every other entry
	// names both. The state names the module of the log, not the goal set's.
	if g, ok := got["format"].(float64); !ok || g != 15 {
		t.Errorf("the profile's format = %v, want 15", got["format"])
	}
	if g, ok := got["goal"].(map[string]any); !ok || g["area"] != "numbers" || g["set_at"] != setAt.Format(time.RFC3339) ||
		g["until"] != setAt.AddDate(0, 0, 28).Format(time.RFC3339) {
		t.Errorf("the profile's goal = %v, want the area numbers with its month", got["goal"])
	}
	if e, ok := got["goal_ends"].([]any); !ok || len(e) != 1 || e[0].(map[string]any)["area"] != "logic" ||
		e[0].(map[string]any)["reason"] != "nothing_left" || e[0].(map[string]any)["ended_at"] != setAt.Add(-time.Hour).Format(time.RFC3339) {
		t.Errorf("the profile's ends of the goal = %v, want logic with nothing left an hour ago", got["goal_ends"])
	}
	goalSets := 0
	for _, e := range got["evidence"].([]any) {
		e := e.(map[string]any)
		if e["goal_set_id"] != nil {
			goalSets++
			if e["goal_set_id"] != goalSet || e["module_id"] != nil || e["package_digest"] != nil || e["attempt_id"] != nil || e["correction_id"] != nil {
				t.Errorf("the goal set of the log %v, want its ID alone", e)
			}
			continue
		}
		if e["module_id"] != string(choices.View.Manifest.ID) || e["package_digest"] != string(choices.Digest) {
			t.Errorf("the entry of the log %v, want its module and package", e)
		}
	}
	if goalSets != 1 {
		t.Errorf("the log holds %d goal sets, want 1", goalSets)
	}
	if modules := got["state"].(map[string]any)["modules"].([]any); len(modules) != 1 ||
		modules[0].(map[string]any)["module_id"] != string(choices.View.Manifest.ID) {
		t.Errorf("the modules of the state = %v, want the module of the log alone", modules)
	}
	// Grown-up mode acted on the one attempt alone, where "More hint" raised two
	// rungs; the submissions of the other
	// name the language it was read in, and one kept with none names none. The
	// owner's profile is deactivated only with its account, whose file says it.
	for _, a := range got["attempts"].([]any) {
		a := a.(map[string]any)
		acted, language, raised := any(nil), any("ru"), any(0.0)
		if a["attempt_id"] == gone {
			acted, language, raised = "2026-11-12T10:00:00Z", nil, 2.0
		}
		if a["grown_up_at"] != acted {
			t.Errorf("grown-up mode on the attempt %v at %v, want %v", a["attempt_id"], a["grown_up_at"], acted)
		}
		if a["rungs_raised"] != raised {
			t.Errorf("the rungs raised on the attempt %v = %v, want %v", a["attempt_id"], a["rungs_raised"], raised)
		}
		for _, s := range a["submissions"].([]any) {
			if got := s.(map[string]any)["text_language"]; got != language {
				t.Errorf("the language of a submission of %v = %v, want %v", a["attempt_id"], got, language)
			}
		}
	}
	if !strings.Contains(string(files["profiles/"+profile+".json"]), `"close_reason":"task_stopped"`) {
		t.Error("the profile's file holds no attempt closed for its task stopped")
	}
	if got["deactivation"] != nil {
		t.Errorf("the deactivation of the owner's profile = %v, want none of its own", got["deactivation"])
	}
	text := string(files["profiles/"+profile+".json"])
	for _, has := range []string{`"traps":["` + string(choices.View.Manifest.ID) + `/trap/`, `"reason_code":"new_skill"`,
		`"reason_code":"to_goal","goal_item":{"skill":"` + string(choices.View.Manifest.ID) + `/skill/adding"}`,
		`"task_skill":"` + string(choices.View.Manifest.ID) + `/skill/comparing"`,
		`"problem_reports":[{`, `"storage_consents":[{`, `"evidence":[{`, `"tapped_choices":[{`, `"leading_question_on_request":true`,
		`"works":[{"attempt_id":"` + gone + `","kind":"handwriting","stored_at":"`, `"size_bytes":50},{"attempt_id":"` + attempt + `"`,
		`{"seq":2,"correction_id":"` + correction + `","package_digest":"` + string(choices.Digest) + `"`, `"level_set_by_adult":true`,
		`{"seq":3,"goal_set_id":"` + goalSet + `","recorded_at":"`,
		`"goal_set":{"items":[{"area":"numbers"}]}`,
		`{"attempt_id":"` + page[0] + `"`, `"wrong_answers":1,"rungs_raised":0,"rungs":[{"rung":1,"source":"model","words":"Count again."`, `"verdict":"so_far_correct"`,
		`{"attempt_id":"` + page[1] + `","begun_at":"`,
		`"sheet_attempts":[{`, `{"attempt_id":"` + sheet[0] + `","module_id":"example/board","task":"example/board/task/one","begun_at":"`, `{"attempt_id":"` + sheet[1] + `","module_id":"example/board","task":"example/board/task/two","begun_at":"`} {
		if !strings.Contains(text, has) {
			t.Errorf("the profile's file holds no %s:\n%s", has, text)
		}
	}
	for _, a := range got["sheet_attempts"].([]any) {
		a := a.(map[string]any)
		if solved := a["attempt_id"] == sheet[0]; (a["close_reason"] == "correct") != solved || (a["closed_at"] != nil) != solved {
			t.Errorf("the attempt of the sheet %v, want only the first closed correct", a)
		}
	}
	if strings.Contains(text, `"seed"`) {
		t.Error("the profile's file holds the seed of an attempt")
	}
	// The Check of a task from paper, its history and the reading of its
	// statement never reach the device, and a closed attempt of paper is not
	// kept. The formula holds letters no UUID has, so that no random ID matches it.
	for _, never := range []string{"3 + 4", "Look at the ones", "Begin with the ones", "Which digit", "one too many", "9 - 6", "x=9-6", page[2], `"key_sources"`} {
		if strings.Contains(text, never) {
			t.Errorf("the profile's file holds %q of a Check, a reading, a closed attempt or key sources", never)
		}
	}
	// The works are named without their bytes: app reads each by GetWork.
	if strings.Contains(text, `"history"`) || strings.Contains(text, `"picture"`) {
		t.Error("the profile's file holds the bytes of a stored work")
	}
	accountFiles := unzip(t, accountPart)
	var a map[string]any
	if err := json.Unmarshal(accountFiles["account.json"], &a); err != nil {
		t.Fatal(err)
	}
	if err := checks["account.schema.json"].Validate(a); err != nil {
		t.Errorf("the account's file breaks its schema: %v\n%s", err, accountFiles["account.json"])
	}
	if !strings.Contains(string(accountFiles["account.json"]), `"method":"owner_statement"`) || accountFiles["profiles/"+profile+".json"] == nil {
		t.Errorf("the account's export holds %v", slices.Sorted(keys(accountFiles)))
	}
	if again, err := export.New(set, m); err != nil || again == nil {
		t.Errorf("a second exporter = %v, %v", again, err)
	}
	_ = run
}

// The .proto of the observation the export carries is that of the contracts at
// the version go.mod takes. It is read from that module, which every build has
// in its module cache, and not from the submodule: CI checks out none.
func TestTheObservationsProtoIsTheContracts(t *testing.T) {
	t.Parallel()

	ours, err := os.ReadFile("proto/novatrail/observation/v1/observation.proto")
	if err != nil {
		t.Fatal(err)
	}
	dir, err := exec.CommandContext(t.Context(), "go", "list", "-m", "-f", "{{.Dir}}", "github.com/altnovatrail/spec/contracts").Output()
	if err != nil {
		t.Fatal(err)
	}
	theirs, err := os.ReadFile(filepath.Join(strings.TrimSpace(string(dir)), "novatrail", "observation", "v1", "observation.proto"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(ours, theirs) {
		t.Error("internal/export/proto/novatrail/observation/v1/observation.proto is not that of the contracts go.mod takes: copy it again")
	}
}

func unzip(t *testing.T, data []byte) map[string][]byte {
	t.Helper()
	r, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	files := map[string][]byte{}
	for _, f := range r.File {
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		b, err := io.ReadAll(rc)
		_ = rc.Close()
		if err != nil {
			t.Fatal(err)
		}
		files[f.Name] = b
	}
	return files
}

func keys[V any](m map[string]V) func(func(string) bool) {
	return func(yield func(string) bool) {
		for k := range m {
			if !yield(k) {
				return
			}
		}
	}
}

var _ *pgxpool.Pool

// A record that is no message of its .proto, and a database that fails, fail
// the export rather than give one in part.
func TestARecordThatIsNoMessageFailsTheExport(t *testing.T) {
	t.Parallel()

	built := packagestest.Own(t, "choices")
	set := packagestest.Set(t, packagestest.Entry{Pkg: built, Release: "v0.1.0"})
	m, err := model.New(set, "v0.1.6")
	if err != nil {
		t.Fatal(err)
	}
	x, err := export.New(set, m)
	if err != nil {
		t.Fatal(err)
	}
	pool := storetest.DB(t)
	ctx := t.Context()
	for name, spoil := range map[string]string{
		"evidence":    `INSERT INTO evidence (profile_id, seq, attempt_id, package_digest, module_id, evidence) SELECT $1, 1, id, $2, 'example/m', '\xff' FROM attempts WHERE profile_id = $1`,
		"goal set":    `INSERT INTO evidence (profile_id, seq, goal_set_id, evidence) SELECT $1, 1, gen_random_uuid(), '\xff' WHERE $2 <> ''`,
		"state":       `UPDATE skill_states SET state = '\xff' WHERE profile_id = $1 AND $2 <> ''`,
		"answer":      `INSERT INTO submissions (profile_id, attempt_id, number, answer) SELECT $1, id, 1, '\xff' FROM attempts WHERE profile_id = $1 AND $2 <> ''`,
		"observation": `INSERT INTO submissions (profile_id, attempt_id, number, answer, observation) SELECT $1, id, 1, '', '\xff' FROM attempts WHERE profile_id = $1 AND $2 <> ''`,
		"paper answer": `WITH a AS (INSERT INTO attempts (profile_id, kind) SELECT $1, 'paper' WHERE $2 <> '' RETURNING id)
			INSERT INTO submissions (profile_id, attempt_id, number, answer) SELECT $1, id, 1, '\xff' FROM a`,
	} {
		var account, profile string
		if err := pool.QueryRow(ctx, `INSERT INTO accounts (auth_uid, last_request_on, adult_stated_at, tariff)
			VALUES ($1, now(), now(), 'closed_slice') RETURNING id`, "uid-"+name).Scan(&account); err != nil {
			t.Fatal(err)
		}
		if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			p, err := store.CreateOwnerProfile(ctx, tx, account, store.Profile{Pseudonym: "Owl", Country: "US", VoicingSpeed: "normal"})
			profile = p.ID
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `WITH c AS (INSERT INTO engine_choices (profile_id, kind, module_id, task_id)
				VALUES ($1, 'task', 'example/m', 'pick') RETURNING id)
			INSERT INTO attempts (profile_id, package_digest, module_id, module_version, module_format_version,
				module_kit_version, task_id, seed, choice_id)
			SELECT $1, $2, 'example/m', '0.1.0', '0.4', 'v0.3.0', 'pick', 1, id FROM c`,
			profile, string(built.Digest)); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, spoil, profile, string(built.Digest)); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			if _, err := x.Profile(ctx, tx, account, profile); err == nil {
				t.Errorf("%s: the export of the profile = nil error", name)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		err = pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			if _, err := x.Account(ctx, tx, account); err == nil {
				t.Errorf("%s: the export of the account = nil error", name)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := x.Profile(ctx, tx, "00000000-0000-0000-0000-000000000000", "00000000-0000-0000-0000-000000000000"); err == nil {
		t.Error("the export of a profile on a transaction closed: nil error")
	}
	if _, err := x.Account(ctx, tx, "00000000-0000-0000-0000-000000000000"); err == nil {
		t.Error("the export of an account on a transaction closed: nil error")
	}
}
