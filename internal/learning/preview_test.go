package learning_test

import (
	"bytes"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"

	"connectrpc.com/connect/v2"
	"github.com/altnovatrail/engine"
	v1 "github.com/altnovatrail/spec/contracts/novatrail/api/v1"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/altnovatrail/api/internal/config"
	"github.com/altnovatrail/api/internal/packages/packagestest"
	"github.com/altnovatrail/api/internal/rpc"
	"github.com/altnovatrail/api/internal/store"
)

// preview is the preview of the goal for the tutor of the profile, by the
// action, of the draft when one is given: a skill a line, "<item> <skill>", the
// item from 1. Every skill of it names its module.
func (w *world) preview(t *testing.T, l learner, profile string, action v1.Action, draft ...*v1.Goal) ([]string, error) {
	t.Helper()
	req := &v1.PreviewGoalRequest{ProfileId: profile, Action: action}
	if len(draft) > 0 {
		req.Draft = draft[0]
	}
	res, err := w.learning.PreviewGoal(l.ctx, req)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, s := range res.GetSkills() {
		if !strings.HasPrefix(s.GetSkill(), s.GetModuleId()+"/skill/") {
			t.Errorf("the skill %s names the module %s", s.GetSkill(), s.GetModuleId())
		}
		out = append(out, fmt.Sprintf("%d %s", s.GetGoalItem(), s.GetSkill()))
	}
	return out, nil
}

// previewed is the preview of the engine of in, in the words of preview.
func previewed(t *testing.T, in engine.Input) []string {
	t.Helper()
	skills, err := engine.PreviewGoal(in)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, s := range skills {
		out = append(out, fmt.Sprintf("%d %s", s.Item, s.Skill))
	}
	return out
}

// The preview of the goal the profile has is what the engine previews of the
// input a choice across the modules then gets, by the learner's action and by
// the adult's, each skill with the number of the item it leads to.
func TestThePreviewLeadsToTheGoal(t *testing.T) {
	t.Parallel()

	w, l, seen := goalWorld(t)
	got, err := w.preview(t, l, l.child, v1.Action_ACTION_LEARNING)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"1 " + module + "/skill/comparing"}; !slices.Equal(got, want) {
		t.Errorf("the preview = %v, want %v", got, want)
	}
	adult, err := w.preview(t, l, l.child, v1.Action_ACTION_ADULT)
	if err != nil || !slices.Equal(adult, got) {
		t.Errorf("the adult's preview = %v, %v; want %v", adult, err, got)
	}
	if _, err := w.chooseNext(l, l.child); err != nil {
		t.Fatal(err)
	}
	if want := previewed(t, seen.last().in); !slices.Equal(got, want) {
		t.Errorf("the preview = %v, want the engine's on the choice's input %v", got, want)
	}
}

// wideEdit makes the module posts one of eight skills side by side, s1 to s8,
// each with a task of its own, count-1 to count-7 and count-grown, for adults
// alone; s1 to s3 are of the area logic, s8 of space and the rest of the
// module's numbers. The gaps between posts come after s1.
func wideEdit(path string, data []byte) []byte {
	switch {
	case path == "skill-graph.yaml":
		var b strings.Builder
		b.WriteString("skills:\n")
		for k := 1; k <= 8; k++ {
			fmt.Fprintf(&b, "  s%d:\n    title: Skill %d\n    assessability: verdict\n", k, k)
			switch {
			case k <= 3:
				b.WriteString("    area: logic\n")
			case k == 8:
				b.WriteString("    area: space\n")
			}
		}
		b.WriteString("  posts-and-gaps:\n    title: Posts and gaps\n    assessability: verdict\n    prerequisites: [s1]\n")
		return []byte(b.String())
	case strings.HasPrefix(path, "tasks/count-"):
		n := strings.TrimSuffix(strings.TrimPrefix(path, "tasks/count-"), ".yaml")
		if n == "grown" {
			n = "8"
		}
		return bytes.ReplaceAll(data, []byte("[count-objects]"), []byte("[s"+n+"]"))
	}
	return data
}

