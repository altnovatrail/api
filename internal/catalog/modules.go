package catalog

import (
	"context"
	"errors"
	"slices"
	"strings"

	"connectrpc.com/connect/v2"
	"github.com/altnovatrail/module-kit/modulepackage"
	"github.com/altnovatrail/module-kit/openview"
	v1 "github.com/altnovatrail/spec/contracts/novatrail/api/v1"
	"github.com/altnovatrail/spec/contracts/novatrail/api/v1/apiv1connect"
	"github.com/altnovatrail/spec/types/formatv0"
	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/altnovatrail/api/internal/packages"
	"github.com/altnovatrail/api/internal/rpc"
	"github.com/altnovatrail/api/internal/stops"
	"github.com/altnovatrail/api/internal/store"
)

// The services the catalog gives, as the contract names them.
var (
	_ apiv1connect.PackageServiceHandler = (*PackageService)(nil)
	_ apiv1connect.ModuleServiceHandler  = (*ModuleService)(nil)
)

// DB is what ModuleService reads and writes the modules of a profile in: the
// pool of the database api.
type DB interface {
	rpc.DB
	store.Lister
}

// ModuleService gives the modules of a learner: each method is a learning
// request, with the right can_learn, which the checks hold before it, and a
// profile whose consent is not confirmed is refused. A module suits a learner
// by the audience of its current version alone: the explanation language
// chooses nothing.
type ModuleService struct {
	c  *Catalog
	db DB
}

// Modules is the ModuleService of the catalog, on db.
func (c *Catalog) Modules(db DB) *ModuleService { return &ModuleService{c: c, db: db} }

// ListCatalog gives the modules of the pinned index whose current version suits
// the profile and which the deployment's list names, when it has one,
// connected ones too, by their IDs. An ID is lowercase ASCII by the format's
// schema, so the order of its bytes is that of its UTF-16 code units, as the
// contract asks.
func (s *ModuleService) ListCatalog(ctx context.Context, req *v1.ListCatalogRequest) (*v1.ListCatalogResponse, error) {
	category, err := s.learner(ctx, req.GetProfileId())
	if err != nil {
		return nil, err
	}
	var modules []*v1.CatalogModule
	for _, id := range s.c.set.Modules() {
		if pkg, ok := s.c.set.OfferedFor(id, category); ok {
			modules = append(modules, &v1.CatalogModule{ModuleId: string(id), PackageDigest: string(pkg.Digest)})
		}
	}
	return &v1.ListCatalogResponse{Modules: modules}, nil
}

// ListCourses gives the courses of the pinned index by their current versions,
// each with those of its grades whose module ListCatalog gives the profile, from
// the lowest, as the course orders them; a course left with no grade is not
// given. A course's ID is lowercase ASCII, as a module's is, so the order of
// its bytes is that of its UTF-16 code units. Its title and description are in
// the text language that the request's screen finds among its languages.
func (s *ModuleService) ListCourses(ctx context.Context, req *v1.ListCoursesRequest) (*v1.ListCoursesResponse, error) {
	category, err := s.learner(ctx, req.GetProfileId())
	if err != nil {
		return nil, err
	}
	if !screenTaken(req.GetScreenLanguage()) {
		return nil, rpc.Malformed("screen_language")
	}
	var courses []*v1.Course
	for _, c := range s.c.set.Courses() {
		var grades []*v1.CourseGrade
		for _, g := range c.Grades {
			if _, ok := s.c.set.OfferedFor(g.Module, category); ok {
				grades = append(grades, &v1.CourseGrade{Grade: int32(g.Grade), ModuleId: string(g.Module)})
			}
		}
		if len(grades) == 0 {
			continue
		}
		languages := packages.CourseLanguages(c)
		text := openview.TextLanguage(languages, req.GetScreenLanguage())
		title, description := c.Title, c.Description
		if t, ok := c.Translations[text]; ok {
			title, description = t.Title, t.Description
		}
		var translations []string
		for _, l := range languages.Translations {
			translations = append(translations, string(l))
		}
		courses = append(courses, &v1.Course{CourseId: string(c.ID), Version: string(c.Version), Title: string(title),
			Description: string(description), Subject: string(c.Subject), Language: string(c.Languages.Explanation),
			Evolving: c.Evolving != nil && *c.Evolving, Grades: grades, Icon: iconOf(c.Icon),
			Translations: translations, TextLanguage: string(text)})
	}
	return &v1.ListCoursesResponse{Courses: courses}, nil
}

// iconOf is a course's icon as the contract gives it, nil for a course with none.
func iconOf(icon *formatv0.Icon) *v1.Icon {
	if icon == nil {
		return nil
	}
	return &v1.Icon{Glyph: string(icon.Glyph), Colour: string(icon.Colour)}
}

