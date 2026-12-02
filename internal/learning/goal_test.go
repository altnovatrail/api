package learning_test

import (
	"slices"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	learnermodel "github.com/altnovatrail/learner-model"
	v1 "github.com/altnovatrail/spec/contracts/novatrail/api/v1"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/altnovatrail/api/internal/config"
	"github.com/altnovatrail/api/internal/rpc"
	"github.com/altnovatrail/api/internal/store"
)

func area(code string) *v1.GoalItem { return &v1.GoalItem{Item: &v1.GoalItem_Area{Area: code}} }

func skill(id string) *v1.GoalItem { return &v1.GoalItem{Item: &v1.GoalItem_Skill{Skill: id}} }

// goalOf is the goal as a profile of the contract gives it, an item a line:
// "area numbers", "skill example/choices/skill/adding".
func goalOf(p *v1.Profile) []string {
	var out []string
	for _, item := range p.GetGoal().GetItems() {
		if a, ok := item.GetItem().(*v1.GoalItem_Area); ok {
			out = append(out, "area "+a.Area)
		} else {
			out = append(out, "skill "+item.GetSkill())
		}
	}
	return out
}

// setGoal sets the profile's goal of items.
func (w *world) setGoal(l learner, profile string, items ...*v1.GoalItem) (*v1.SetGoalResponse, error) {
	return w.accounts.SetGoal(l.ctx, &v1.SetGoalRequest{ProfileId: profile, Goal: &v1.Goal{Items: items}})
}

// goalSets is the goal sets of the profile's journal, as learner-model reads
// them, in its order.
func (w *world) goalSets(t *testing.T, profile string) []learnermodel.Evidence {
	t.Helper()
	journal, err := store.Journal(t.Context(), w.pool, profile, 0)
	if err != nil {
		t.Fatal(err)
	}
	var out []learnermodel.Evidence
	for _, e := range journal {
		if !e.GoalSet {
			continue
		}
		evidence, err := learnermodel.DecodeEvidence(e.Evidence)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, evidence)
	}
	return out
}

// goalNow is the goal in force by the goal sets of the profile's journal, as
// GoalBefore reads it, in the words of goalOf.
func (w *world) goalNow(t *testing.T, profile string) []string {
	t.Helper()
	var out []string
	for _, item := range learnermodel.GoalBefore(w.goalSets(t, profile), learnermodel.NoBound) {
		if item.Item.Area != "" {
			out = append(out, "area "+item.Item.Area)
		} else {
			out = append(out, "skill "+item.Item.Skill)
		}
	}
	return out
}

// profileIn is the profile of the account as GetAccount gives it.
func (w *world) profileIn(t *testing.T, l learner, profile string) *v1.Profile {
	t.Helper()
	got, err := w.accounts.GetAccount(l.ctx, &v1.GetAccountRequest{})
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range got.GetAccount().GetProfiles() {
		if p.GetProfileId() == profile {
			return p
		}
	}
	t.Fatalf("no profile %s in the account", profile)
	return nil
}

