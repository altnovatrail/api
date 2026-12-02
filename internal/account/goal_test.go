package account_test

import (
	"context"
	"errors"
	"testing"

	"connectrpc.com/connect/v2"
	v1 "github.com/altnovatrail/spec/contracts/novatrail/api/v1"
	"google.golang.org/protobuf/proto"

	"github.com/altnovatrail/api/internal/account"
	"github.com/altnovatrail/api/internal/store"
)

// goals is what sets the goals: it gives the profile it holds, with the goal
// named, or its refusal.
type goals struct {
	profile store.Profile
	refusal error
	got     *v1.Goal
}

func (g *goals) SetGoal(_ context.Context, profileID string, goal *v1.Goal) (store.Profile, error) {
	g.got = goal
	if g.refusal != nil {
		return store.Profile{}, g.refusal
	}
	p := g.profile
	p.ID = profileID
	return p, nil
}

// The goal is set by what sets the goals, and the answer is the profile with
// its goal, its items in order, each an area or a skill; its refusal is the
// answer's. With nothing that sets goals, as a server that holds no packages,
// setting a goal is unimplemented.
func TestAGoalIsSetByTheGoalsAndAnsweredWithTheProfile(t *testing.T) {
	t.Parallel()

	g := &goals{profile: store.Profile{Pseudonym: "Owl", AgeCategory: "adult",
		Goal: []store.GoalItem{{Skill: "example/choices/skill/adding"}, {Area: "numbers"}}}}
	s := account.New(nil, nil, nil, account.WithGoals(g))
	goal := &v1.Goal{Items: []*v1.GoalItem{
		{Item: &v1.GoalItem_Skill{Skill: "example/choices/skill/adding"}},
		{Item: &v1.GoalItem_Area{Area: "numbers"}},
	}}
	got, err := s.SetGoal(t.Context(), &v1.SetGoalRequest{ProfileId: "p", Goal: goal})
	if err != nil {
		t.Fatal(err)
	}
	if !proto.Equal(got.GetProfile().GetGoal(), goal) || got.GetProfile().GetProfileId() != "p" || !proto.Equal(g.got, goal) {
		t.Errorf("the answer = %v, the goal given = %v; want the profile p with %v", got, g.got, goal)
	}

	g.profile.Goal = nil
	if got, err := s.SetGoal(t.Context(), &v1.SetGoalRequest{ProfileId: "p"}); err != nil || got.GetProfile().Goal != nil {
		t.Errorf("the goal removed = %v, %v; want a profile with none", got, err)
	}

	g.refusal = connect.NewError(connect.CodeInvalidArgument, "goal")
	if _, err := s.SetGoal(t.Context(), &v1.SetGoalRequest{ProfileId: "p", Goal: goal}); !errors.Is(err, g.refusal) {
		t.Errorf("a refusal = %v, want %v", err, g.refusal)
	}

	_, err = account.New(nil, nil, nil).SetGoal(t.Context(), &v1.SetGoalRequest{})
	if connect.CodeOf(err) != connect.CodeUnimplemented {
		t.Errorf("SetGoal with nothing that sets goals = %v, want unimplemented", err)
	}
}