// wideWorld is the world of the module posts made wide by wideEdit, which each
// learner's profiles connect; no AI is admitted, and a tap checks every task.
func wideWorld(t *testing.T) *world {
	t.Helper()
	pkg := packagestest.OwnEdited(t, "posts", "1.0.0", wideEdit)
	w := worldOn(t, packagestest.Set(t, packagestest.Entry{Pkg: pkg, Release: "v0.2.0"}), gate(t, "", config.RungFull), nil)
	w.current, w.connected = pkg, []string{posts}
	return w
}

// wide is the full ID of the skill of the wide module posts.
func wide(skill string) string { return posts + "/skill/" + skill }

// beginPosts begins an attempt of the task of the module posts on the profile
// by a new choice.
func (w *world) beginPosts(t *testing.T, l learner, profile, task string) string {
	t.Helper()
	return w.beginIn(t, l, profile, posts, task)
}

// beginIn begins an attempt of the task of the module on the profile by a new
// choice.
func (w *world) beginIn(t *testing.T, l learner, profile, moduleID, task string) string {
	t.Helper()
	res, err := w.learning.BeginAttempt(l.ctx, &v1.BeginAttemptRequest{ProfileId: profile, IdempotencyKey: uuid.NewString(),
		Start: &v1.BeginAttemptRequest_ChoiceId{ChoiceId: w.choiceOf(t, profile, moduleID, task)}})
	if err != nil {
		t.Fatalf("BeginAttempt %s: %v", task, err)
	}
	return res.GetAttempt().GetAttemptId()
}

// countRight solves the task count-<k> of the wide module posts at once, on
// the profile: its key is k+1.
func (w *world) countRight(t *testing.T, l learner, profile string, k int) {
	t.Helper()
	a := w.beginPosts(t, l, profile, fmt.Sprintf("count-%d", k))
	if _, err := w.submit(l, profile, a, tap(1, 1, strconv.Itoa(k+1))); err != nil {
		t.Fatal(err)
	}
}

// warmWideWorld is the wide world with a learner whose child solved s4, s5 and
// s6 at once, which brings the module's skills within reach, and has the goal
// items, when given.
func warmWideWorld(t *testing.T, items ...*v1.GoalItem) (*world, learner) {
	t.Helper()
	w := wideWorld(t)
	l := w.learner(t)
	for k := 4; k <= 6; k++ {
		w.countRight(t, l, l.child, k)
	}
	if len(items) > 0 {
		if _, err := w.setGoal(l, l.child, items...); err != nil {
			t.Fatal(err)
		}
	}
	return w, l
}

// The preview holds five skills at most, each once, by the turns of the goal's
// items from the first — the first every other turn —, each with the number of
// the item it leads to; an item whose list is spent gives its turn to the
// next. A skill not open, the gaps between posts after s1, is in no list, nor
// is s6, whose one task the last attempt closed was of.
func TestThePreviewHoldsFiveSkills(t *testing.T) {
	t.Parallel()

	w, l := warmWideWorld(t, skill(wide("s5")), area("logic"), area("numbers"))
	got, err := w.preview(t, l, l.child, v1.Action_ACTION_LEARNING)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"1 " + wide("s5"), "2 " + wide("s1"), "3 " + wide("s4"), "3 " + wide("s7"), "2 " + wide("s2")}
	if !slices.Equal(got, want) {
		t.Errorf("the preview = %v, want %v", got, want)
	}
}