// ConnectModule connects a module that the index names and whose current version
// suits the profile. A module connected already stays as it is, and its repeat
// gets the same answer, the modules connected, even when the module has lost
// its current version meanwhile: the request repeats by the profile's state.
func (s *ModuleService) ConnectModule(ctx context.Context, req *v1.ConnectModuleRequest) (*v1.ConnectModuleResponse, error) {
	category, err := s.learner(ctx, req.GetProfileId())
	if err != nil {
		return nil, err
	}
	id := formatv0.ModuleID(req.GetModuleId())
	if code, cause, refused := s.c.unconnectable(id, category); refused {
		now, err := s.c.connectionsOf(ctx, s.db, req.GetProfileId())
		if err != nil {
			return nil, rpc.Failed(ctx, err)
		}
		if !slices.ContainsFunc(now.rows, func(m store.ConnectedModule) bool { return m.ModuleID == string(id) }) {
			return nil, rpc.Refuse(ctx, code, cause)
		}
		return &v1.ConnectModuleResponse{Modules: s.c.connected(now, category)}, nil
	}
	now, err := s.change(ctx, req.GetProfileId(), func(tx pgx.Tx) error {
		return store.ConnectModule(ctx, tx, req.GetProfileId(), string(id))
	})
	if err != nil {
		return nil, err
	}
	return &v1.ConnectModuleResponse{Modules: s.c.connected(now, category)}, nil
}

// unconnectable says why the module id cannot be connected to a learner of
// category, by the code and cause of its refusal: the index does not name it,
// or it has no current version for the learner — none, too, when the
// deployment's list leaves it out.
func (c *Catalog) unconnectable(id formatv0.ModuleID, category formatv0.AgeCategory) (connect.Code, v1.Cause, bool) {
	if !c.set.Names(id) {
		return connect.CodeNotFound, v1.Cause_CAUSE_NOT_FOUND, true
	}
	if _, ok := c.set.OfferedFor(id, category); !ok {
		return connect.CodeFailedPrecondition, v1.Cause_CAUSE_NO_CURRENT_VERSION, true
	}
	return 0, v1.Cause_CAUSE_UNSPECIFIED, false
}

// DisconnectModule disconnects a module; one not connected changes nothing. The
// evidence of the module stays in the profile's journal. The answer is the
// modules connected.
func (s *ModuleService) DisconnectModule(ctx context.Context, req *v1.DisconnectModuleRequest) (*v1.DisconnectModuleResponse, error) {
	category, err := s.learner(ctx, req.GetProfileId())
	if err != nil {
		return nil, err
	}
	now, err := s.change(ctx, req.GetProfileId(), func(tx pgx.Tx) error {
		return store.DisconnectModule(ctx, tx, req.GetProfileId(), req.GetModuleId())
	})
	if err != nil {
		return nil, err
	}
	return &v1.DisconnectModuleResponse{Modules: s.c.connected(now, category)}, nil
}

// ListConnectedModules gives the modules connected to the profile, in the order
// they were connected, each with the digest of its current version, or with
// none when it has none for the learner.
func (s *ModuleService) ListConnectedModules(ctx context.Context, req *v1.ListConnectedModulesRequest) (*v1.ListConnectedModulesResponse, error) {
	category, err := s.learner(ctx, req.GetProfileId())
	if err != nil {
		return nil, err
	}
	now, err := s.c.connectionsOf(ctx, s.db, req.GetProfileId())
	if err != nil {
		return nil, rpc.Failed(ctx, err)
	}
	return &v1.ListConnectedModulesResponse{Modules: s.c.connected(now, category)}, nil
}

// SetTaskSkill sets the task skill of a connected module, a skill of the graph
// of its current version for the learner, or gives the choice back to the
// tutor with none. A module not connected, or a skill its graph does not have,
// is "not found"; a module with no current version is refused so; a module
// solved on the sheet, whose tasks the engine chooses none of, is malformed. A
// repeat sets the same skill: the request repeats by the profile's state.
func (s *ModuleService) SetTaskSkill(ctx context.Context, req *v1.SetTaskSkillRequest) (*v1.SetTaskSkillResponse, error) {
	category, err := s.learner(ctx, req.GetProfileId())
	if err != nil {
		return nil, err
	}
	id := formatv0.ModuleID(req.GetModuleId())
	if s.c.set.OnSheet(id) {
		return nil, rpc.Malformed("module_id")
	}
	if pkg, ok := s.c.set.OfferedFor(id, category); !ok {
		rows, err := store.ConnectedModules(ctx, s.db, req.GetProfileId())
		if err != nil {
			return nil, rpc.Failed(ctx, err)
		}
		if !slices.ContainsFunc(rows, func(m store.ConnectedModule) bool { return m.ModuleID == string(id) }) {
			return nil, rpc.Refuse(ctx, connect.CodeNotFound, v1.Cause_CAUSE_NOT_FOUND)
		}
		return nil, rpc.Refuse(ctx, connect.CodeFailedPrecondition, v1.Cause_CAUSE_NO_CURRENT_VERSION)
	} else if skill := req.GetSkill(); skill != "" && !hasSkill(pkg.View.SkillGraph, id, skill) {
		return nil, rpc.Refuse(ctx, connect.CodeNotFound, v1.Cause_CAUSE_NOT_FOUND)
	}
	now, err := s.change(ctx, req.GetProfileId(), func(tx pgx.Tx) error {
		return store.SetTaskSkill(ctx, tx, req.GetProfileId(), string(id), req.GetSkill())
	})
	if err != nil {
		return nil, err
	}
	return &v1.SetTaskSkillResponse{Modules: s.c.connected(now, category)}, nil
}

