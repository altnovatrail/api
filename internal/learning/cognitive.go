package learning

import (
	"context"
	"slices"
	"strings"

	learnermodel "github.com/altnovatrail/learner-model"
	"github.com/altnovatrail/module-kit/modulepackage"
	v1 "github.com/altnovatrail/spec/contracts/novatrail/api/v1"
	"github.com/altnovatrail/spec/types/formatv0"
	"github.com/jackc/pgx/v5"

	"github.com/altnovatrail/api/internal/model"
	"github.com/altnovatrail/api/internal/rpc"
	"github.com/altnovatrail/api/internal/store"
)

// GetCognitiveMap is the skill map of every module connected to the profile at
// once, at the time of the request: the modules of the engine — connected, with
// a current version for the learner that the deployment's list names, and not
// solved on the sheet —, by their IDs, each with the digest of its current
// version and the state of its skills as GetSkillMap gives it; and, once the
// profile is older than the window of the indicators, the skills of those
// modules mastered at its start, midnight of its first day by the time zone of
// the request: by the model, or by their tasks all done by the attempts closed
// before it. A profile with no such module gets none.
//
// The checks take the right by the action — the learner's can_learn, an
// adult's can_view —; the learner's action is refused for the consent and the
// age, as a learning request is, and an adult's views the profile whatever its
// consent, as the skill map does. The time zone is checked first in the
// handler, and goes nowhere but to the count of the window.
//
// It writes nothing: it reads in one read-only snapshot, the model by
// Model.Look, and the state at the start of the window by replaying the
// profile's log up to it, with no cache, through the modules' current versions
// and with the learner's grade now; the look and the log are then of one
// reading of the journal, Model.LookAndLog.
func (p *ProgressService) GetCognitiveMap(ctx context.Context, req *v1.GetCognitiveMapRequest) (*v1.GetCognitiveMapResponse, error) {
	s, err := p.s.load(ctx)
	if err != nil {
		return nil, err
	}
	zone, err := timeZone(req.GetTimeZone())
	if err != nil {
		return nil, err
	}
	profileID := req.GetProfileId()
	category, err := s.viewer(ctx, req.GetAction(), profileID)
	if err != nil {
		return nil, err
	}
	answer := &v1.GetCognitiveMapResponse{}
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
		win := windowOf(now, zone, created)
		older := win.older
		if older {
			answer.WindowStart = &v1.WindowStart{}
		}
		if len(pkgs) == 0 {
			return nil
		}
		var looked model.Settled
		var log model.Log
		if older {
			looked, log, err = s.model.LookAndLog(ctx, tx, profileID)
		} else {
			looked, err = s.model.Look(ctx, tx, profileID)
		}
		if err != nil {
			return err
		}
		closed, err := s.model.ClosedAttempts(ctx, tx, profileID, "")
		if err != nil {
			return err
		}
		closed, graphs := looked.Closed(closed), s.model.Graphs(ids)
		pass := s.tasksPassed(pkgs, category, firstTriesOf(closed, graphs))
		read, err := s.readModel(looked, now, ids, pass)
		if err != nil {
			return err
		}
		answer.Modules = moduleSkills(pkgs, read, pass)
		if !older {
			return nil
		}
		then, err := s.readModelBefore(log, win.start, ids, s.passedBefore(pkgs, category, closed, graphs, win.start))
		if err != nil {
			return err
		}
		answer.WindowStart.MasteredSkills = mastered(pkgs, then)
		return nil
	})
	if err != nil {
		return nil, refused(ctx, err)
	}
	return answer, nil
}

// mapModules is the modules of the cognitive map of the connected modules, for
// the learner of category: those of the engine — connected, with a current
// version for the learner that the deployment's list names, and not solved on
// the sheet —, by their IDs, with the IDs.
func (s *Service) mapModules(connected []store.ConnectedModule, category formatv0.AgeCategory) ([]*modulepackage.Package, []string) {
	pkgs := s.engineOf(connected, category)
	slices.SortFunc(pkgs, func(a, b *modulepackage.Package) int {
		return strings.Compare(string(a.View.Manifest.ID), string(b.View.Manifest.ID))
	})
	ids := make([]string, len(pkgs))
	for i, pkg := range pkgs {
		ids[i] = string(pkg.View.Manifest.ID)
	}
	return pkgs, ids
}

// moduleSkills is each module of pkgs, in their order, with the digest of its
// current version and the state of its skills as read and pass give it.
func moduleSkills(pkgs []*modulepackage.Package, read learnermodel.Readout, pass passing) []*v1.ModuleSkills {
	out := make([]*v1.ModuleSkills, 0, len(pkgs))
	for _, pkg := range pkgs {
		out = append(out, &v1.ModuleSkills{ModuleId: string(pkg.View.Manifest.ID), PackageDigest: string(pkg.Digest),
			Skills: skillStates(pkg.View, read, pass)})
	}
	return out
}

// viewer is the age category of the profile, for a request by the action, as
// the skill map reads it: a learning action is refused for the consent and the
// age, as a learning request is; an adult's views the profile whatever its
// consent. The right goes before it.
func (s *Service) viewer(ctx context.Context, action v1.Action, profileID string) (formatv0.AgeCategory, error) {
	if action == v1.Action_ACTION_LEARNING {
		return s.learner(ctx, profileID)
	}
	caller, _ := rpc.CallerFrom(ctx)
	l, err := store.LearnerOf(ctx, s.db, caller.AccountID, profileID)
	if err != nil {
		return "", refused(ctx, err)
	}
	return formatv0.AgeCategory(l.AgeCategory), nil
}

// mastered is the full IDs of the skills of the graphs of pkgs whose
// assessability is a verdict that read gives mastered, in the order of their
// bytes: of IDs of lowercase ASCII, that of their UTF-16 code units.
func mastered(pkgs []*modulepackage.Package, read learnermodel.Readout) []string {
	var out []string
	for _, sk := range mapSkills(pkgs, read) {
		if sk.Mastered {
			out = append(out, sk.Skill)
		}
	}
	slices.Sort(out)
	return out
}
