package catalog

import (
	"context"

	"connectrpc.com/connect/v2"
	"github.com/altnovatrail/module-kit/openview"
	v1 "github.com/altnovatrail/spec/contracts/novatrail/api/v1"
	"github.com/altnovatrail/spec/contracts/novatrail/api/v1/apiv1connect"
	"github.com/altnovatrail/spec/types/formatv0"

	"github.com/altnovatrail/api/internal/langtag"
	"github.com/altnovatrail/api/internal/packages"
	"github.com/altnovatrail/api/internal/rpc"
)

// PackageService gives what a package gives by its digest: the open views of its
// manifest, skill graph, technique catalog, class catalog, memo, example tasks
// and examples of each skill, which go without a token by Connect GET and are
// cached for a day, and which digests the image still gives. GetSolvingSteps, which
// the contract keeps as no longer used, answers unimplemented: the checks before
// the handler know it not.
type PackageService struct {
	apiv1connect.UnimplementedPackageServiceHandler
	c *Catalog
}

// Packages is the PackageService of the catalog.
func (c *Catalog) Packages() *PackageService { return &PackageService{c: c} }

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
// order: none when it names none. An example is no attempt, so the request
// writes nothing and names no profile.
func (s *PackageService) GetExamples(ctx context.Context, req *v1.GetExamplesRequest) (*v1.GetExamplesResponse, error) {
	v, err := s.c.given(ctx, req.GetPackageDigest(), req.GetScreenLanguage())
	if err != nil {
		return nil, err
	}
	return &v1.GetExamplesResponse{Examples: v.examples}, nil
}

// GetSkillExamples gives the examples of each skill of the package, by the
// local ID of the skill: none when no task can be one. They are no attempt
// either, so the request writes nothing and names no profile.
func (s *PackageService) GetSkillExamples(ctx context.Context, req *v1.GetSkillExamplesRequest) (*v1.GetSkillExamplesResponse, error) {
	v, err := s.c.given(ctx, req.GetPackageDigest(), req.GetScreenLanguage())
	if err != nil {
		return nil, err
	}
	return &v1.GetSkillExamplesResponse{Skills: v.skillExamples}, nil
}

// CheckPackages gives each digest of the request, in its order, with whether the
// image gives it. api keeps none of them, as the contract asks.
func (s *PackageService) CheckPackages(_ context.Context, req *v1.CheckPackagesRequest) (*v1.CheckPackagesResponse, error) {
	checks := make([]*v1.PackageCheck, 0, len(req.GetPackageDigests()))
	for _, digest := range req.GetPackageDigests() {
		if !packages.IsDigest(digest) {
			return nil, notADigest()
		}
		checks = append(checks, &v1.PackageCheck{PackageDigest: digest, Status: statusOf(s.c.set.Status(formatv0.Digest(digest)))})
	}
	return &v1.CheckPackagesResponse{Packages: checks}, nil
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