// hasSkill says whether the graph of the module has the skill, by its full ID.
func hasSkill(graph *formatv0.SkillGraph, module formatv0.ModuleID, skill string) bool {
	local, ok := strings.CutPrefix(skill, string(module)+"/skill/")
	if !ok || graph == nil {
		return false
	}
	_, ok = graph.Skills[formatv0.SkillID(local)]
	return ok
}

// learner is the age category of the profile, whose consent is confirmed
// (rpc.Learner).
func (s *ModuleService) learner(ctx context.Context, profileID string) (formatv0.AgeCategory, error) {
	category, err := rpc.Learner(ctx, s.db, profileID)
	return formatv0.AgeCategory(category), err
}

// connections is the modules connected to a profile, as an answer gives them:
// their rows, and the tasks stopped, which no page of a module holds.
type connections struct {
	rows    []store.ConnectedModule
	stopped stops.Set
}

// connectionsOf reads the connections of the profile in db.
func (c *Catalog) connectionsOf(ctx context.Context, db interface {
	store.Querier
	store.Lister
}, profileID string) (connections, error) {
	rows, err := store.ConnectedModules(ctx, db, profileID)
	if err != nil {
		return connections{}, err
	}
	set, err := c.set.Withdrawn.Load(ctx, db)
	return connections{rows: rows, stopped: set}, err
}

// change runs fn under the caller's account, which a deletion marks, and
// reads the modules connected in the same transaction, so that the answer is
// what the change left.
func (s *ModuleService) change(ctx context.Context, profileID string, fn func(pgx.Tx) error) (connections, error) {
	caller, _ := rpc.CallerFrom(ctx)
	var now connections
	err := store.WriteUnderAccount(ctx, s.db, caller.AccountID, func(tx pgx.Tx) error {
		if err := fn(tx); err != nil {
			return err
		}
		var err error
		now, err = s.c.connectionsOf(ctx, tx, profileID)
		return err
	})
	if err != nil {
		return connections{}, refused(ctx, err)
	}
	return now, nil
}

// connected is the modules connected in the contract's words, each with the
// digest of its current version for a learner of category: none for a module
// the deployment's list leaves out, which stays connected; and whether it is
// solved on the sheet of a task from paper, and its task skill while the graph
// of that version has it.
func (c *Catalog) connected(now connections, category formatv0.AgeCategory) []*v1.ConnectedModule {
	modules := make([]*v1.ConnectedModule, 0, len(now.rows))
	for _, row := range now.rows {
		m := &v1.ConnectedModule{ModuleId: row.ModuleID, ConnectedAt: timestamppb.New(row.ConnectedAt), OnSheet: c.set.OnSheet(formatv0.ModuleID(row.ModuleID))}
		if pkg, ok := c.set.OfferedFor(formatv0.ModuleID(row.ModuleID), category); ok {
			m.PackageDigest = string(pkg.Digest)
			if hasSkill(pkg.View.SkillGraph, formatv0.ModuleID(row.ModuleID), row.TaskSkill) {
				m.TaskSkill = row.TaskSkill
			}
			if m.OnSheet {
				m.SheetSolved = sheetSolved(pkg, category, row.SheetSolved, now.stopped)
			}
		}
		modules = append(modules, m)
	}
	return modules
}

// sheetSolved is, for each task the page of pkg, a module on the sheet, holds
// for a learner of category, in its order, those stopped left out, whether it is
// among solved, the local IDs of the tasks the learner has solved.
func sheetSolved(pkg *modulepackage.Package, category formatv0.AgeCategory, solved []string, stopped stops.Set) []bool {
	tasks := packages.SheetTasks(pkg, category, stopped)
	out := make([]bool, len(tasks))
	for i, id := range tasks {
		out[i] = slices.Contains(solved, string(id))
	}
	return out
}

// refused answers what a request on a profile met after the checks: the profile
// or the account gone meanwhile, or a failure.
func refused(ctx context.Context, err error) error {
	switch {
	case errors.Is(err, store.ErrNotFound):
		return rpc.Refuse(ctx, connect.CodeNotFound, v1.Cause_CAUSE_NOT_FOUND)
	case errors.Is(err, store.ErrNoProfile):
		return rpc.Refuse(ctx, connect.CodeNotFound, v1.Cause_CAUSE_NO_PROFILE)
	case errors.Is(err, store.ErrAccountDeleting), errors.Is(err, store.ErrNoAccount):
		return rpc.AccountGone(ctx)
	}
	return rpc.Failed(ctx, err)
}