// An adult sets the goal for the tutor, reorders it and removes it, at a
// child's profile and at the owner's own: each change goes to the journal of
// evidence, which gives the same goal, and the profile gives it, in the answer
// and in the account. The goal the profile has, named again, appends nothing.
func TestAnAdultSetsReordersAndRemovesTheGoal(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	l := w.learner(t)
	adding := module + "/skill/adding"
	if got := w.profileIn(t, l, l.child).GetGoal(); got != nil {
		t.Fatalf("a new profile's goal = %v, want none", got)
	}

	steps := []struct {
		name  string
		items []*v1.GoalItem
		want  []string
		sets  int
	}{
		{"set", []*v1.GoalItem{skill(adding), area("numbers")}, []string{"skill " + adding, "area numbers"}, 1},
		{"named again", []*v1.GoalItem{skill(adding), area("numbers")}, []string{"skill " + adding, "area numbers"}, 1},
		{"reordered", []*v1.GoalItem{area("numbers"), skill(adding)}, []string{"area numbers", "skill " + adding}, 2},
		{"another item", []*v1.GoalItem{area("numbers"), skill(adding), area("logic")}, []string{"area numbers", "skill " + adding, "area logic"}, 3},
		{"removed", nil, nil, 4},
		{"removed again", nil, nil, 4},
	}
	appended := 0
	for _, step := range steps {
		w.clock.move(time.Minute)
		before := w.clock.now().Unix()
		got, err := w.setGoal(l, l.child, step.items...)
		if err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}
		after := w.clock.now().Unix()
		if !slices.Equal(goalOf(got.GetProfile()), step.want) || got.GetProfile().GetProfileId() != l.child {
			t.Errorf("%s: the answer's goal = %v, want %v", step.name, goalOf(got.GetProfile()), step.want)
		}
		if p := w.profileIn(t, l, l.child); !slices.Equal(goalOf(p), step.want) {
			t.Errorf("%s: the account's goal = %v, want %v", step.name, goalOf(p), step.want)
		}
		sets := w.goalSets(t, l.child)
		if len(sets) != step.sets {
			t.Fatalf("%s: the log holds %d goal sets, want %d", step.name, len(sets), step.sets)
		}
		// A goal set appended is at the request's time, in whole seconds.
		if at := sets[len(sets)-1].PracticeTime; len(sets) > appended && (at < before || at > after) {
			t.Errorf("%s: the goal set at %d, want between %d and %d", step.name, at, before, after)
		}
		appended = len(sets)
		if now := w.goalNow(t, l.child); !slices.Equal(now, step.want) {
			t.Errorf("%s: the journal's goal = %v, want %v", step.name, now, step.want)
		}
	}
	// An empty goal removes it as no goal does.
	if _, err := w.accounts.SetGoal(l.ctx, &v1.SetGoalRequest{ProfileId: l.child, Goal: &v1.Goal{}}); err != nil {
		t.Fatal(err)
	}
	if sets := w.goalSets(t, l.child); len(sets) != 4 {
		t.Errorf("an empty goal after none appended a goal set: %d", len(sets))
	}

	// The owner's own profile, and no other's.
	got, err := w.setGoal(l, l.adult, area("space"))
	if err != nil || !slices.Equal(goalOf(got.GetProfile()), []string{"area space"}) {
		t.Errorf("the owner's goal = %v, %v", goalOf(got.GetProfile()), err)
	}
	if p := w.profileIn(t, l, l.child); p.GetGoal() != nil {
		t.Errorf("the child's goal after the owner's = %v, want none", p.GetGoal())
	}
}

