package learning

import (
	"context"
	"fmt"
	"io/fs"
	"slices"
	"strings"
	"sync"
	"time"

	"connectrpc.com/connect/v2"
	learnermodel "github.com/altnovatrail/learner-model"
	"github.com/altnovatrail/spec"
	v1 "github.com/altnovatrail/spec/contracts/novatrail/api/v1"
	"github.com/altnovatrail/spec/types/formatv0"
	"github.com/jackc/pgx/v5"

	"github.com/altnovatrail/api/internal/consentage"
	"github.com/altnovatrail/api/internal/rpc"
	"github.com/altnovatrail/api/internal/store"
)

// maxGoalItems is the most items a goal for the tutor holds.
const maxGoalItems = 3

// Goals sets the goal for the tutor of a profile, for AccountService, whose
// answer gives the profile.
type Goals struct{ s *Service }

// Goals is the Goals of s, on db.
func (s *Service) Goals(db rpc.DB) *Goals { return &Goals{s: s.on(db)} }

// SetGoal makes goal the whole goal for the tutor of the profile, an adult's
// action with the right can_manage, which the checks hold, and gives the
// profile with its goal. A goal of more than three items, with an item twice or
// with an item of neither an area nor a skill is invalid_argument. The
// profile's consent is confirmed and its age needs no restating, as for a
// learning request: the goal is processing of the learner's data. Only an item
// the profile's goal does not hold yet is checked (goalFits); one it holds is
// taken as it is, though it leads to no skill now. The same items in the same
// order append nothing and answer the profile as it is, so the method repeats
// by the state of the profile, with no idempotency key; any other goal, none
// too, replaces the profile's and goes to the journal of evidence, in one
// transaction, at the request's time in whole seconds.
func (g *Goals) SetGoal(ctx context.Context, profileID string, goal *v1.Goal) (store.Profile, error) {
	s := g.s
	items, err := goalItems(goal.GetItems())
	if err != nil {
		return store.Profile{}, err
	}
	category, err := s.learner(ctx, profileID)
	if err != nil {
		return store.Profile{}, err
	}
	caller, _ := rpc.CallerFrom(ctx)
	var p store.Profile
	err = s.write(ctx, func(tx pgx.Tx, now time.Time) error {
		settled, err := s.model.Settle(ctx, tx, profileID, now)
		if err != nil {
			return err
		}
		held, err := store.Goal(ctx, tx, profileID)
		if err != nil {
			return err
		}
		if !slices.Equal(held, items) {
			if err := s.goalFits(ctx, tx, profileID, category, held, items); err != nil {
				return err
			}
			set := make([]learnermodel.GoalItem, len(items))
			for i, item := range items {
				set[i] = learnermodel.GoalItem{Area: item.Area, Skill: item.Skill}
			}
			if _, err := s.model.SetGoal(ctx, tx, profileID, settled, set, now.Truncate(time.Second)); err != nil {
				return err
			}
			if err := store.WriteGoal(ctx, tx, profileID, items); err != nil {
				return err
			}
		}
		p, err = store.ProfileWithConsent(ctx, tx, caller.AccountID, profileID)
		return err
	})
	if err != nil {
		return store.Profile{}, err
	}
	return p, nil
}

// goalItems is the items of a goal as the request names them, or
// invalid_argument for more than three, an item twice, or an item of neither
// an area nor a skill — an empty one too.
func goalItems(in []*v1.GoalItem) ([]store.GoalItem, error) {
	if len(in) > maxGoalItems {
		return nil, rpc.Malformed("goal")
	}
	var items []store.GoalItem
	for _, it := range in {
		item := store.GoalItem{Area: it.GetArea(), Skill: it.GetSkill()}
		if (item.Area == "") == (item.Skill == "") || slices.Contains(items, item) {
			return nil, rpc.Malformed("goal")
		}
		items = append(items, item)
	}
	return items, nil
}

// goalFits checks each item of items that held, the profile's goal, does not
// hold, in order, as the contract has it: an area of the module format's
// closed list, else invalid_argument; a skill by its full ID, else
// invalid_argument, of a module connected to the profile, else
// CAUSE_NOT_FOUND, with a current version for a learner of category, else
// CAUSE_NO_CURRENT_VERSION, not solved on the sheet, else invalid_argument,
// and of the graph of that version, else CAUSE_NOT_FOUND.
func (s *Service) goalFits(ctx context.Context, tx pgx.Tx, profileID string, category formatv0.AgeCategory, held, items []store.GoalItem) error {
	var connected []store.ConnectedModule
	read := false
	for _, item := range items {
		if slices.Contains(held, item) {
			continue
		}
		if item.Area != "" {
			list, err := areas()
			if err != nil {
				return err
			}
			if _, ok := list[formatv0.Area(item.Area)]; !ok {
				return rpc.Malformed("goal")
			}
			continue
		}
		module, local, ok := fullSkill(item.Skill)
		if !ok {
			return rpc.Malformed("goal")
		}
		if !read {
			var err error
			if connected, err = store.ConnectedModules(ctx, tx, profileID); err != nil {
				return err
			}
			read = true
		}
		if !slices.ContainsFunc(connected, func(c store.ConnectedModule) bool { return c.ModuleID == string(module) }) {
			return store.ErrNotFound
		}
		pkg, ok := s.set.OfferedFor(module, category)
		if !ok {
			return rpc.Refuse(ctx, connect.CodeFailedPrecondition, v1.Cause_CAUSE_NO_CURRENT_VERSION)
		}
		if s.set.OnSheet(module) {
			return rpc.Malformed("goal")
		}
		if graph := pkg.View.SkillGraph; graph == nil || !hasSkill(graph.Skills, local) {
			return store.ErrNotFound
		}
	}
	return nil
}

// fullSkill is the module and the local ID of a skill's full ID,
// `<publisher>/<name>/skill/<ID>`, none of its parts empty; false for any
// other ID.
func fullSkill(id string) (formatv0.ModuleID, formatv0.SkillID, bool) {
	parts := strings.SplitN(id, "/", 4)
	if len(parts) < 4 || slices.Contains(parts, "") || parts[2] != "skill" {
		return "", "", false
	}
	return formatv0.ModuleID(parts[0] + "/" + parts[1]), formatv0.SkillID(parts[3]), true
}

func hasSkill(skills map[formatv0.SkillID]formatv0.Skill, id formatv0.SkillID) bool {
	_, ok := skills[id]
	return ok
}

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
