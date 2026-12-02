package learning

import (
	"context"

	"connectrpc.com/connect/v2"
	"github.com/altnovatrail/engine"
	v1 "github.com/altnovatrail/spec/contracts/novatrail/api/v1"
	"github.com/jackc/pgx/v5"

	"github.com/altnovatrail/api/internal/authz"
	"github.com/altnovatrail/api/internal/rpc"
	"github.com/altnovatrail/api/internal/store"
)

// PreviewGoal gives the first skills toward the goal for the tutor — the
// profile's, or the draft of the goal sheet the request names — as the
// engine's rule of the goal takes them at the time of the request, each with
// its module and the number of the goal's item it leads to. A learning action
// holds can_learn, which the checks hold; an adult's holds can_view, which the
// handler checks; either is refused for the consent and the age, as a learning
// request is. A draft of a form SetGoal refuses is invalid_argument; an item of
// it that leads to no skill gives none, as an item of a saved goal. No goal, or
// a draft with no items, gives no skill and asks the engine nothing.
//
// The engine gets what a choice across the modules gives it, the count of the
// choices aside, which it does not read: the modules of the engine, with their
// skill areas, their pools and lessons by the learner's category on platform
// AI with the AI open — no route to AI and no quota is judged, as the skill map
// counts a skill's tasks —, and the profile's records. It writes nothing: it
// reads in one read-only snapshot, folds the evidence the closed attempts owe
// into the state in memory alone, makes no choice and leaves the open attempt
// open. An input the model or the engine refuses is unavailable, as it is to
// ChooseNext. The draft goes nowhere but to the engine.
func (l *LearningService) PreviewGoal(ctx context.Context, req *v1.PreviewGoalRequest) (*v1.PreviewGoalResponse, error) {
	s := l.s
	profileID := req.GetProfileId()
	switch req.GetAction() {
	case v1.Action_ACTION_LEARNING:
	case v1.Action_ACTION_ADULT:
		caller, _ := rpc.CallerFrom(ctx)
		can, err := l.rights.Can(ctx, caller.AccountID, authz.CanView, profileID)
		switch {
		case err != nil:
			return nil, rpc.Failed(ctx, err)
		case !can:
			return nil, connect.NewError(connect.CodePermissionDenied, "")
		}
	default:
		return nil, rpc.Malformed("action")
	}
	drafted := req.GetDraft() != nil
	draft, err := goalItems(req.GetDraft().GetItems())
	if err != nil {
		return nil, err
	}
	category, err := s.learner(ctx, profileID)
	if err != nil {
		return nil, err
	}
	answer := &v1.PreviewGoalResponse{}
	err = pgx.BeginTxFunc(ctx, s.db, snapshot, func(tx pgx.Tx) error {
		goal := draft
		if !drafted {
			var err error
			if goal, err = store.Goal(ctx, tx, profileID); err != nil {
				return err
			}
		}
		if len(goal) == 0 {
			return nil
		}
		pkgs, err := s.engineModules(ctx, tx, profileID, category)
		if err != nil {
			return err
		}
		looked, err := s.model.Look(ctx, tx, profileID)
		if err != nil {
			return err
		}
		in, _, _, err := s.engineInput(ctx, tx, profileID, category, "", true, pkgs, looked, s.clock())
		if err != nil {
			return err
		}
		withGoal(&in, goal, pkgs)
		skills, err := engine.PreviewGoal(in)
		if err != nil {
			return err
		}
		for _, sk := range skills {
			answer.Skills = append(answer.Skills, &v1.GoalPreviewSkill{Skill: sk.Skill, ModuleId: sk.Module, GoalItem: sk.Item})
		}
		return nil
	})
	if err != nil {
		return nil, refused(ctx, err)
	}
	return answer, nil
}