// A goal the contract does not take is refused, and nothing is written: its
// form, an item new to the goal that is no area of the list or no skill of a
// module connected with a current version, and a profile not the account's,
// with no consent, or whose age is to be given again.
func TestAGoalIsRefusedByTheContract(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	l := w.learner(t)
	adding := module + "/skill/adding"
	w.exec(t, `INSERT INTO connected_modules (profile_id, module_id) VALUES ($1, 'example/none')`, l.child)
	for _, c := range []struct {
		name  string
		items []*v1.GoalItem
		code  connect.Code
		cause v1.Cause
	}{
		{"four items", []*v1.GoalItem{area("logic"), area("numbers"), area("space"), area("language")}, connect.CodeInvalidArgument, 0},
		{"an item twice", []*v1.GoalItem{area("logic"), area("logic")}, connect.CodeInvalidArgument, 0},
		{"an item of neither", []*v1.GoalItem{area("logic"), {}}, connect.CodeInvalidArgument, 0},
		{"an empty area", []*v1.GoalItem{area("")}, connect.CodeInvalidArgument, 0},
		{"an empty skill", []*v1.GoalItem{skill("")}, connect.CodeInvalidArgument, 0},
		{"an area not on the list", []*v1.GoalItem{area("music")}, connect.CodeInvalidArgument, 0},
		{"no full skill ID", []*v1.GoalItem{skill("adding")}, connect.CodeInvalidArgument, 0},
		{"a task's ID", []*v1.GoalItem{skill(module + "/task/pick")}, connect.CodeInvalidArgument, 0},
		{"an ID with an empty part", []*v1.GoalItem{skill("example//skill/adding")}, connect.CodeInvalidArgument, 0},
		{"a module not connected", []*v1.GoalItem{skill("example/other/skill/adding")}, connect.CodeNotFound, v1.Cause_CAUSE_NOT_FOUND},
		{"a module with no current version", []*v1.GoalItem{area("logic"), skill("example/none/skill/x")}, connect.CodeFailedPrecondition, v1.Cause_CAUSE_NO_CURRENT_VERSION},
		{"a skill not of the graph", []*v1.GoalItem{skill(module + "/skill/nope")}, connect.CodeNotFound, v1.Cause_CAUSE_NOT_FOUND},
		{"a skill of the area's place after a bad one", []*v1.GoalItem{skill(adding), area("music")}, connect.CodeInvalidArgument, 0},
	} {
		_, err := w.setGoal(l, l.child, c.items...)
		if connect.CodeOf(err) != c.code {
			t.Errorf("%s: %v, want %v", c.name, err, c.code)
			continue
		}
		refusedAs(t, err, c.code, c.cause)
	}

	_, err := w.setGoal(l, w.child(t, l, "under_13", false), area("logic"))
	refusedAs(t, err, connect.CodeFailedPrecondition, v1.Cause_CAUSE_NO_CONSENT)
	// A learner who consents themselves in a country whose age rose above the one
	// the category was given by gives the age again first.
	teen := w.child(t, l, "from_consent_to_18", true)
	w.exec(t, `UPDATE profiles SET country = 'AT' WHERE id = $1`, teen)
	w.exec(t, `UPDATE consents SET applied = 13 WHERE profile_id = $1`, teen)
	_, err = w.setGoal(l, teen, area("logic"))
	refusedAs(t, err, connect.CodeFailedPrecondition, v1.Cause_CAUSE_AGE_NEEDED)
	// The checks hold the right on the profile: another account's is no profile.
	other := w.learner(t)
	_, err = w.setGoal(l, other.child, area("logic"))
	refusedAs(t, err, connect.CodeNotFound, v1.Cause_CAUSE_NO_PROFILE)
	_, err = w.setGoal(l, uuid.NewString(), area("logic"))
	refusedAs(t, err, connect.CodeNotFound, v1.Cause_CAUSE_NO_PROFILE)

	for _, p := range []string{l.child, teen, other.child} {
		if sets := w.goalSets(t, p); len(sets) != 0 {
			t.Errorf("after the refusals the journal of %s holds %d goal sets", p, len(sets))
		}
		if goal, err := store.Goal(t.Context(), w.pool, p); err != nil || goal != nil {
			t.Errorf("after the refusals the goal of %s = %v, %v", p, goal, err)
		}
	}
}

// A skill of a module solved on the sheet is no item of a goal: the engine's
// choice never gives its tasks.
func TestASkillOfAModuleOnTheSheetIsNoItem(t *testing.T) {
	t.Parallel()

	w := sheetWorldOf(t, gate(t, "", config.RungFull), nil)
	l := w.learner(t)
	_, err := w.setGoal(l, l.child, skill(module+"/skill/adding"))
	refusedAs(t, err, connect.CodeInvalidArgument, v1.Cause_CAUSE_UNSPECIFIED)
}

