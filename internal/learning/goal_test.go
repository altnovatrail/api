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

// goalIn is the goal of the profile of the contract as a line, "numbers
// 2026-12-05T10:00:00Z 2027-01-05T10:00:00Z", empty with none.
func goalIn(p *v1.Profile) string {
	g := p.GetGoal()
	if len(g.GetItems()) == 0 {
		return ""
	}
	return g.GetItems()[0].GetArea() + " " + g.GetSetAt().AsTime().Format(time.RFC3339) + " " + g.GetUntil().AsTime().Format(time.RFC3339)
}

// goalLine is the goal of an area set at at, as goalIn gives it.
func goalLine(area string, at time.Time) string {
	at = at.UTC().Truncate(time.Second)
	return area + " " + at.Format(time.RFC3339) + " " + untilOf(at).Format(time.RFC3339)
}

// untilOf is the end of the month of a goal set at at: the same moment of the
// same day of the next month, or of its last day.
func untilOf(at time.Time) time.Time {
	y, m, d := at.Date()
	last := time.Date(y, m+2, 0, 0, 0, 0, 0, time.UTC).Day()
	return time.Date(y, m+1, min(d, last), at.Hour(), at.Minute(), at.Second(), 0, time.UTC)
}

// endsIn is the ends of the goal of the profile of the contract, a line each,
// "numbers GOAL_END_REASON_REMOVED 2026-12-05T10:00:00Z", the newest first.
func endsIn(p *v1.Profile) []string {
	var out []string
	for _, e := range p.GetGoalEnds() {
		out = append(out, e.GetArea()+" "+e.GetReason().String()+" "+e.GetEndedAt().AsTime().Format(time.RFC3339))
	}
	return out
}

// endLine is an end of the goal of the area, why and when, as endsIn gives it.
func endLine(area string, reason v1.GoalEndReason, at time.Time) string {
	return area + " " + reason.String() + " " + at.UTC().Truncate(time.Second).Format(time.RFC3339)
}

// An adult sets the goal for the tutor, one area for a month, sets it again,
// replaces it and removes it, at a child's profile and at the owner's own: a
// new area goes to the journal of evidence, the same area again starts a new
// month and appends nothing, another area replaces the goal with no end, and a
// removal ends it "removed" and appends a goal of none; a removal with no goal
// changes nothing. The profile gives the goal and its ends, in the answer and
// in the account.
func TestAnAdultSetsReplacesAndRemovesTheGoal(t *testing.T) {
	t.Parallel()

	w := areasWorld(t)
	l := w.learner(t)
	// The clock stands at a second's last millisecond: every time of a request is its whole second,
	// and no request falls into the next.
	w.clock.set(time.Now().Truncate(time.Second).Add(999 * time.Millisecond))
	if got := w.profileIn(t, l, l.child); got.GetGoal() != nil || got.GetGoalEnds() != nil {
		t.Fatalf("a new profile's goal = %v and ends %v, want none", got.GetGoal(), got.GetGoalEnds())
	}

	var removedAt time.Time
	steps := []struct {
		name  string
		items []*v1.GoalItem
		goal  func(at time.Time) string
		ends  func() []string
		want  []string
		sets  int
	}{
		{"set", []*v1.GoalItem{area("numbers")}, func(at time.Time) string { return goalLine("numbers", at) }, nil, []string{"area numbers"}, 1},
		{"set again", []*v1.GoalItem{area("numbers")}, func(at time.Time) string { return goalLine("numbers", at) }, nil, []string{"area numbers"}, 1},
		{"replaced", []*v1.GoalItem{area("logic")}, func(at time.Time) string { return goalLine("logic", at) }, nil, []string{"area logic"}, 2},
		{"removed", nil, func(time.Time) string { return "" },
			func() []string {
				return []string{endLine("logic", v1.GoalEndReason_GOAL_END_REASON_REMOVED, removedAt)}
			}, nil, 3},
		{"removed again", nil, func(time.Time) string { return "" },
			func() []string {
				return []string{endLine("logic", v1.GoalEndReason_GOAL_END_REASON_REMOVED, removedAt)}
			}, nil, 3},
	}
	appended := 0
	for _, step := range steps {
		w.clock.move(time.Minute)
		at := w.clock.now()
		if step.name == "removed" {
			removedAt = at
		}
		got, err := w.setGoal(l, l.child, step.items...)
		if err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}
		want := step.goal(at)
		var ends []string
		if step.ends != nil {
			ends = step.ends()
		}
		if goalIn(got.GetProfile()) != want || !slices.Equal(endsIn(got.GetProfile()), ends) || got.GetProfile().GetProfileId() != l.child {
			t.Errorf("%s: the answer's goal = %q, ends %v; want %q, %v", step.name, goalIn(got.GetProfile()), endsIn(got.GetProfile()), want, ends)
		}
		if p := w.profileIn(t, l, l.child); goalIn(p) != want || !slices.Equal(endsIn(p), ends) {
			t.Errorf("%s: the account's goal = %q, ends %v; want %q, %v", step.name, goalIn(p), endsIn(p), want, ends)
		}
		sets := w.goalSets(t, l.child)
		if len(sets) != step.sets {
			t.Fatalf("%s: the log holds %d goal sets, want %d", step.name, len(sets), step.sets)
		}
		// A goal set appended is at the request's time, in whole seconds.
		if set := sets[len(sets)-1].PracticeTime; len(sets) > appended && set != at.Unix() {
			t.Errorf("%s: the goal set at %d, want %d", step.name, set, at.Unix())
		}
		appended = len(sets)
		if now := w.goalNow(t, l.child); !slices.Equal(now, step.want) {
			t.Errorf("%s: the journal's goal = %v, want %v", step.name, now, step.want)
		}
	}
	// An empty goal removes it as no goal does: with none, nothing.
	if _, err := w.accounts.SetGoal(l.ctx, &v1.SetGoalRequest{ProfileId: l.child, Goal: &v1.Goal{}}); err != nil {
		t.Fatal(err)
	}
	if sets := w.goalSets(t, l.child); len(sets) != 3 {
		t.Errorf("an empty goal after none appended a goal set: %d", len(sets))
	}

	// The owner's own profile, and no other's.
	got, err := w.setGoal(l, l.adult, area("numbers"))
	if err != nil || goalIn(got.GetProfile()) != goalLine("numbers", w.clock.now()) {
		t.Errorf("the owner's goal = %q, %v", goalIn(got.GetProfile()), err)
	}
	if p := w.profileIn(t, l, l.child); p.GetGoal() != nil {
		t.Errorf("the child's goal after the owner's = %v, want none", p.GetGoal())
	}
}