// The preview is of a learning action with can_learn, which the checks hold,
// or of an adult's with can_view, which the handler checks; an action of
// neither is malformed. Either is refused for the consent and the age.
func TestThePreviewIsByTheRightsAndTheConsent(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	l := w.learner(t)
	_, err := w.preview(t, l, l.child, v1.Action_ACTION_UNSPECIFIED)
	refusedAs(t, err, connect.CodeInvalidArgument, v1.Cause_CAUSE_UNSPECIFIED)

	w.denyView.Store(true)
	_, err = w.preview(t, l, l.child, v1.Action_ACTION_ADULT)
	refusedAs(t, err, connect.CodePermissionDenied, v1.Cause_CAUSE_UNSPECIFIED)
	if _, err := w.preview(t, l, l.child, v1.Action_ACTION_LEARNING); err != nil {
		t.Errorf("the learner's preview with no can_view = %v", err)
	}
	w.denyView.Store(false)
	w.viewFails.Store(true)
	_, err = w.preview(t, l, l.child, v1.Action_ACTION_ADULT)
	refusedAs(t, err, connect.CodeUnavailable, v1.Cause_CAUSE_UNSPECIFIED)
	w.viewFails.Store(false)

	// With no right on the profile — can_learn among them — the checks see no profile.
	noRight := w.child(t, l, "under_13", true)
	if err := w.rights.DeleteOwner(t.Context(), l.accountID, noRight); err != nil {
		t.Fatal(err)
	}
	_, err = w.preview(t, l, noRight, v1.Action_ACTION_LEARNING)
	refusedAs(t, err, connect.CodeNotFound, v1.Cause_CAUSE_NO_PROFILE)

	unconsented := w.child(t, l, "under_13", false)
	teen := w.child(t, l, "from_consent_to_18", true)
	w.exec(t, `UPDATE profiles SET country = 'AT' WHERE id = $1`, teen)
	w.exec(t, `UPDATE consents SET applied = 13 WHERE profile_id = $1`, teen)
	for _, action := range []v1.Action{v1.Action_ACTION_LEARNING, v1.Action_ACTION_ADULT} {
		_, err = w.preview(t, l, unconsented, action)
		refusedAs(t, err, connect.CodeFailedPrecondition, v1.Cause_CAUSE_NO_CONSENT)
		_, err = w.preview(t, l, teen, action)
		refusedAs(t, err, connect.CodeFailedPrecondition, v1.Cause_CAUSE_AGE_NEEDED)
	}
}

// A draft of the goal sheet is previewed as the goal it would be once saved,
// and the profile's goal stays as it is: a draft with no items is a goal
// removed, and gives no skill, as no goal does. A draft of a form SetGoal
// refuses is malformed; an item of it that leads to no skill — an area not on
// the list, a skill of a module not connected, an ID that is no skill's —
// gives none, and the items after it keep their numbers.
func TestADraftIsPreviewedAsTheGoalItWouldBe(t *testing.T) {
	t.Parallel()

	w, l := warmWideWorld(t)
	none, err := w.preview(t, l, l.child, v1.Action_ACTION_LEARNING)
	if err != nil || len(none) != 0 {
		t.Errorf("the preview of no goal = %v, %v; want none", none, err)
	}
	if _, err := w.setGoal(l, l.child, area("numbers")); err != nil {
		t.Fatal(err)
	}
	draft := &v1.Goal{Items: []*v1.GoalItem{area("logic"), skill(wide("s7"))}}
	got, err := w.preview(t, l, l.child, v1.Action_ACTION_ADULT, draft)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"1 " + wide("s1"), "2 " + wide("s7"), "1 " + wide("s2"), "1 " + wide("s3")}; !slices.Equal(got, want) {
		t.Errorf("the draft's preview = %v, want %v", got, want)
	}
	learner, err := w.preview(t, l, l.child, v1.Action_ACTION_LEARNING, draft)
	if err != nil || !slices.Equal(learner, got) {
		t.Errorf("the draft's preview by the learner = %v, %v; want %v", learner, err, got)
	}
	if goal, err := store.Goal(t.Context(), w.pool, l.child); err != nil || !slices.Equal(goal, []store.GoalItem{{Area: "numbers"}}) {
		t.Errorf("the profile's goal after a draft = %v, %v; want it as it was", goal, err)
	}
	if sets := w.goalSets(t, l.child); len(sets) != 1 {
		t.Errorf("the journal holds %d goal sets after a draft, want 1", len(sets))
	}
	saved, err := w.preview(t, l, l.child, v1.Action_ACTION_ADULT)
	if err != nil || len(saved) == 0 || slices.Equal(saved, got) {
		t.Errorf("the preview of the profile's goal = %v, %v; want the goal's own", saved, err)
	}
	if _, err := w.setGoal(l, l.child, draft.GetItems()...); err != nil {
		t.Fatal(err)
	}
	if again, err := w.preview(t, l, l.child, v1.Action_ACTION_ADULT); err != nil || !slices.Equal(again, got) {
		t.Errorf("the draft saved previews %v, %v; want the draft's %v", again, err, got)
	}

	removed, err := w.preview(t, l, l.child, v1.Action_ACTION_ADULT, &v1.Goal{})
	if err != nil || len(removed) != 0 {
		t.Errorf("the preview of a draft with no items = %v, %v; want none", removed, err)
	}
	nowhere := &v1.Goal{Items: []*v1.GoalItem{area("music"), skill("example/other/skill/s1"), skill(wide("s7"))}}
	if got, err := w.preview(t, l, l.child, v1.Action_ACTION_ADULT, nowhere); err != nil || !slices.Equal(got, []string{"3 " + wide("s7")}) {
		t.Errorf("the preview of items that lead nowhere = %v, %v; want the third item's skill", got, err)
	}
	if got, err := w.preview(t, l, l.child, v1.Action_ACTION_ADULT, &v1.Goal{Items: []*v1.GoalItem{skill("s1"), skill(posts + "/task/count-1")}}); err != nil || len(got) != 0 {
		t.Errorf("the preview of IDs that are no skill's = %v, %v; want none", got, err)
	}
	for name, items := range map[string][]*v1.GoalItem{
		"four items":         {area("logic"), area("numbers"), area("space"), area("language")},
		"an item twice":      {area("logic"), area("logic")},
		"an item of neither": {area("logic"), {}},
		"an empty area":      {area("")},
		"an empty skill":     {skill("")},
	} {
		_, err := w.preview(t, l, l.child, v1.Action_ACTION_ADULT, &v1.Goal{Items: items})
		if connect.CodeOf(err) != connect.CodeInvalidArgument {
			t.Errorf("%s: %v, want invalid_argument", name, err)
		}
	}
}

