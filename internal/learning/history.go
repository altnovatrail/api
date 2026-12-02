package learning

import (
	"context"
	"time"

	learnermodel "github.com/altnovatrail/learner-model"
	v1 "github.com/altnovatrail/spec/contracts/novatrail/api/v1"
	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/altnovatrail/api/internal/model"
	"github.com/altnovatrail/api/internal/store"
)

// GetMapHistory is the history of the cognitive map: the state of the skills
// of the modules of the map at the end of each of the last twelve weeks,
// Monday to Sunday by the time zone of the request, the current week last and
// as the map gives it at the request, but no week before the one the profile
// was created in; and each item of the goal for the tutor with the moment from
// which it has stood in the goal.
//
// A past week is the learner model replayed over the log up to midnight on the
// Monday after it, read at that moment through the modules' current versions
// with the learner's grade now, and its tasks passed are counted of the
// attempts closed before then on the pool of the current version; the modules,
// their order and their digests are the map's, in every week. The checks, the
// consent, the age and the time zone go as for the map.
//
// It reads in one read-only snapshot, as the map does, and writes nothing but
// the cache of the replays, in a transaction of its own after it, when it
// replayed them: Model.History and Model.KeepHistory. The ends of the weeks are
// moments, and the zone goes nowhere but to their count.
func (p *ProgressService) GetMapHistory(ctx context.Context, req *v1.GetMapHistoryRequest) (*v1.GetMapHistoryResponse, error) {
	s := p.s
	zone, err := timeZone(req.GetTimeZone())
	if err != nil {
		return nil, err
	}
	profileID := req.GetProfileId()
	category, err := s.viewer(ctx, req.GetAction(), profileID)
	if err != nil {
		return nil, err
	}
	answer := &v1.GetMapHistoryResponse{}
	var history model.History
	err = pgx.BeginTxFunc(ctx, s.db, snapshot, func(tx pgx.Tx) error {
		now := s.clock()
		connected, err := store.ConnectedModules(ctx, tx, profileID)
		if err != nil {
			return err
		}
		pkgs, ids := s.mapModules(connected, category)
		created, err := store.ProfileCreated(ctx, tx, profileID)
		if err != nil {
			return err
		}
		goal, err := s.model.Goal(ctx, tx, profileID)
		if err != nil {
			return err
		}
		for _, g := range goal {
			answer.GoalItems = append(answer.GoalItems, &v1.GoalItemSince{Item: goalItemProto(g.Item),
				SetAt: timestamppb.New(time.Unix(g.SetAt, 0))})
		}
		begins := weekBegins(now, zone, created)
		for _, begin := range begins {
			answer.Weeks = append(answer.Weeks, &v1.HistoryWeek{BeginsAt: timestamppb.New(begin)})
		}
		if len(pkgs) == 0 {
			return nil
		}
		if history, err = s.model.History(ctx, tx, profileID, begins[1:]); err != nil {
			return err
		}
		closed, err := store.ClosedAttempts(ctx, tx, profileID, "")
		if err != nil {
			return err
		}
		closed = history.Now.Closed(closed)
		graphs := s.model.Graphs(ids)
		for i, week := range answer.Weeks {
			state, at, attempts := history.Now, now, closed
			if i < len(history.Weeks) {
				state, at, attempts = history.Weeks[i], begins[i+1], closedBefore(closed, begins[i+1])
			}
			read, err := s.model.Read(state, at, ids)
			if err != nil {
				return err
			}
			week.Modules = moduleSkills(pkgs, read, s.tasksPassed(pkgs, category, firstTriesOf(attempts, graphs)))
		}
		return nil
	})
	if err != nil {
		return nil, refused(ctx, err)
	}
	if history.Keeps() {
		if err := s.write(ctx, func(tx pgx.Tx, _ time.Time) error {
			return s.model.KeepHistory(ctx, tx, profileID, history)
		}); err != nil {
			return nil, err
		}
	}
	return answer, nil
}

// closedBefore is, of the closed attempts, the last closed first, those closed
// before the moment.
func closedBefore(closed []store.ClosedAttempt, moment time.Time) []store.ClosedAttempt {
	for i, a := range closed {
		if a.ClosedAt.Before(moment) {
			return closed[i:]
		}
	}
	return nil
}

// goalItemProto is an item of the goal for the tutor as the contract gives it.
func goalItemProto(item learnermodel.GoalItem) *v1.GoalItem {
	if item.Area != "" {
		return &v1.GoalItem{Item: &v1.GoalItem_Area{Area: item.Area}}
	}
	return &v1.GoalItem{Item: &v1.GoalItem_Skill{Skill: item.Skill}}
}
