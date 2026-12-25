package catalog

import (
	"context"
	"slices"

	"connectrpc.com/connect/v2"
	"github.com/altnovatrail/module-kit/modulepackage"
	"github.com/altnovatrail/module-kit/openview"
	v1 "github.com/altnovatrail/spec/contracts/novatrail/api/v1"
	"github.com/altnovatrail/spec/contracts/novatrail/api/v1/apiv1connect"
	"github.com/altnovatrail/spec/types/formatv0"

	"github.com/altnovatrail/api/internal/langtag"
	"github.com/altnovatrail/api/internal/packages"
	"github.com/altnovatrail/api/internal/rpc"
	"github.com/altnovatrail/api/internal/stops"
	"github.com/altnovatrail/api/internal/store"
)

// PackageService gives what a package gives by its digest: the open views of its
// manifest, skill graph, technique catalog, class catalog, memo, example tasks
// and examples of each skill, which go without a token by Connect GET and are
// cached for a day, the examples for five minutes, and which digests the image
// still gives. The examples and the check read the tasks stopped, at each
// request: no more of the service reads the database. GetSolvingSteps, which
// the contract keeps as no longer used, answers unimplemented: the checks before
// the handler know it not.
type PackageService struct {
	apiv1connect.UnimplementedPackageServiceHandler
	c  *Catalog
	db store.Querier
}

// Packages is the PackageService of the catalog, on db.
func (c *Catalog) Packages(db store.Querier) *PackageService { return &PackageService{c: c, db: db} }

// GetManifest gives the open view of the package's manifest, with how many
// tasks the package holds, in all and by skill, and how many lessons.
func (s *PackageService) GetManifest(ctx context.Context, req *v1.GetManifestRequest) (*v1.GetManifestResponse, error) {
	v, err := s.c.given(ctx, req.GetPackageDigest(), req.GetScreenLanguage())
	if err != nil {
		return nil, err
	}
	return &v1.GetManifestResponse{Manifest: v.manifest, TaskCount: v.taskCount, SkillTaskCounts: v.skillTaskCounts, LessonCount: v.lessonCount}, nil
}

// GetSkillGraph gives the open view of the package's skill graph, with the tier
// and the area of each skill — its own area, or else the fallback area of the
// module's subject, as the canonical view fills it in and the open view of the
// graph does not: an answer without a view when the module has no graph.
func (s *PackageService) GetSkillGraph(ctx context.Context, req *v1.GetSkillGraphRequest) (*v1.GetSkillGraphResponse, error) {
	v, err := s.c.given(ctx, req.GetPackageDigest(), req.GetScreenLanguage())
	if err != nil {
		return nil, err
	}
	return &v1.GetSkillGraphResponse{SkillGraph: v.skillGraph, SkillTiers: v.tiers, SkillAreas: v.areas}, nil
}

// GetTechniques gives the open view of the package's technique catalog.
func (s *PackageService) GetTechniques(ctx context.Context, req *v1.GetTechniquesRequest) (*v1.GetTechniquesResponse, error) {
	v, err := s.c.given(ctx, req.GetPackageDigest(), req.GetScreenLanguage())
	if err != nil {
		return nil, err
	}
	return &v1.GetTechniquesResponse{Techniques: v.techniques}, nil
}

// GetClasses gives the open view of the package's class catalog: the title,
// description and signals of each class, without the techniques and traps that
// would tell what solves its tasks.
func (s *PackageService) GetClasses(ctx context.Context, req *v1.GetClassesRequest) (*v1.GetClassesResponse, error) {
	v, err := s.c.given(ctx, req.GetPackageDigest(), req.GetScreenLanguage())
	if err != nil {
		return nil, err
	}
	return &v1.GetClassesResponse{Classes: v.classes}, nil
}

// GetMemo gives the open view of the package's memo, which is the memo whole.
func (s *PackageService) GetMemo(ctx context.Context, req *v1.GetMemoRequest) (*v1.GetMemoResponse, error) {
	v, err := s.c.given(ctx, req.GetPackageDigest(), req.GetScreenLanguage())
	if err != nil {
		return nil, err
	}
	return &v1.GetMemoResponse{Memo: v.memo}, nil
}

// GetExamples gives the example tasks the package's manifest names, in its
// order, but those stopped: none when it names none. An example is no attempt,
// so the request writes nothing and names no profile.
func (s *PackageService) GetExamples(ctx context.Context, req *v1.GetExamplesRequest) (*v1.GetExamplesResponse, error) {
	v, stopped, err := s.examples(ctx, req.GetPackageDigest(), req.GetScreenLanguage())
	if err != nil {
		return nil, err
	}
	out := &v1.GetExamplesResponse{}
	for _, e := range v.examples {
		if !stopped(e.id) {
			out.Examples = append(out.Examples, e.open)
		}
	}
	return out, nil
}

// GetSkillExamples gives the examples of each skill of the package, by the
// local ID of the skill, but those stopped, in whose place no other comes: none
// when no task can be one. They are no attempt either, so the request writes
// nothing and names no profile.
func (s *PackageService) GetSkillExamples(ctx context.Context, req *v1.GetSkillExamplesRequest) (*v1.GetSkillExamplesResponse, error) {
	v, stopped, err := s.examples(ctx, req.GetPackageDigest(), req.GetScreenLanguage())
	if err != nil {
		return nil, err
	}
	out := &v1.GetSkillExamplesResponse{Skills: map[string]*v1.SkillExamples{}}
	for skill, examples := range v.skillExamples {
		var tasks []*v1.OpenView
		for _, e := range examples {
			if !stopped(e.id) {
				tasks = append(tasks, e.open)
			}
		}
		if len(tasks) > 0 {
			out.Skills[skill] = &v1.SkillExamples{Tasks: tasks}
		}
	}
	return out, nil
}

