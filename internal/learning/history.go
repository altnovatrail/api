package learning

import (
	"context"
	"time"

	learnermodel "github.com/altnovatrail/learner-model"
	"github.com/altnovatrail/module-kit/modulepackage"
	v1 "github.com/altnovatrail/spec/contracts/novatrail/api/v1"
	"github.com/altnovatrail/spec/types/formatv0"
	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/altnovatrail/api/internal/model"
	"github.com/altnovatrail/api/internal/store"
)

// GetMapHistory is the history of the cognitive map: the state of the skills
// of the modules of the map at the end of each of the last twelve weeks,
// Monday to Sunday by the time zone of the request, the current week last and
// as the map gives it at the request, but no week before the one the profile
// was created in; and the area of the goal for the tutor with the moment from
// which it has stood in the goal, once its end is checked.
//
// A past week is the learner model replayed over the log up to midnight on the
// Monday after it, read at that moment through the modules' current versions
// with the learner's grade now, and its tasks passed and its tasks with a try
// are counted of the attempts closed before then on the pool of the current
// version, the same pool in every week; the modules, their order and their
// digests are the map's, in every week. The checks, the consent, the age and
// the time zone go as for the map.
//
// It reads in one read-only snapshot, as the map does, and writes nothing but
// the end of the goal, which checkGoal checks before it, and the cache of the
// replays, in a transaction of its own after it, when it replayed them:
// Model.History and Model.KeepHistory. The ends of the weeks are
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
	if _, err := s.checkGoal(ctx, profileID); err != nil {
		return nil, refused(ctx, err)
	}
	answer := &v1.GetMapHistoryResponse{}
	var history model.History
	err = pgx.BeginTxFunc(ctx, s.db, snapshot, func(tx pgx.Tx) error {
		now := s.clock()
		created, err := store.ProfileCreated(ctx, tx, profileID)
		if err != nil {
			return err
		}
		if answer.GoalItems, err = s.goalSince(ctx, tx, profileID); err != nil {
			return err
		}
		weeks, err := s.weeksOf(ctx, tx, profileID, category, now, zone, created)
		if err != nil {
			return err
		}
		history = weeks.history
		for _, begin := range weeks.begins {
			answer.Weeks = append(answer.Weeks, &v1.HistoryWeek{BeginsAt: timestamppb.New(begin)})
		}
		if len(weeks.pkgs) == 0 {
			return nil
		}
		closed, err := store.ClosedAttempts(ctx, tx, profileID, "")
		if err != nil {
			return err
		}
		closed = history.Now.Closed(closed)
		graphs := s.model.Graphs(weeks.ids)
		for i, week := range answer.Weeks {
			attempts := closed
			if i < len(history.Weeks) {
				attempts = closedBefore(closed, weeks.begins[i+1])
			}
			week.Modules = moduleSkills(weeks.pkgs, weeks.reads[i], s.tasksPassed(weeks.pkgs, category, firstTriesOf(attempts, graphs)))
		}
		return nil
	})
	if err != nil {
		return nil, refused(ctx, err)
	}
	if err := s.keepHistory(ctx, profileID, history); err != nil {
		return nil, err
	}
	return answer, nil
}

// mapWeeks is the cognitive map week by week, as the history and the
// indicators read it: the modules of the map with their IDs, the moments the
// weeks begin at, the learner model of the history, and the map of each week
// read at its end — midnight on the Monday after it, and of the current week
// now —, none with no module of the map.
type mapWeeks struct {
	pkgs    []*modulepackage.Package
	ids     []string
	begins  []time.Time
	history model.History
	reads   []learnermodel.Readout
}

// weeksOf reads, in tx, the cognitive map of the profile, created at created,
// for a learner of category, week by week at now by zone: each past week the
// learner model replayed up to its end, read at that moment through the
// modules' current versions with the learner's grade now, and the current
// week the map now; and the state at each moment of at, replayed and never
// kept. With no module of the map it reads no learner model.
func (s *Service) weeksOf(ctx context.Context, tx pgx.Tx, profileID string, category formatv0.AgeCategory, now time.Time,
	zone *time.Location, created time.Time, at ...time.Time) (mapWeeks, error) {
	connected, err := store.ConnectedModules(ctx, tx, profileID)
	if err != nil {
		return mapWeeks{}, err
	}
	out := mapWeeks{begins: weekBegins(now, zone, created)}
	out.pkgs, out.ids = s.mapModules(connected, category)
	if len(out.pkgs) == 0 {
		return out, nil
	}
	if out.history, err = s.model.History(ctx, tx, profileID, out.begins[1:], at...); err != nil {
		return mapWeeks{}, err
	}
	for i := range out.begins {
		state, end := out.history.Now, now
		if i < len(out.history.Weeks) {
			state, end = out.history.Weeks[i], out.begins[i+1]
		}
		read, err := s.model.Read(state, end, out.ids)
		if err != nil {
			return mapWeeks{}, err
		}
		out.reads = append(out.reads, read)
	}
	return out, nil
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

// goalSince is the area of the profile's goal for the tutor, as one item, with
// the moment from which it has stood in the goal without a break: of the goal
// sets of the journal, learner-model's GoalBefore with no bound, the one that
// set the area last; the goal's set_at when none did. None with no goal.
func (s *Service) goalSince(ctx context.Context, tx pgx.Tx, profileID string) ([]*v1.GoalItemSince, error) {
	goal, ok, err := store.GoalOf(ctx, tx, profileID)
	if err != nil || !ok {
		return nil, err
	}
	since := goal.SetAt
	sets, err := s.model.Goal(ctx, tx, profileID)
	if err != nil {
		return nil, err
	}
	for _, g := range sets {
		if g.Item.Area == goal.Area {
			since = time.Unix(g.SetAt, 0)
		}
	}
	return []*v1.GoalItemSince{{Item: &v1.GoalItem{Item: &v1.GoalItem_Area{Area: goal.Area}}, SetAt: timestamppb.New(since)}}, nil
}
