package learning

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"sync"
	"time"

	"github.com/altnovatrail/engine"
	learnermodel "github.com/altnovatrail/learner-model"
	"github.com/altnovatrail/module-kit/modulepackage"
	"github.com/altnovatrail/spec"
	v1 "github.com/altnovatrail/spec/contracts/novatrail/api/v1"
	"github.com/altnovatrail/spec/types/formatv0"
	"github.com/jackc/pgx/v5"

	"github.com/altnovatrail/api/internal/consentage"
	"github.com/altnovatrail/api/internal/model"
	"github.com/altnovatrail/api/internal/rpc"
	"github.com/altnovatrail/api/internal/store"
)

// The cognitive map's thresholds a goal for the tutor ends by its result at:
// the word "confident" of an ability's level begins at reachedLevel, and an
// area of fewer than fewTasks tasks has "few data", on which no word of a level
// stands. They are the map's, not the contract's: app words a level by them.
const (
	reachedLevel = 80
	fewTasks     = 20
)

// Goals sets the goal for the tutor of a profile, and checks its end, for
// AccountService, whose answers give the profile.
type Goals struct{ s handled }

// Goals is the Goals of s, on db.
func (s *Service) Goals(db rpc.DB) *Goals { return &Goals{s: handled{s.on(db)}} }

// SetGoal makes the area of goal the goal for the tutor of the profile, or with
// no item removes it, an adult's action with the right can_manage, which the
// checks hold, and gives the profile with its goal. More than one item, an item
// of a skill or of neither, and an area that is no code of the module format's
// closed list are invalid_argument. The profile's consent is confirmed and its
// age needs no restating, as for a learning request: the goal is processing of
// the learner's data.
//
// It checks the end of the goal first, as every reading of it does, and then:
// another area replaces the goal with no end of the one before, and goes to
// the journal of evidence; the area of the goal again starts a new month and
// appends nothing; a removal ends the goal "removed" and goes to the journal,
// and with no goal changes nothing. So the method repeats by the state of the
// profile, with no idempotency key. Its month begins at the request's time in
// whole seconds; all of it is one transaction.
func (g *Goals) SetGoal(ctx context.Context, profileID string, goal *v1.Goal) (store.Profile, error) {
	s, err := g.s.load(ctx)
	if err != nil {
		return store.Profile{}, err
	}
	area, err := goalArea(goal.GetItems())
	if err != nil {
		return store.Profile{}, err
	}
	if _, err := s.learner(ctx, profileID); err != nil {
		return store.Profile{}, err
	}
	caller, _ := rpc.CallerFrom(ctx)
	var p store.Profile
	err = s.write(ctx, func(tx pgx.Tx, now time.Time) error {
		settled, err := s.model.Settle(ctx, tx, profileID, now)
		if err != nil {
			return err
		}
		if err := s.endGoal(ctx, tx, profileID, &settled, now); err != nil {
			return err
		}
		held, ok, err := store.GoalOf(ctx, tx, profileID)
		if err != nil {
			return err
		}
		at := now.Truncate(time.Second)
		switch {
		case area == "" && ok:
			err = s.writeEnd(ctx, tx, profileID, &settled, store.GoalEnd{Area: held.Area, Reason: store.GoalRemoved, EndedAt: at}, now)
		case area != "":
			if !ok || held.Area != area {
				if _, err := s.model.SetGoal(ctx, tx, profileID, settled, []learnermodel.GoalItem{{Area: area}}, at); err != nil {
					return err
				}
			}
			err = store.WriteGoal(ctx, tx, profileID, store.Goal{Area: area, SetAt: at, Until: monthAfter(at)})
		}
		if err != nil {
			return err
		}
		p, err = store.ProfileWithConsent(ctx, tx, caller.AccountID, profileID)
		return err
	})
	if err != nil {
		return store.Profile{}, err
	}
	return p, nil
}

// EndGoal checks the end of the goal for the tutor of the profile, as
// GetAccount reads it, and says whether it ended.
func (g *Goals) EndGoal(ctx context.Context, profileID string) (bool, error) {
	s, err := g.s.load(ctx)
	if err != nil {
		return false, err
	}
	ended, err := s.checkGoal(ctx, profileID)
	if err != nil {
		return false, refused(ctx, err)
	}
	return ended, nil
}

// goalArea is the area of a goal as the request names it, empty for no item,
// or invalid_argument for more than one item, an item of a skill or of
// neither, and an area that is no code of the module format's closed list.
func goalArea(items []*v1.GoalItem) (string, error) {
	switch len(items) {
	case 0:
		return "", nil
	case 1:
	default:
		return "", rpc.Malformed("goal")
	}
	item, ok := items[0].GetItem().(*v1.GoalItem_Area)
	if !ok {
		return "", rpc.Malformed("goal")
	}
	list, err := areas()
	if err != nil {
		return "", err
	}
	if _, ok := list[formatv0.Area(item.Area)]; !ok {
		return "", rpc.Malformed("goal")
	}
	return item.Area, nil
}