// A skill with no tasks in the pool of the learner's category is in no preview,
// as on the skill map: s8, whose one task is for adults alone, is in an
// adult's preview and not in a child's.
func TestASkillWithNoTasksIsNotPreviewed(t *testing.T) {
	t.Parallel()

	w, l := warmWideWorld(t)
	for k := 4; k <= 6; k++ {
		w.countRight(t, l, l.adult, k)
	}
	draft := &v1.Goal{Items: []*v1.GoalItem{area("space"), area("logic")}}
	child, err := w.preview(t, l, l.child, v1.Action_ACTION_ADULT, draft)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"2 " + wide("s1"), "2 " + wide("s2"), "2 " + wide("s3")}; !slices.Equal(child, want) {
		t.Errorf("the child's preview = %v, want %v, s8 having no task for a child", child, want)
	}
	adult, err := w.preview(t, l, l.adult, v1.Action_ACTION_LEARNING, draft)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"1 " + wide("s8"), "2 " + wide("s1"), "2 " + wide("s2"), "2 " + wide("s3")}; !slices.Equal(adult, want) {
		t.Errorf("the adult's preview = %v, want %v", adult, want)
	}
}

// The preview writes nothing: neither a choice, nor evidence, nor the cache,
// and the open attempt stays open; it reads the evidence an attempt closed
// with no request after it owes as the settling would write it, so that the
// preview after the settling is the same.
func TestThePreviewWritesNothing(t *testing.T) {
	t.Parallel()

	w, l := warmWideWorld(t, area("logic"))
	before, err := w.preview(t, l, l.child, v1.Action_ACTION_LEARNING)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"1 " + wide("s1"), "1 " + wide("s2"), "1 " + wide("s3")}; !slices.Equal(before, want) {
		t.Fatalf("the preview with no evidence of the area = %v, want %v", before, want)
	}
	// An attempt of s3 with a wrong answer, closed as the daily job closes it,
	// owes its evidence; another attempt is open.
	owed := w.beginPosts(t, l, l.child, "count-3")
	if _, err := w.submit(l, l.child, owed, tap(1, 1, "5")); err != nil {
		t.Fatal(err)
	}
	w.exec(t, `UPDATE attempts SET close_reason = 'abandoned', closed_at = now() WHERE id = $1`, owed)
	open := w.beginPosts(t, l, l.child, "count-7")

	state := w.stateOf(t, l.child)
	var got [][]string
	for _, action := range []v1.Action{v1.Action_ACTION_LEARNING, v1.Action_ACTION_ADULT} {
		p, err := w.preview(t, l, l.child, action)
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, p)
		if _, err := w.preview(t, l, l.child, action, &v1.Goal{Items: []*v1.GoalItem{area("numbers")}}); err != nil {
			t.Fatal(err)
		}
	}
	if after := w.stateOf(t, l.child); after != state {
		t.Errorf("the preview wrote:\nbefore\n%s\nafter\n%s", state, after)
	}
	if closeOf := w.closeOf(t, open); closeOf != "" {
		t.Errorf("the open attempt closed %s", closeOf)
	}
	want := []string{"1 " + wide("s3"), "1 " + wide("s1"), "1 " + wide("s2")}
	for _, p := range got {
		if !slices.Equal(p, want) {
			t.Errorf("the preview with the evidence owed = %v, want s3 first, in progress: %v", p, want)
		}
	}
	// The skill map settles the evidence owed: the preview stays.
	w.skillMapOf(t, l, l.child)
	if after := w.stateOf(t, l.child); after == state {
		t.Fatal("the skill map settled nothing")
	}
	if settled, err := w.preview(t, l, l.child, v1.Action_ACTION_LEARNING); err != nil || !slices.Equal(settled, want) {
		t.Errorf("the preview once settled = %v, %v; want %v", settled, err, want)
	}
}

