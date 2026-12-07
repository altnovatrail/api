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
)

// preview is the preview of the goal for the tutor of the profile, by the
// action: its skills in order. Every skill of it names its module, and no
// number of an item.
func (w *world) preview(t *testing.T, l learner, profile string, action v1.Action) ([]string, error) {
	t.Helper()
	res, err := w.learning.PreviewGoal(l.ctx, &v1.PreviewGoalRequest{ProfileId: profile, Action: action})
	if err != nil {
		return nil, err
	}
	var out []string
	for _, s := range res.GetSkills() {
		if !strings.HasPrefix(s.GetSkill(), s.GetModuleId()+"/skill/") || s.GetGoalItem() != 0 {
			t.Errorf("the skill %s names the module %s and the item %d", s.GetSkill(), s.GetModuleId(), s.GetGoalItem())
		}
		out = append(out, s.GetSkill())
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
		out = append(out, s.Skill)
	}
	return out
}

// The preview of the goal the profile has is what the engine previews of the
// input a choice across the modules then gets, by the learner's action and by
// the adult's.
func TestThePreviewLeadsToTheGoal(t *testing.T) {
	t.Parallel()

	w, l, seen := goalWorld(t)
	got, err := w.preview(t, l, l.child, v1.Action_ACTION_LEARNING)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{module + "/skill/comparing"}; !slices.Equal(got, want) {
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

// inArea moves the skills of the wide module posts named by their numbers, 1
// to 7, into the area, and with gaps the gaps between posts too.
func inArea(area string, gaps bool, skills ...int) func(path string, data []byte) []byte {
	return func(path string, data []byte) []byte {
		data = wideEdit(path, data)
		if path != "skill-graph.yaml" {
			return data
		}
		for _, k := range skills {
			head := fmt.Sprintf("  s%d:\n    title: Skill %d\n    assessability: verdict\n", k, k)
			data = bytes.Replace(data, []byte(head+"    area: logic\n"), []byte(head), 1)
			data = bytes.Replace(data, []byte(head), []byte(head+"    area: "+area+"\n"), 1)
		}
		if gaps {
			data = bytes.Replace(data, []byte("    prerequisites: [s1]\n"), []byte("    prerequisites: [s1]\n    area: "+area+"\n"), 1)
		}
		return data
	}
}

// The preview holds five skills at most, each once, of the goal's area: a
// skill not open, the gaps between posts after s1, is in none, nor are s5 and
// s6, each mastered by its one task, solved.
func TestThePreviewHoldsFiveSkills(t *testing.T) {
	t.Parallel()

	pkg := packagestest.OwnEdited(t, "posts", "1.0.0", inArea("logic", true, 4, 5, 6, 7))
	w := worldOn(t, packagestest.Set(t, packagestest.Entry{Pkg: pkg, Release: "v0.2.0"}), gate(t, "", config.RungFull), nil)
	w.current, w.connected = pkg, []string{posts}
	l := w.learner(t)
	for k := 5; k <= 6; k++ {
		w.countRight(t, l, l.child, k)
	}
	if _, err := w.setGoal(l, l.child, area("logic")); err != nil {
		t.Fatal(err)
	}
	got, err := w.preview(t, l, l.child, v1.Action_ACTION_LEARNING)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 5 || slices.Contains(got, wide("s5")) || slices.Contains(got, wide("s6")) ||
		slices.Contains(got, wide("posts-and-gaps")) || len(slices.Compact(slices.Sorted(slices.Values(got)))) != 5 {
		t.Errorf("the preview = %v, want five skills of logic, each once, none of s5, s6 and the gaps", got)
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

// A draft is refused, any draft, one with no items too: the goal has no sheet.
// No goal gives no skill.
func TestADraftIsRefused(t *testing.T) {
	t.Parallel()

	w, l := warmWideWorld(t)
	none, err := w.preview(t, l, l.child, v1.Action_ACTION_LEARNING)
	if err != nil || len(none) != 0 {
		t.Errorf("the preview of no goal = %v, %v; want none", none, err)
	}
	for name, draft := range map[string]*v1.Goal{
		"an area":   {Items: []*v1.GoalItem{area("logic")}},
		"no items":  {},
		"two items": {Items: []*v1.GoalItem{area("logic"), area("numbers")}},
	} {
		_, err := w.learning.PreviewGoal(l.ctx, &v1.PreviewGoalRequest{ProfileId: l.child, Action: v1.Action_ACTION_ADULT, Draft: draft})
		if connect.CodeOf(err) != connect.CodeInvalidArgument {
			t.Errorf("a draft of %s = %v, want invalid_argument", name, err)
		}
	}
}

// A skill with no tasks in the pool of the learner's category is in no preview,
// as on the skill map: s8, whose one task is for adults alone, is in an
// adult's preview of space and not in a child's — whose goal of space, with no
// skill left, the preview ends with nothing left to do, writing its end alone.
func TestASkillWithNoTasksIsNotPreviewed(t *testing.T) {
	t.Parallel()

	w, l := warmWideWorld(t, area("space"))
	for k := 4; k <= 6; k++ {
		w.countRight(t, l, l.adult, k)
	}
	if _, err := w.setGoal(l, l.adult, area("space")); err != nil {
		t.Fatal(err)
	}
	child, err := w.preview(t, l, l.child, v1.Action_ACTION_ADULT)
	if err != nil || len(child) != 0 {
		t.Errorf("the child's preview = %v, %v; want none, s8 having no task for a child", child, err)
	}
	if p := w.profileIn(t, l, l.child); p.GetGoal() != nil || len(p.GetGoalEnds()) != 1 ||
		p.GetGoalEnds()[0].GetReason() != v1.GoalEndReason_GOAL_END_REASON_NOTHING_LEFT || p.GetGoalEnds()[0].GetArea() != "space" {
		t.Errorf("the child's goal after the preview = %v, ends %v; want none, and space with nothing left", p.GetGoal(), p.GetGoalEnds())
	}
	adult, err := w.preview(t, l, l.adult, v1.Action_ACTION_LEARNING)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{wide("s8")}; !slices.Equal(adult, want) {
		t.Errorf("the adult's preview = %v, want %v", adult, want)
	}
}

// An empty preview is no end of the goal: the gaps between posts, the one
// skill of strategy, wait behind s1, so the preview gives nothing toward the
// goal now, and the area has a skill left, so the goal stands.
func TestAnEmptyPreviewEndsNoGoal(t *testing.T) {
	t.Parallel()

	pkg := packagestest.OwnEdited(t, "posts", "1.0.0", inArea("strategy", true))
	w := worldOn(t, packagestest.Set(t, packagestest.Entry{Pkg: pkg, Release: "v0.2.0"}), gate(t, "", config.RungFull), nil)
	w.current, w.connected = pkg, []string{posts}
	l := w.learner(t)
	if _, err := w.setGoal(l, l.child, area("strategy")); err != nil {
		t.Fatal(err)
	}
	if got, err := w.preview(t, l, l.child, v1.Action_ACTION_LEARNING); err != nil || len(got) != 0 {
		t.Fatalf("the preview = %v, %v; want none", got, err)
	}
	if p := w.profileIn(t, l, l.child); p.GetGoal() == nil || len(p.GetGoalEnds()) != 0 {
		t.Errorf("the goal after an empty preview = %v, ends %v; want it standing", p.GetGoal(), p.GetGoalEnds())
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
	if want := []string{wide("s1"), wide("s2"), wide("s3")}; !slices.Equal(before, want) {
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
	}
	if after := w.stateOf(t, l.child); after != state {
		t.Errorf("the preview wrote:\nbefore\n%s\nafter\n%s", state, after)
	}
	if closeOf := w.closeOf(t, open); closeOf != "" {
		t.Errorf("the open attempt closed %s", closeOf)
	}
	want := []string{wide("s3"), wide("s1"), wide("s2")}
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

	for _, failOn := range []string{"FROM goals g JOIN profiles", "FROM connected_modules", "FROM skill_states WHERE",
		"FROM attempts a WHERE", "unnest(c.issued_skills)"} {
		t.Run(failOn, func(t *testing.T) {
			t.Parallel()

			w := newWorld(t, func(p *pgxpool.Pool) rpc.DB { return &failing{Pool: p, failOn: failOn} })
			l := w.learner(t)
			w.exec(t, `INSERT INTO goals (profile_id, area, set_at, until) VALUES ($1, 'numbers', now(), now() + interval '30 days')`, l.child)
			_, err := w.preview(t, l, l.child, v1.Action_ACTION_LEARNING)
			if connect.CodeOf(err) != connect.CodeUnavailable {
				t.Errorf("the preview = %v, want unavailable", err)
			}
		})
	}
}