// An item the goal holds stays as it was set, though it leads to no skill now —
// its skill retired, its module disconnected, its area no longer on the list —:
// the adult reorders or removes it, and a goal that names it again with a new
// item is taken. The same item new to the goal is refused.
func TestAnItemTheGoalHoldsStaysThoughItLeadsNowhere(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	l := w.learner(t)
	adding, gone := module+"/skill/adding", module+"/skill/gone"
	if _, err := w.setGoal(l, l.child, skill(adding)); err != nil {
		t.Fatal(err)
	}
	// A skill a later version retired and an area a later format left out, as
	// an earlier release would have taken them.
	w.exec(t, `INSERT INTO goal_items (profile_id, place, skill) VALUES ($1, 2, $2)`, l.child, gone)
	w.exec(t, `INSERT INTO goal_items (profile_id, place, area) VALUES ($1, 3, 'music')`, l.child)

	_, err := w.setGoal(l, l.adult, skill(gone))
	refusedAs(t, err, connect.CodeNotFound, v1.Cause_CAUSE_NOT_FOUND)
	_, err = w.setGoal(l, l.adult, area("music"))
	refusedAs(t, err, connect.CodeInvalidArgument, v1.Cause_CAUSE_UNSPECIFIED)

	reordered := []string{"area music", "skill " + gone, "skill " + adding}
	got, err := w.setGoal(l, l.child, area("music"), skill(gone), skill(adding))
	if err != nil || !slices.Equal(goalOf(got.GetProfile()), reordered) {
		t.Fatalf("the goal reordered = %v, %v; want %v", goalOf(got.GetProfile()), err, reordered)
	}
	if now := w.goalNow(t, l.child); !slices.Equal(now, reordered) {
		t.Errorf("the journal's goal = %v, want %v", now, reordered)
	}

	// The module disconnected: its skill stays, and a new skill of it is refused.
	w.exec(t, `DELETE FROM connected_modules WHERE profile_id = $1`, l.child)
	kept := []string{"skill " + adding, "area music", "area numbers"}
	got, err = w.setGoal(l, l.child, skill(adding), area("music"), area("numbers"))
	if err != nil || !slices.Equal(goalOf(got.GetProfile()), kept) {
		t.Fatalf("the goal with a new area = %v, %v; want %v", goalOf(got.GetProfile()), err, kept)
	}
	_, err = w.setGoal(l, l.child, skill(adding), skill(module+"/skill/comparing"))
	refusedAs(t, err, connect.CodeNotFound, v1.Cause_CAUSE_NOT_FOUND)
	if sets := w.goalSets(t, l.child); len(sets) != 3 {
		t.Errorf("the journal holds %d goal sets, want 3", len(sets))
	}
	if now := w.goalNow(t, l.child); !slices.Equal(now, kept) {
		t.Errorf("the journal's goal = %v, want %v", now, kept)
	}
}

// A goal on a database that fails is unavailable, wherever it fails, and
// nothing of it is written.
func TestAGoalOnADatabaseThatFailsIsUnavailable(t *testing.T) {
	t.Parallel()

	for _, failOn := range []string{"UPDATE skill_states", "FROM goal_items g WHERE g.profile_id = $1", "FROM connected_modules",
		"INSERT INTO evidence (profile_id, seq, goal_set_id", "DELETE FROM goal_items", "INSERT INTO goal_items",
		"FROM consents WHERE profile_id"} {
		t.Run(failOn, func(t *testing.T) {
			t.Parallel()

			built(t)
			w := worldOf(t, gate(t, "", config.RungFull), nil, func(p *pgxpool.Pool) rpc.DB { return &failing{Pool: p, failOn: failOn} })
			l := w.learner(t)
			_, err := w.setGoal(l, l.child, skill(module+"/skill/adding"))
			if connect.CodeOf(err) != connect.CodeUnavailable {
				t.Errorf("the goal = %v, want unavailable", err)
			}
			if goal, err := store.Goal(t.Context(), w.pool, l.child); err != nil || goal != nil {
				t.Errorf("the goal after a failure = %v, %v; want none", goal, err)
			}
		})
	}
}