// monthAfter is the end of the month of a goal set at at: the same moment of
// the same day of the next month in UTC, or of that month's last day when it
// has no such day.
func monthAfter(at time.Time) time.Time {
	at = at.UTC()
	year, month, day := at.Date()
	last := time.Date(year, month+2, 0, 0, 0, 0, 0, time.UTC).Day()
	return time.Date(year, month+1, min(day, last), at.Hour(), at.Minute(), at.Second(), at.Nanosecond(), time.UTC)
}

// endGoal checks the end of the profile's goal for the tutor at now, in tx,
// its state settled, and writes the end it finds.
func (s *Service) endGoal(ctx context.Context, tx pgx.Tx, profileID string, settled *model.Settled, now time.Time) error {
	held, ok, err := store.GoalOf(ctx, tx, profileID)
	if err != nil || !ok {
		return err
	}
	end, ended, err := s.judgeGoal(ctx, tx, profileID, held, *settled, now)
	if err != nil || !ended {
		return err
	}
	return s.writeEnd(ctx, tx, profileID, settled, end, now)
}

// writeEnd removes the profile's goal for the tutor by its end, which goes to
// the journal of evidence as a goal of none, after the settled state, which it
// moves on to the journal's new last evidence.
func (s *Service) writeEnd(ctx context.Context, tx pgx.Tx, profileID string, settled *model.Settled, end store.GoalEnd, now time.Time) error {
	next, err := s.model.SetGoal(ctx, tx, profileID, *settled, nil, now.Truncate(time.Second))
	if err != nil {
		return err
	}
	*settled = next
	return store.EndGoal(ctx, tx, profileID, end, now)
}

// checkGoal checks the end of the profile's goal for the tutor for a reading
// of it outside a write: judged in a read-only snapshot on Model.Look, and
// written only once an end is found, in a write that settles the state and
// judges it again under the settling's lock. It says whether the goal ended.
func (s *Service) checkGoal(ctx context.Context, profileID string) (bool, error) {
	if ok, err := s.goalChecked(ctx, profileID); err != nil || !ok {
		return false, err
	}
	ended := false
	err := pgx.BeginTxFunc(ctx, s.db, snapshot, func(tx pgx.Tx) error {
		held, ok, err := store.GoalOf(ctx, tx, profileID)
		if err != nil || !ok {
			return err
		}
		looked, err := s.model.Look(ctx, tx, profileID)
		if err != nil {
			return err
		}
		_, ended, err = s.judgeGoal(ctx, tx, profileID, held, looked, s.clock())
		return err
	})
	if err != nil || !ended {
		return false, err
	}
	return s.endGoalNow(ctx, profileID)
}

// goalChecked says whether the end of the profile's goal is checked on a
// reading: only while its consent is confirmed and its age needs no restating,
// as for a learning request, since the check reads the learner's records and
// its end writes them. A profile gone is not checked.
func (s *Service) goalChecked(ctx context.Context, profileID string) (bool, error) {
	caller, _ := rpc.CallerFrom(ctx)
	l, err := store.LearnerOf(ctx, s.db, caller.AccountID, profileID)
	switch {
	case errors.Is(err, store.ErrNoProfile):
		return false, nil
	case err != nil:
		return false, err
	}
	return l.Consented && !consentage.Spec().AskAgain(l.AgeCategory, l.Applied, l.Country, time.Now()), nil
}

// endGoalNow ends the profile's goal for the tutor in a write of its own, when
// its end, judged again on the state settled, holds, and says whether it did.
func (s *Service) endGoalNow(ctx context.Context, profileID string) (bool, error) {
	ended := false
	err := s.write(ctx, func(tx pgx.Tx, now time.Time) error {
		// The goal is read under the settling's lock, as SetGoal writes it: one read
		// before could be one a goal set meanwhile replaced.
		settled, err := s.model.Settle(ctx, tx, profileID, now)
		if err != nil {
			return err
		}
		held, ok, err := store.GoalOf(ctx, tx, profileID)
		if err != nil || !ok {
			return err
		}
		end, found, err := s.judgeGoal(ctx, tx, profileID, held, settled, now)
		if err != nil || !found {
			return err
		}
		ended = true
		return s.writeEnd(ctx, tx, profileID, &settled, end, now)
	})
	return ended, err
}

// judgeGoal is the end of the profile's goal held at now, by the profile's
// state, as goalEnd judges it on the input of the engine's preview of the
// goal; its month over asks the engine nothing. An input the model or the
// engine refuses leaves the result unjudged, and the goal stands but for its
// month.
func (s *Service) judgeGoal(ctx context.Context, tx pgx.Tx, profileID string, held store.HeldGoal, state model.Settled, now time.Time) (store.GoalEnd, bool, error) {
	if end, over := monthOver(held.Goal, now); over {
		return end, true, nil
	}
	in, pkgs, err := s.goalInput(ctx, tx, profileID, formatv0.AgeCategory(held.AgeCategory), held.Area, state, now)
	if none := (*errNoChoice)(nil); errors.As(err, &none) {
		return store.GoalEnd{}, false, nil
	}
	if err != nil {
		return store.GoalEnd{}, false, err
	}
	return s.goalEnd(ctx, tx, profileID, held.Goal, in, pkgs, state, now)
}