// stateOf is what the profile's records hold that a request could write: its
// journal of evidence, its choices, its attempts and its cache, a row a line.
func (w *world) stateOf(t *testing.T, profile string) string {
	t.Helper()
	var b strings.Builder
	for _, q := range []string{
		`SELECT seq::text || ' ' || coalesce(attempt_id::text, '-') || ' ' || md5(evidence) FROM evidence WHERE profile_id = $1 ORDER BY seq`,
		`SELECT id::text || ' ' || kind FROM engine_choices WHERE profile_id = $1 ORDER BY id`,
		`SELECT id::text || ' ' || coalesce(close_reason, 'open') || ' ' || coalesce(closed_at::text, '-') || ' ' || last_action_at::text
			FROM attempts WHERE profile_id = $1 ORDER BY id`,
		`SELECT coalesce(md5(state), '-') || ' ' || coalesce(learner_model_version, '-') || ' ' || last_seq::text
			FROM skill_states WHERE profile_id = $1`,
	} {
		rows, err := w.pool.Query(t.Context(), q, profile)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var line string
			if err := rows.Scan(&line); err != nil {
				t.Fatal(err)
			}
			b.WriteString(line + "\n")
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		b.WriteString("--\n")
	}
	return b.String()
}

// A preview on a database that fails is unavailable, at each step.
func TestAPreviewOnADatabaseThatFailsIsUnavailable(t *testing.T) {
	t.Parallel()

	for _, failOn := range []string{"FROM goal_items g WHERE g.profile_id = $1", "FROM connected_modules", "FROM skill_states WHERE",
		"FROM attempts a WHERE", "unnest(c.issued_skills)"} {
		t.Run(failOn, func(t *testing.T) {
			t.Parallel()

			w := newWorld(t, func(p *pgxpool.Pool) rpc.DB { return &failing{Pool: p, failOn: failOn} })
			l := w.learner(t)
			w.exec(t, `INSERT INTO goal_items (profile_id, place, area) VALUES ($1, 1, 'numbers')`, l.child)
			_, err := w.preview(t, l, l.child, v1.Action_ACTION_LEARNING)
			if connect.CodeOf(err) != connect.CodeUnavailable {
				t.Errorf("the preview = %v, want unavailable", err)
			}
		})
	}
}
