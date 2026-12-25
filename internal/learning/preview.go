package learning

import (
	"context"

	"github.com/altnovatrail/engine"
	v1 "github.com/altnovatrail/spec/contracts/novatrail/api/v1"
	"github.com/altnovatrail/spec/types/formatv0"
	"github.com/jackc/pgx/v5"

	"github.com/altnovatrail/api/internal/rpc"
	"github.com/altnovatrail/api/internal/store"
)

// PreviewGoal gives the first skills toward the profile's goal for the tutor
// as the engine's rule of the goal takes them at the time of the request, each
// with its module. The checks take the right by the action — the learner's
// can_learn, an adult's can_view —, and either is refused for the consent and
// the age, as a learning request is. A draft is invalid_argument: the goal has
// no sheet. No goal gives no skill and asks the engine nothing.
//
// The engine gets what the check of the goal's end gets, goalInput: the
// modules of the engine, with their skill areas, their pools and lessons by
// the learner's category on platform AI with the AI open — no route to AI and
// no quota is judged, as the skill map counts a skill's tasks —, and the
// profile's records. It reads in one read-only snapshot, folds the evidence
// the closed attempts owe into the state in memory alone, makes no choice and
// leaves the open attempt open; on the same input it checks the goal's end, and
// a goal that ended gives no skill and is ended in a write of its own, which
// alone it writes. An input the model or the engine refuses is unavailable, as
// it is to ChooseNext.
func (l *LearningService) PreviewGoal(ctx context.Context, req *v1.PreviewGoalRequest) (*v1.PreviewGoalResponse, error) {
	s, err := l.s.load(ctx)
	if err != nil {
		return nil, err
	}
	profileID := req.GetProfileId()
	if req.GetDraft() != nil {
		return nil, rpc.Malformed("draft")
	}
	category, err := s.learner(ctx, profileID)
	if err != nil {
		return nil, err
	}
	// A goal the snapshot judged ended that the write, judging again on the state
	// settled, finds standing is previewed again, once.
	for range 2 {
		answer, ended, err := s.preview(ctx, profileID, category)
		if err != nil || !ended {
			return answer, err
		}
		if ended, err = s.endGoalNow(ctx, profileID); err != nil || ended {
			return &v1.PreviewGoalResponse{}, err
		}
	}
	return &v1.PreviewGoalResponse{}, nil
}

// preview is the preview of the profile's goal of category in one read-only
// snapshot, or true when the goal ended by its check there, with no skill.
func (s *Service) preview(ctx context.Context, profileID string, category formatv0.AgeCategory) (*v1.PreviewGoalResponse, bool, error) {
	answer := &v1.PreviewGoalResponse{}
	ended := false
	err := pgx.BeginTxFunc(ctx, s.db, snapshot, func(tx pgx.Tx) error {
		goal, ok, err := store.GoalOf(ctx, tx, profileID)
		if err != nil || !ok {
			return err
		}
		looked, err := s.model.Look(ctx, tx, profileID)
		if err != nil {
			return err
		}
		now := s.clock()
		in, pkgs, err := s.goalInput(ctx, tx, profileID, category, goal.Area, looked, now)
		if err != nil {
			return err
		}
		if _, ended, err = s.goalEnd(ctx, tx, profileID, goal.Goal, in, pkgs, looked, now); err != nil || ended {
			return err
		}
		skills, err := engine.PreviewGoal(in)
		if err != nil {
			return err
		}
		for _, sk := range skills {
			answer.Skills = append(answer.Skills, &v1.GoalPreviewSkill{Skill: sk.Skill, ModuleId: sk.Module})
		}
		return nil
	})
	if err != nil {
		return nil, false, refused(ctx, err)
	}
	return answer, ended, nil
}