// monthOver is the end of goal by its month at now: once now is at its until
// or past it, ended at until itself.
func monthOver(goal store.Goal, now time.Time) (store.GoalEnd, bool) {
	if now.Before(goal.Until) {
		return store.GoalEnd{}, false
	}
	return store.GoalEnd{Area: goal.Area, Reason: store.GoalMonthOver, EndedAt: goal.Until}, true
}

// goalInput is what the engine reads of the profile of category, its state
// at now, for the goal for the tutor area: the modules of the engine with
// their skill areas, their pools and lessons by the learner's category on
// platform AI with the AI open — no route to AI and no quota is judged, as the
// skill map counts a skill's tasks —, the profile's records and the goal; the
// count of the choices across the modules, which neither the preview nor the
// check of the goal's end reads, is not counted. The model refusing the state
// is errNoChoice.
func (s *Service) goalInput(ctx context.Context, tx pgx.Tx, profileID string, category formatv0.AgeCategory, area string, state model.Settled,
	now time.Time) (engine.Input, []*modulepackage.Package, error) {
	pkgs, err := s.engineModules(ctx, tx, profileID, category)
	if err != nil {
		return engine.Input{}, nil, err
	}
	in, _, _, err := s.engineInput(ctx, tx, profileID, category, "", true, pkgs, state, now)
	if err != nil {
		return engine.Input{}, nil, err
	}
	withGoal(&in, area, pkgs)
	return in, pkgs, nil
}

// goalEnd is the end of goal at now, on the engine's input in of the preview
// of the goal, of the modules of the engine pkgs, and the profile's state:
// its month over first, ended at its until; then, ended at now in whole
// seconds, its result — the area's ability level over every module of the map,
// as app adds the modules of the profile of abilities up, of reachedLevel or
// more on fewTasks tasks or more —, and only then nothing of its area left to
// do, no skill of it left for the engine, as engine.AreaLeft says. False while
// it stands. The engine refusing in leaves both unjudged.
func (s *Service) goalEnd(ctx context.Context, tx pgx.Tx, profileID string, goal store.Goal, in engine.Input, pkgs []*modulepackage.Package,
	state model.Settled, now time.Time) (store.GoalEnd, bool, error) {
	if end, over := monthOver(goal, now); over {
		return end, true, nil
	}
	left, err := engine.AreaLeft(in)
	if err != nil {
		return store.GoalEnd{}, false, nil
	}
	level, tasks, err := s.areaLevel(ctx, tx, profileID, pkgs, in.Readout, state, goal.Area, now)
	if err != nil {
		return store.GoalEnd{}, false, err
	}
	reason, ended := resultOf(level, tasks, left)
	if !ended {
		return store.GoalEnd{}, false, nil
	}
	return store.GoalEnd{Area: goal.Area, Reason: reason, EndedAt: now.Truncate(time.Second)}, true, nil
}

// resultOf is why a goal ends past its month, by its area's ability level on
// its tasks and by whether a skill of the area is left for the engine: reached
// by the level, whatever is left, since a level reached is the learner's
// success; else nothing left once no skill is, which is none. False while
// neither holds.
func resultOf(level int32, tasks int, left bool) (string, bool) {
	switch {
	case reachedBy(level, tasks):
		return store.GoalReached, true
	case !left:
		return store.GoalNothingLeft, true
	}
	return "", false
}

// reachedBy says whether an area's ability level on its tasks reaches a goal.
func reachedBy(level int32, tasks int) bool { return tasks >= fewTasks && level >= reachedLevel }

// areas is the module format's closed list of areas, each code of its
// areas.yaml at the tag of spec api pins with the area's titles.
var areas = sync.OnceValues(func() (map[formatv0.Area]formatv0.AreaTitles, error) { return readAreas(spec.Format) })

// readAreas is the areas of areas.yaml of the module format fsys, by code, with
// their titles.
func readAreas(fsys fs.FS) (map[formatv0.Area]formatv0.AreaTitles, error) {
	data, err := fs.ReadFile(fsys, "areas.yaml")
	if err != nil {
		return nil, fmt.Errorf("learning: read the areas: %w", err)
	}
	var list formatv0.Areas
	if err := consentage.FromYAML(data, &list); err != nil {
		return nil, fmt.Errorf("learning: read the areas: %w", err)
	}
	out := map[formatv0.Area]formatv0.AreaTitles{}
	for area, entry := range list.Areas {
		out[area] = entry.Title
	}
	return out, nil
}