// examples is the open views of the package of digest as given gives them, for
// an answer of its examples, kept for five minutes, and whether a task of it is
// stopped now.
func (s *PackageService) examples(ctx context.Context, digest, screen string) (views, func(formatv0.TaskID) bool, error) {
	v, err := s.c.given(ctx, digest, screen)
	if err != nil {
		return views{}, nil, err
	}
	set, err := s.c.set.Withdrawn.Load(ctx, s.db)
	if err != nil {
		cache(ctx, noStore)
		return views{}, nil, rpc.Failed(ctx, err)
	}
	cache(ctx, cacheExamplesFor)
	pkg := s.c.set.Packages[formatv0.Digest(digest)]
	return v, func(id formatv0.TaskID) bool { return set.Has(string(pkg.View.Manifest.ID), string(id)) }, nil
}

// CheckPackages gives each digest of the request, in its order, with whether the
// image gives it, and the tasks stopped of one it gives. api keeps none of the
// digests, as the contract asks.
func (s *PackageService) CheckPackages(ctx context.Context, req *v1.CheckPackagesRequest) (*v1.CheckPackagesResponse, error) {
	if slices.ContainsFunc(req.GetPackageDigests(), func(digest string) bool { return !packages.IsDigest(digest) }) {
		return nil, notADigest()
	}
	set, err := s.c.set.Withdrawn.Load(ctx, s.db)
	if err != nil {
		return nil, rpc.Failed(ctx, err)
	}
	checks := make([]*v1.PackageCheck, 0, len(req.GetPackageDigests()))
	for _, digest := range req.GetPackageDigests() {
		status := s.c.set.Status(formatv0.Digest(digest))
		check := &v1.PackageCheck{PackageDigest: digest, Status: statusOf(status)}
		if pkg, ok := s.c.set.Packages[formatv0.Digest(digest)]; ok && status == packages.Given {
			check.StoppedTaskIds = stoppedOf(pkg, set)
		}
		checks = append(checks, check)
	}
	return &v1.CheckPackagesResponse{Packages: checks}, nil
}

// stoppedOf is the local IDs of the tasks of pkg that set stops. An ID is
// lowercase ASCII by the format's schema, so the order of its bytes is that of
// its UTF-16 code units, as the contract asks.
func stoppedOf(pkg *modulepackage.Package, set stops.Set) []string {
	var out []string
	for id := range pkg.View.Tasks {
		if set.Has(string(pkg.View.Manifest.ID), string(id)) {
			out = append(out, string(id))
		}
	}
	slices.Sort(out)
	return out
}

// given is the open views of the package of digest in the text language that
// screen finds among its languages, when the image gives it, and the answer is
// then kept for a day; otherwise the refusal, kept by nobody.
func (c *Catalog) given(ctx context.Context, digest, screen string) (views, error) {
	cache(ctx, noStore)
	if !packages.IsDigest(digest) {
		return views{}, notADigest()
	}
	if !screenTaken(screen) {
		return views{}, rpc.Malformed("screen_language")
	}
	switch c.set.Status(formatv0.Digest(digest)) {
	case packages.Unknown:
		return views{}, rpc.Refuse(ctx, connect.CodeUnavailable, v1.Cause_CAUSE_PACKAGE_UNKNOWN)
	case packages.NotGiven:
		return views{}, rpc.Refuse(ctx, connect.CodeFailedPrecondition, v1.Cause_CAUSE_VERSION_NOT_GIVEN)
	}
	cache(ctx, cacheFor)
	pkg, ok := c.set.Packages[formatv0.Digest(digest)]
	if !ok {
		return views{}, nil
	}
	return c.views[pkg.Digest][openview.TextLanguage(pkg.View.Manifest.Languages, screen)], nil
}

// screenTaken says whether screen is a language of a screen the contract takes:
// a well-formed tag of BCP 47, or none, which is the explanation language.
func screenTaken(screen string) bool { return screen == "" || langtag.WellFormed(screen) }

// cache sets how long the answer of the request is kept.
func cache(ctx context.Context, control string) {
	if info, ok := connect.CallInfoForServerContext(ctx); ok {
		info.ResponseHeader().Set("Cache-Control", control)
	}
}

// notADigest is a digest that is not one: a form the contract refuses, with no
// Refusal.
func notADigest() error {
	return connect.NewError(connect.CodeInvalidArgument, "the package digest is not sha256: and 64 lowercase hexadecimal digits")
}

// statusOf is the status in the contract's words.
func statusOf(status packages.Status) v1.PackageStatus {
	switch status {
	case packages.Given:
		return v1.PackageStatus_PACKAGE_STATUS_GIVEN
	case packages.NotGiven:
		return v1.PackageStatus_PACKAGE_STATUS_NOT_GIVEN
	}
	return v1.PackageStatus_PACKAGE_STATUS_UNKNOWN
}