// A goal the contract does not take is refused, and nothing is written: its
// form — more than one item, an item of a skill or of neither, an area that is
// no code of the list —, and a profile not the account's, with no consent, or
// whose age is to be given again.
func TestAGoalIsRefusedByTheContract(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	l := w.learner(t)
	for _, c := range []struct {
		name  string
		items []*v1.GoalItem
	}{
		{"two items", []*v1.GoalItem{area("logic"), area("numbers")}},
		{"an item twice", []*v1.GoalItem{area("logic"), area("logic")}},
		{"an item of a skill", []*v1.GoalItem{skill(module + "/skill/adding")}},
		{"an item of neither", []*v1.GoalItem{{}}},
		{"an empty area", []*v1.GoalItem{area("")}},
		{"an empty skill", []*v1.GoalItem{skill("")}},
		{"an area not on the list", []*v1.GoalItem{area("music")}},
	} {
		_, err := w.setGoal(l, l.child, c.items...)
		refusedAs(t, err, connect.CodeInvalidArgument, v1.Cause_CAUSE_UNSPECIFIED)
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
		if _, held, err := store.GoalOf(t.Context(), w.pool, p); err != nil || held {
			t.Errorf("after the refusals %s has a goal: %v, %v", p, held, err)
		}
	}
}

// A goal on a database that fails is unavailable, wherever it fails, and
// nothing of it is written.
func TestAGoalOnADatabaseThatFailsIsUnavailable(t *testing.T) {
	t.Parallel()

	for _, failOn := range []string{"UPDATE skill_states", "FROM goals g JOIN profiles", "INSERT INTO evidence (profile_id, seq, goal_set_id",
		"INSERT INTO goals", "FROM consents WHERE profile_id"} {
		t.Run(failOn, func(t *testing.T) {
			t.Parallel()

			built(t)
			w := worldOf(t, gate(t, "", config.RungFull), nil, func(p *pgxpool.Pool) rpc.DB { return &failing{Pool: p, failOn: failOn} })
			l := w.learner(t)
			_, err := w.setGoal(l, l.child, area("numbers"))
			if connect.CodeOf(err) != connect.CodeUnavailable {
				t.Errorf("the goal = %v, want unavailable", err)
			}
			if _, held, err := store.GoalOf(t.Context(), w.pool, l.child); err != nil || held {
				t.Errorf("the goal after a failure = %v, %v; want none", held, err)
			}
		})
	}
}
