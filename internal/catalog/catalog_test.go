package catalog_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	"connectrpc.com/connect/v2/connectproto"
	"github.com/altnovatrail/module-kit/modulepackage"
	v1 "github.com/altnovatrail/spec/contracts/novatrail/api/v1"
	"github.com/altnovatrail/spec/contracts/novatrail/api/v1/apiv1connect"
	"github.com/altnovatrail/spec/types/formatv0"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/altnovatrail/api/internal/account"
	"github.com/altnovatrail/api/internal/authn"
	"github.com/altnovatrail/api/internal/authn/authntest"
	"github.com/altnovatrail/api/internal/authz"
	"github.com/altnovatrail/api/internal/catalog"
	"github.com/altnovatrail/api/internal/invite"
	"github.com/altnovatrail/api/internal/legal"
	"github.com/altnovatrail/api/internal/logging"
	"github.com/altnovatrail/api/internal/packages"
	"github.com/altnovatrail/api/internal/packages/packagestest"
	"github.com/altnovatrail/api/internal/quota"
	"github.com/altnovatrail/api/internal/rpc"
	"github.com/altnovatrail/api/internal/server"
	"github.com/altnovatrail/api/internal/store"
	"github.com/altnovatrail/api/internal/store/storetest"
)

func TestMain(m *testing.M) { os.Exit(storetest.Main(m)) }

// appOrigin is the origin of app the test's server answers CORS to.
const appOrigin = "https://app.example"

// outOfWindow is the digest of a version of a format api does not read.
const outOfWindow = "sha256:0000000000000000000000000000000000000000000000000000000000000003"

// unknown is a digest the index does not know.
const unknown = "sha256:00000000000000000000000000000000000000000000000000000000000000ff"

// world is the server of the contract with the catalog of a set of packages:
//   - example/smallest, for adults: 0.1.0, current, and 0.2.0, withdrawn;
//   - example/with-media-and-notice, for children under 13 and adults;
//   - example/with-solver, for children under 13, with a skill graph;
//   - example/older, of a format api does not read;
//
// and the courses of courses.
type world struct {
	pool                        *pgxpool.Pool
	rights                      *authz.Rights
	signin                      *authntest.Fake
	log                         *syncBuffer
	url                         string
	http                        *http.Client
	accounts                    apiv1connect.AccountServiceClient
	modules                     apiv1connect.ModuleServiceClient
	packages                    apiv1connect.PackageServiceClient
	older, newer, media, solver *modulepackage.Package
	dir                         string
	set                         *packages.Set
}

// syncBuffer is the log, which the server writes from its goroutines.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// The packages are built once: a build checks the module, and the solver's runs.
var (
	builtOnce                   sync.Once
	older, newer, media, solver *modulepackage.Package
)

// courses is the courses of the world's index: one of each module's grade,
// one of a module that is not there and one of a module of a format api does
// not read, at two versions, the newer current; one of the adults' module
// alone; and one of a format api does not read.
var courses = func() []packagestest.Course {
	yes := true
	grades := []formatv0.CourseGrade{{Grade: 1, Module: "example/smallest"}, {Grade: 2, Module: "example/with-solver"},
		{Grade: 3, Module: "example/with-media-and-notice"}, {Grade: 4, Module: "example/older"}, {Grade: 5, Module: "example/none"}}
	return []packagestest.Course{
		{ID: "example/course", Version: "1.0.0", Release: "v0.1.0", Title: "Old", Grades: grades[:1]},
		{ID: "example/course", Version: "1.1.0", Release: "v0.2.0", Title: "Course", Evolving: &yes, Grades: grades,
			Icon:         &formatv0.Icon{Glyph: formatv0.GlyphStar, Colour: formatv0.ColourBlue},
			Translations: map[formatv0.LanguageTag]formatv0.CourseTranslation{"ru": {Title: "Курс", Description: "Курс для курса."}}},
		{ID: "example/adults", Version: "0.1.0", Release: "v0.1.0", Title: "Adults", Grades: grades[:1]},
		{ID: "example/later", Version: "1.0.0", Format: "0.4", Release: "v0.1.0", Title: "Later", Grades: grades},
	}
}()

// newWorld is the world; wrap, when given, is what ModuleService sees of its
// database, which the checks see as it is.
func newWorld(t *testing.T, wrap ...func(*pgxpool.Pool) catalog.DB) *world {
	t.Helper()
	return newWorldWith(t, nil, wrap...)
}

// newWorldWith is the world whose index holds the entries extra too.
func newWorldWith(t *testing.T, extra []packagestest.Entry, wrap ...func(*pgxpool.Pool) catalog.DB) *world {
	t.Helper()

	builtOnce.Do(func() {
		older, newer = packagestest.Built(t, "smallest"), packagestest.Built(t, "smallest", "0.2.0")
		media, solver = packagestest.Built(t, "with-media-and-notice"), packagestest.Built(t, "with-solver")
	})
	set := packagestest.SetWith(t, courses, append([]packagestest.Entry{
		{Pkg: older, Release: "v0.1.0"},
		{Pkg: newer, Release: "v0.2.0", Withdrawn: "unsuitable_content"},
		{Pkg: media, Release: "v0.2.0"},
		{Pkg: solver, Release: "v0.2.0"},
		{ID: "example/older", Version: "0.1.0", Format: "0.3", Digest: outOfWindow, Release: "v0.1.0"},
	}, extra...)...)
	cat, err := catalog.New(set)
	if err != nil {
		t.Fatal(err)
	}
	rights, err := authz.Open(t.Context(), storetest.OpenFGAURL(t, true))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(rights.Close)
	w := &world{pool: storetest.DB(t), rights: rights, signin: &authntest.Fake{}, log: &syncBuffer{},
		older: older, newer: newer, media: media, solver: solver, dir: set.Dir, set: set}
	var db catalog.DB = w.pool
	if len(wrap) > 0 {
		db = wrap[0](w.pool)
	}
	log := logging.New(w.log, slog.LevelInfo)
	srv := rpc.NewServer(rpc.Deps{Signin: w.signin, DB: w.pool, Rights: rights, Log: log, RequestTimeout: 10 * time.Second},
		rpc.Handlers{Account: account.New(w.pool, rights, w.signin), Module: cat.Modules(db), Package: cat.Packages(db)})
	httpServer := httptest.NewServer(server.Routes(log, []string{appOrigin}, func(mux *http.ServeMux) {
		rpc.Mount(mux, srv)
		mux.Handle(catalog.FilesPattern, cat.Files(log))
	}))
	t.Cleanup(httpServer.Close)
	w.url, w.http = httpServer.URL, httpServer.Client()
	transport := connect.NewClient(connecthttp.NewTransport(w.http, w.url, connecthttp.WithHTTPGet()))
	w.accounts = apiv1connect.NewAccountServiceClient(transport)
	w.modules = apiv1connect.NewModuleServiceClient(transport)
	w.packages = apiv1connect.NewPackageServiceClient(transport)
	return w
}

// as is a context of its own whose calls carry the user's token.
func as(t *testing.T, uid string) context.Context {
	ctx, info := connect.NewClientContext(t.Context())
	info.RequestHeader().Set("Authorization", "Bearer token-"+uid)
	return ctx
}

// learner is a signed-in owner with an account and the owner's profile, an
// adult's, and a child's profile under 13, both with their consents confirmed.
type learner struct {
	ctx                     context.Context
	accountID, adult, child string
}

func (w *world) learner(t *testing.T, uid string) learner {
	t.Helper()
	w.signin.Accept("token-"+uid, authn.Token{UID: uid, AuthTime: time.Now()})
	ctx := as(t, uid)
	code, hash := invite.New()
	if err := store.CreateInvite(t.Context(), w.pool, hash[:], quota.ClosedSlice); err != nil {
		t.Fatal(err)
	}
	created, err := w.accounts.CreateAccount(ctx, &v1.CreateAccountRequest{InviteCode: code, AdultStated: true,
		AcceptedTexts: legal.Spec().On(time.Now()).Refs(legal.PrivacyPolicy, legal.TermsOfUse)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.pool.Exec(t.Context(), `INSERT INTO accepted_countries (country) VALUES ('US') ON CONFLICT DO NOTHING`); err != nil {
		t.Fatal(err)
	}
	pseudonym := "Owl"
	owner, err := w.accounts.CreateOwnerProfile(ctx, &v1.CreateOwnerProfileRequest{
		Country: "US", Settings: &v1.ProfileSettings{Pseudonym: &pseudonym},
	})
	if err != nil {
		t.Fatal(err)
	}
	l := learner{ctx: ctx, accountID: created.GetAccount().GetAccountId(), adult: owner.GetProfile().GetProfileId()}
	// A child's consent is confirmed by a flow of its own: the test writes it.
	if err := w.pool.QueryRow(t.Context(), `INSERT INTO profiles
		(account_id, owner, pseudonym, age_category, country, voicing_enabled)
		VALUES ($1, false, 'Fox', 'under_13', 'US', true) RETURNING id`, l.accountID).Scan(&l.child); err != nil {
		t.Fatal(err)
	}
	if _, err := w.pool.Exec(t.Context(), `INSERT INTO consents
		(account_id, profile_id, subject, state, age_category, country, confirmed_at)
		VALUES ($1, $2, 'child', 'confirmed', 'under_13', 'US', now())`, l.accountID, l.child); err != nil {
		t.Fatal(err)
	}
	if err := w.rights.WriteOwner(t.Context(), l.accountID, l.child); err != nil {
		t.Fatal(err)
	}
	return l
}

// refusedAs fails the test unless err is code with cause, and returns its
// Refusal; CAUSE_UNSPECIFIED is an error with no Refusal.
func refusedAs(t *testing.T, err error, code connect.Code, cause v1.Cause) {
	t.Helper()

	var connectErr *connect.Error
	if !errors.As(err, &connectErr) {
		t.Fatalf("error = %v, want %v %v", err, code, cause)
	}
	var refusal *v1.Refusal
	for _, detail := range connectErr.Details() {
		if msg, err := connectproto.UnmarshalErrorDetail(detail); err == nil {
			if r, ok := msg.(*v1.Refusal); ok {
				refusal = r
			}
		}
	}
	if refusal != nil && cause == v1.Cause_CAUSE_UNSPECIFIED {
		t.Fatalf("refusal = %v %v, want %v with no Refusal", connectErr.Code(), refusal, code)
	}
	if got := refusal.GetCause(); connectErr.Code() != code || got != cause {
		t.Fatalf("refusal = %v %v, want %v %v", connectErr.Code(), got, code, cause)
	}
}

// get is an answer of the server to a GET with no header, as fetch sends one.
func (w *world) get(t *testing.T, path string, header ...string) (*http.Response, []byte) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, w.url+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Origin", appOrigin)
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	res, err := w.http.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	var body bytes.Buffer
	if _, err := body.ReadFrom(res.Body); err != nil {
		t.Fatal(err)
	}
	return res, body.Bytes()
}

// The open views of the manifest, the skill graph and the technique catalog go
// without a token, by the digest alone; a part the module does not have is an
// answer without its view. The examples are tested by a test of their own.
func TestTheOpenViewsComeByDigestWithoutAToken(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := t.Context()
	manifest, err := w.packages.GetManifest(ctx, &v1.GetManifestRequest{PackageDigest: string(w.older.Digest)})
	if err != nil {
		t.Fatal(err)
	}
	var open map[string]any
	if err := json.Unmarshal(manifest.GetManifest().GetJson(), &open); err != nil {
		t.Fatal(err)
	}
	if open["id"] != "example/smallest" || open["version"] != "0.1.0" || manifest.GetManifest().GetModuleFormatVersion() != string(w.older.View.Manifest.ModuleFormatVersion) {
		t.Errorf("the open view of the manifest = %s, %s", manifest.GetManifest().GetJson(), manifest.GetManifest().GetModuleFormatVersion())
	}

	graph, err := w.packages.GetSkillGraph(ctx, &v1.GetSkillGraphRequest{PackageDigest: string(w.solver.Digest)})
	if err != nil {
		t.Fatal(err)
	}
	if len(graph.GetSkillGraph().GetJson()) == 0 || len(graph.GetSkillTiers()) != len(w.solver.View.SkillTiers) || len(graph.GetSkillTiers()) == 0 {
		t.Errorf("GetSkillGraph = %v, want the graph and a tier of each of its %d skills", graph, len(w.solver.View.SkillTiers))
	}
	for skill, tier := range w.solver.View.SkillTiers {
		if graph.GetSkillTiers()[string(skill)] != int32(tier) {
			t.Errorf("the tier of %s = %d, want %d", skill, graph.GetSkillTiers()[string(skill)], tier)
		}
	}
	if len(graph.GetSkillAreas()) == 0 || len(graph.GetSkillAreas()) != len(w.solver.View.SkillAreas) {
		t.Errorf("GetSkillGraph's areas = %v, want an area of each of the %d skills", graph.GetSkillAreas(), len(w.solver.View.SkillAreas))
	}
	for skill, area := range w.solver.View.SkillAreas {
		if graph.GetSkillAreas()[string(skill)] != string(area) {
			t.Errorf("the area of %s = %q, want %q", skill, graph.GetSkillAreas()[string(skill)], area)
		}
	}
	for _, closed := range []string{"traps", "trap_values", "check"} {
		if strings.Contains(string(graph.GetSkillGraph().GetJson()), closed) {
			t.Errorf("the open view of the graph holds %q", closed)
		}
	}

	none, err := w.packages.GetSkillGraph(ctx, &v1.GetSkillGraphRequest{PackageDigest: string(w.older.Digest)})
	if err != nil || none.GetSkillGraph() != nil || len(none.GetSkillTiers()) != 0 || len(none.GetSkillAreas()) != 0 {
		t.Errorf("GetSkillGraph of a module with no graph = %v, %v", none, err)
	}
	techniques, err := w.packages.GetTechniques(ctx, &v1.GetTechniquesRequest{PackageDigest: string(w.older.Digest)})
	if err != nil || techniques.GetTechniques() != nil {
		t.Errorf("GetTechniques of a module with none = %v, %v", techniques, err)
	}
	// The contract keeps the solving steps as no longer used: their view answers
	// unimplemented.
	_, err = w.packages.GetSolvingSteps(ctx, &v1.GetSolvingStepsRequest{PackageDigest: string(w.newer.Digest)})
	if connect.CodeOf(err) != connect.CodeUnimplemented {
		t.Errorf("GetSolvingSteps = %v, want unimplemented", err)
	}
}

// The class catalog and the memo come by the digest as the technique catalog
// does: a class without the techniques and traps that would tell what solves
// its tasks, the memo whole, and an answer without a view for a module with
// neither.
func TestTheClassCatalogAndTheMemoComeByDigest(t *testing.T) {
	t.Parallel()

	taught := packagestest.Built(t, "with-classes-and-memo")
	w := newWorldWith(t, []packagestest.Entry{{Pkg: taught, Release: "v0.2.0"}})
	ctx := t.Context()
	classes, err := w.packages.GetClasses(ctx, &v1.GetClassesRequest{PackageDigest: string(taught.Digest)})
	if err != nil {
		t.Fatal(err)
	}
	var open struct {
		Classes map[string]map[string]any `json:"classes"`
	}
	if err := json.Unmarshal(classes.GetClasses().GetJson(), &open); err != nil {
		t.Fatal(err)
	}
	class := open.Classes["find-by-signs"]
	if class["title"] != "Find it by its signs" || len(class["signals"].([]any)) != 3 ||
		classes.GetClasses().GetModuleFormatVersion() != string(taught.View.Manifest.ModuleFormatVersion) {
		t.Errorf("the open view of the class catalog = %s", classes.GetClasses().GetJson())
	}
	for _, closed := range []string{"techniques", "traps"} {
		if _, ok := class[closed]; ok {
			t.Errorf("the open view of a class holds %q", closed)
		}
	}
	memo, err := w.packages.GetMemo(ctx, &v1.GetMemoRequest{PackageDigest: string(taught.Digest)})
	if err != nil {
		t.Fatal(err)
	}
	var whole struct {
		Parts []any `json:"parts"`
	}
	if err := json.Unmarshal(memo.GetMemo().GetJson(), &whole); err != nil || len(whole.Parts) != len(taught.View.Memo.Parts) || len(whole.Parts) == 0 {
		t.Errorf("the open view of the memo = %s, %v; want its %d parts", memo.GetMemo().GetJson(), err, len(taught.View.Memo.Parts))
	}

	none, err := w.packages.GetClasses(ctx, &v1.GetClassesRequest{PackageDigest: string(w.older.Digest)})
	if err != nil || none.GetClasses() != nil {
		t.Errorf("GetClasses of a module with none = %v, %v", none, err)
	}
	noMemo, err := w.packages.GetMemo(ctx, &v1.GetMemoRequest{PackageDigest: string(w.older.Digest)})
	if err != nil || noMemo.GetMemo() != nil {
		t.Errorf("GetMemo of a module with none = %v, %v", noMemo, err)
	}
}

// A version the image no longer gives, a digest it does not know and one that
// is no digest are refused, by each of the seven.
func TestTheOpenViewsAreRefusedForWhatTheImageDoesNotGive(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := t.Context()
	calls := map[string]func(string) error{
		"manifest": func(d string) error {
			_, err := w.packages.GetManifest(ctx, &v1.GetManifestRequest{PackageDigest: d})
			return err
		},
		"skill graph": func(d string) error {
			_, err := w.packages.GetSkillGraph(ctx, &v1.GetSkillGraphRequest{PackageDigest: d})
			return err
		},
		"techniques": func(d string) error {
			_, err := w.packages.GetTechniques(ctx, &v1.GetTechniquesRequest{PackageDigest: d})
			return err
		},
		"classes": func(d string) error {
			_, err := w.packages.GetClasses(ctx, &v1.GetClassesRequest{PackageDigest: d})
			return err
		},
		"memo": func(d string) error {
			_, err := w.packages.GetMemo(ctx, &v1.GetMemoRequest{PackageDigest: d})
			return err
		},
		"examples": func(d string) error {
			_, err := w.packages.GetExamples(ctx, &v1.GetExamplesRequest{PackageDigest: d})
			return err
		},
		"skill examples": func(d string) error {
			_, err := w.packages.GetSkillExamples(ctx, &v1.GetSkillExamplesRequest{PackageDigest: d})
			return err
		},
	}
	for name, call := range calls {
		t.Run(name, func(t *testing.T) {
			refusedAs(t, call(string(w.newer.Digest)), connect.CodeFailedPrecondition, v1.Cause_CAUSE_VERSION_NOT_GIVEN)
			refusedAs(t, call(outOfWindow), connect.CodeFailedPrecondition, v1.Cause_CAUSE_VERSION_NOT_GIVEN)
			refusedAs(t, call(unknown), connect.CodeUnavailable, v1.Cause_CAUSE_PACKAGE_UNKNOWN)
			refusedAs(t, call("sha256:"+strings.Repeat("A", 64)), connect.CodeInvalidArgument, v1.Cause_CAUSE_UNSPECIFIED)
			refusedAs(t, call(""), connect.CodeInvalidArgument, v1.Cause_CAUSE_UNSPECIFIED)
		})
	}
}

// connectGet is the address of a Connect GET of a method of PackageService with
// the message msg in JSON, as app sends one.
func connectGet(method, msg string) string {
	return "/novatrail.api.v1.PackageService/" + method + "?connect=v1&encoding=json&message=" + url.QueryEscape(msg)
}

// An open view is kept for a day by the HTTP cache, the examples, any of which
// may be stopped, for five minutes, and a refusal by nobody.
func TestAnOpenViewIsCachedForADayAndARefusalIsNot(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	res, body := w.get(t, connectGet("GetManifest", `{"package_digest":"`+string(w.older.Digest)+`"}`))
	if res.StatusCode != http.StatusOK || res.Header.Get("Cache-Control") != "public, max-age=86400" {
		t.Errorf("GET of a manifest = %d, Cache-Control %q: %s", res.StatusCode, res.Header.Get("Cache-Control"), body)
	}
	if res.Header.Get("Access-Control-Allow-Origin") != appOrigin {
		t.Errorf("GET of a manifest answers CORS to %q", res.Header.Get("Access-Control-Allow-Origin"))
	}
	res, body = w.get(t, connectGet("GetExamples", `{"package_digest":"`+string(w.older.Digest)+`"}`))
	if res.StatusCode != http.StatusOK || res.Header.Get("Cache-Control") != "public, max-age=300" {
		t.Errorf("GET of the examples = %d, Cache-Control %q: %s", res.StatusCode, res.Header.Get("Cache-Control"), body)
	}
	res, body = w.get(t, connectGet("GetSkillExamples", `{"package_digest":"`+string(w.solver.Digest)+`"}`))
	if res.StatusCode != http.StatusOK || res.Header.Get("Cache-Control") != "public, max-age=300" {
		t.Errorf("GET of the skill examples = %d, Cache-Control %q: %s", res.StatusCode, res.Header.Get("Cache-Control"), body)
	}
	for _, digest := range []string{string(w.newer.Digest), unknown, "x"} {
		res, body := w.get(t, connectGet("GetManifest", `{"package_digest":"`+digest+`"}`))
		if res.StatusCode == http.StatusOK || res.Header.Get("Cache-Control") != "no-store" {
			t.Errorf("GET of the manifest of %s = %d, Cache-Control %q: %s", digest, res.StatusCode, res.Header.Get("Cache-Control"), body)
		}
	}
}

// itemSkills is an edit for OwnEdited: the second item of the task pairs
// names skills of its own, adding before comparing, the task's.
func itemSkills(path string, data []byte) []byte {
	if path != "tasks/pairs.yaml" {
		return data
	}
	const check = "        check: {kind: choice, key: \"30\"}\n"
	return bytes.Replace(data, []byte(check), []byte(check+"    skills: {primary: [adding, comparing]}\n"), 1)
}

// The manifest comes with how many tasks the package holds, a template once,
// and how many train each skill, by the primary skills of the items, and with
// how many lessons, one for grown-ups too, whatever the viewer; the
// examples come in the manifest's order, each by its open view, with its band,
// its difficulty and the primary skills of its items, without a token. A
// module whose manifest names none gets none.
func TestTheExamplesAndTheCountsOfTasksComeWithoutAToken(t *testing.T) {
	t.Parallel()

	choices := packagestest.OwnEdited(t, "choices", "1.0.0", itemSkills)
	w := newWorldWith(t, []packagestest.Entry{{Pkg: choices, Release: "v0.2.0"}})
	ctx := t.Context()
	manifest, err := w.packages.GetManifest(ctx, &v1.GetManifestRequest{PackageDigest: string(choices.Digest)})
	if err != nil {
		t.Fatal(err)
	}
	if manifest.GetTaskCount() != 7 {
		t.Errorf("task_count = %d, want 7", manifest.GetTaskCount())
	}
	if manifest.GetLessonCount() != 3 {
		t.Errorf("lesson_count = %d, want 3", manifest.GetLessonCount())
	}
	want := map[string]int32{"comparing": 3, "adding": 5}
	if got := manifest.GetSkillTaskCounts(); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("skill_task_counts = %v, want %v", got, want)
	}
	for _, field := range []string{`"tagline"`, `"description"`, `"examples"`} {
		if !strings.Contains(string(manifest.GetManifest().GetJson()), field) {
			t.Errorf("the open view of the manifest lacks %s: %s", field, manifest.GetManifest().GetJson())
		}
	}

	res, err := w.packages.GetExamples(ctx, &v1.GetExamplesRequest{PackageDigest: string(choices.Digest)})
	if err != nil {
		t.Fatal(err)
	}
	wantExamples := []struct {
		id     string
		skills string
	}{{"pairs", "[comparing adding]"}, {"apples", "[adding]"}}
	if len(res.GetExamples()) != len(wantExamples) {
		t.Fatalf("GetExamples = %v, want %d", res, len(wantExamples))
	}
	for i, example := range res.GetExamples() {
		var open map[string]any
		if err := json.Unmarshal(example.GetTask().GetJson(), &open); err != nil {
			t.Fatal(err)
		}
		if open["id"] != wantExamples[i].id || example.GetTask().GetModuleFormatVersion() != string(w.older.View.Manifest.ModuleFormatVersion) {
			t.Errorf("example %d = %s, %s, want %s", i, example.GetTask().GetJson(), example.GetTask().GetModuleFormatVersion(), wantExamples[i].id)
		}
		if example.GetBandId() != "grades-1-2" || example.GetDifficulty() != 1 || fmt.Sprint(example.GetSkillIds()) != wantExamples[i].skills {
			t.Errorf("example %s: band %q, difficulty %d, skills %v, want grades-1-2, 1, %s", wantExamples[i].id,
				example.GetBandId(), example.GetDifficulty(), example.GetSkillIds(), wantExamples[i].skills)
		}
		for _, closed := range []string{"key", "solution", "trap_values", "skills", "band", "difficulty"} {
			if _, ok := open[closed]; ok || strings.Contains(string(example.GetTask().GetJson()), `"`+closed+`"`) {
				t.Errorf("the open view of example %s holds %q", wantExamples[i].id, closed)
			}
		}
	}

	none, err := w.packages.GetExamples(ctx, &v1.GetExamplesRequest{PackageDigest: string(w.solver.Digest)})
	if err != nil || len(none.GetExamples()) != 0 {
		t.Errorf("GetExamples of a module that names none = %v, %v", none, err)
	}
	counted, err := w.packages.GetManifest(ctx, &v1.GetManifestRequest{PackageDigest: string(w.solver.Digest)})
	if err != nil || len(w.solver.View.Tasks) == 0 || counted.GetTaskCount() != int32(len(w.solver.View.Tasks)) ||
		counted.GetLessonCount() != 0 {
		t.Errorf("the counts of a module with no examples and no lessons = %v, %v, want %d tasks", counted, err, len(w.solver.View.Tasks))
	}
	empty, err := w.packages.GetManifest(ctx, &v1.GetManifestRequest{PackageDigest: string(w.older.Digest)})
	if err != nil || empty.GetTaskCount() != 0 || empty.GetSkillTaskCounts() != nil || empty.GetLessonCount() != 0 {
		t.Errorf("the counts of a module with no tasks = %v, %v", empty, err)
	}
}

// pictured is an edit for OwnEdited: the task pick, an answer slot bound
// choice, gets a picture in its statement, and apples a difficulty of 2; a
// line it does not find fails the test, not the order it checks.
func pictured(t *testing.T) func(path string, data []byte) []byte {
	return func(path string, data []byte) []byte {
		var line, with string
		switch path {
		case "tasks/pick.yaml":
			line = "  - text: \"Which is more: three and four together, or five?\"\n"
			with = line + "  - picture: pictures/dot.png\n    alt: A dot.\n    width: 40\n    height: 40\n"
		case "tasks/apples.yaml":
			line, with = "difficulty: 1\n", "difficulty: 2\n"
		default:
			return data
		}
		if !bytes.Contains(data, []byte(line)) {
			t.Fatalf("%s has no line %q", path, line)
		}
		return bytes.Replace(data, []byte(line), []byte(with), 1)
	}
}

// The examples of each skill come without a token, under its local ID, each
// task by its open view: a picture first, a choice with no picture last, then
// the easiest, up to three. A template and a task for adults alone are none, and a package with no tasks gets no skill.
func TestTheExamplesOfEachSkillComeWithoutAToken(t *testing.T) {
	t.Parallel()

	choices := packagestest.OwnEdited(t, "choices", "1.0.0", packagestest.Then(itemSkills, pictured(t)))
	w := newWorldWith(t, []packagestest.Entry{{Pkg: choices, Release: "v0.2.0"}})
	ctx := t.Context()
	res, err := w.packages.GetSkillExamples(ctx, &v1.GetSkillExamplesRequest{PackageDigest: string(choices.Digest)})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string][]string{"adding": {"pick", "parity", "apples"}, "comparing": {"pairs"}}
	if len(res.GetSkills()) != len(want) {
		t.Errorf("GetSkillExamples gives the skills %v, want %v", slices.Sorted(maps.Keys(res.GetSkills())), slices.Sorted(maps.Keys(want)))
	}
	for skill, ids := range want {
		var got []string
		for _, task := range res.GetSkills()[skill].GetTasks() {
			var open map[string]any
			if err := json.Unmarshal(task.GetJson(), &open); err != nil {
				t.Fatal(err)
			}
			got = append(got, fmt.Sprint(open["id"]))
			if task.GetModuleFormatVersion() != string(w.older.View.Manifest.ModuleFormatVersion) {
				t.Errorf("the example %s of %s is of the format %q", open["id"], skill, task.GetModuleFormatVersion())
			}
			for _, closed := range []string{"key", "solution", "trap_values", "skills", "band", "difficulty"} {
				if strings.Contains(string(task.GetJson()), `"`+closed+`"`) {
					t.Errorf("the open view of the example %s holds %q", open["id"], closed)
				}
			}
		}
		if !slices.Equal(got, ids) {
			t.Errorf("the examples of %s = %v, want %v", skill, got, ids)
		}
	}
	if first := res.GetSkills()["adding"].GetTasks(); len(first) == 0 || !strings.Contains(string(first[0].GetJson()), `"picture":"pictures/dot.png"`) {
		t.Errorf("the first example of adding lacks its picture: %v", first)
	}

	none, err := w.packages.GetSkillExamples(ctx, &v1.GetSkillExamplesRequest{PackageDigest: string(w.older.Digest)})
	if err != nil || len(none.GetSkills()) != 0 {
		t.Errorf("GetSkillExamples of a module with no tasks = %v, %v", none, err)
	}
}

// CheckPackages names each digest of the request, in its order, with whether the
// image gives it; a digest that is no digest refuses the request.
func TestCheckPackagesGivesEachDigestInItsOrder(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	l := w.learner(t, "uid-owner")
	digests := []string{unknown, string(w.media.Digest), string(w.newer.Digest), outOfWindow, string(w.media.Digest)}
	res, err := w.packages.CheckPackages(l.ctx, &v1.CheckPackagesRequest{PackageDigests: digests})
	if err != nil {
		t.Fatal(err)
	}
	want := []v1.PackageStatus{
		v1.PackageStatus_PACKAGE_STATUS_UNKNOWN, v1.PackageStatus_PACKAGE_STATUS_GIVEN,
		v1.PackageStatus_PACKAGE_STATUS_NOT_GIVEN, v1.PackageStatus_PACKAGE_STATUS_NOT_GIVEN,
		v1.PackageStatus_PACKAGE_STATUS_GIVEN,
	}
	if len(res.GetPackages()) != len(want) {
		t.Fatalf("CheckPackages = %v, want %d", res, len(want))
	}
	for i, check := range res.GetPackages() {
		if check.GetPackageDigest() != digests[i] || check.GetStatus() != want[i] {
			t.Errorf("check %d = %v, want %s %v", i, check, digests[i], want[i])
		}
	}
	if res, err := w.packages.CheckPackages(l.ctx, &v1.CheckPackagesRequest{}); err != nil || len(res.GetPackages()) != 0 {
		t.Errorf("CheckPackages of none = %v, %v", res, err)
	}
	_, err = w.packages.CheckPackages(l.ctx, &v1.CheckPackagesRequest{PackageDigests: []string{string(w.media.Digest), "sha256:x"}})
	refusedAs(t, err, connect.CodeInvalidArgument, v1.Cause_CAUSE_UNSPECIFIED)
	_, err = w.packages.CheckPackages(t.Context(), &v1.CheckPackagesRequest{PackageDigests: digests})
	refusedAs(t, err, connect.CodeUnauthenticated, v1.Cause_CAUSE_UNSPECIFIED)
}

func catalogOf(t *testing.T, w *world, ctx context.Context, profileID string) map[string]string {
	t.Helper()
	res, err := w.modules.ListCatalog(ctx, &v1.ListCatalogRequest{ProfileId: profileID})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	var ids []string
	for _, m := range res.GetModules() {
		got[m.GetModuleId()] = m.GetPackageDigest()
		ids = append(ids, m.GetModuleId())
	}
	if !sorted(ids) {
		t.Errorf("the catalog is not in the order of its IDs: %v", ids)
	}
	return got
}

func sorted(ids []string) bool {
	for i := 1; i < len(ids); i++ {
		if ids[i-1] >= ids[i] {
			return false
		}
	}
	return true
}

// The catalog of a profile is the modules whose current version suits it by
// its audience, each with that version's digest.
func TestTheCatalogIsWhatSuitsTheProfile(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	l := w.learner(t, "uid-owner")
	adult := catalogOf(t, w, l.ctx, l.adult)
	if len(adult) != 2 || adult["example/smallest"] != string(w.older.Digest) || adult["example/with-media-and-notice"] != string(w.media.Digest) {
		t.Errorf("the catalog of an adult = %v, want the current smallest and the one with media", adult)
	}
	child := catalogOf(t, w, l.ctx, l.child)
	if len(child) != 2 || child["example/with-solver"] != string(w.solver.Digest) || child["example/with-media-and-notice"] != string(w.media.Digest) {
		t.Errorf("the catalog of a child = %v, want the one with media and the one with the solver", child)
	}
}

func connectedOf(modules []*v1.ConnectedModule) string {
	var parts []string
	for _, m := range modules {
		parts = append(parts, m.GetModuleId()+"="+m.GetPackageDigest())
	}
	return strings.Join(parts, " ")
}

// A module is connected once, in the order of the connections, with the digest
// of its current version, and disconnected without a trace.
func TestModulesAreConnectedAndDisconnected(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	l := w.learner(t, "uid-owner")
	connectTo := func(profileID, id string) (*v1.ConnectModuleResponse, error) {
		return w.modules.ConnectModule(l.ctx, &v1.ConnectModuleRequest{ProfileId: profileID, ModuleId: id})
	}
	if _, err := connectTo(l.adult, "example/with-media-and-notice"); err != nil {
		t.Fatal(err)
	}
	if _, err := connectTo(l.adult, "example/smallest"); err != nil {
		t.Fatal(err)
	}
	again, err := connectTo(l.adult, "example/with-media-and-notice")
	if err != nil {
		t.Fatal(err)
	}
	want := "example/with-media-and-notice=" + string(w.media.Digest) + " example/smallest=" + string(w.older.Digest)
	if got := connectedOf(again.GetModules()); got != want {
		t.Errorf("connected = %s, want %s", got, want)
	}
	if again.GetModules()[0].GetConnectedAt().AsTime().IsZero() {
		t.Error("a connected module has no time of its connection")
	}

	_, err = connectTo(l.adult, "example/none")
	refusedAs(t, err, connect.CodeNotFound, v1.Cause_CAUSE_NOT_FOUND)
	_, err = connectTo(l.adult, "example/with-solver")
	refusedAs(t, err, connect.CodeFailedPrecondition, v1.Cause_CAUSE_NO_CURRENT_VERSION)
	_, err = connectTo(l.adult, "example/older")
	refusedAs(t, err, connect.CodeFailedPrecondition, v1.Cause_CAUSE_NO_CURRENT_VERSION)

	// A module connected whose current version does not suit the learner, or that
	// has none, comes with no digest.
	for _, id := range []string{"example/with-solver", "example/older"} {
		if err := store.ConnectModule(t.Context(), w.pool, l.adult, id); err != nil {
			t.Fatal(err)
		}
	}
	listed, err := w.modules.ListConnectedModules(l.ctx, &v1.ListConnectedModulesRequest{ProfileId: l.adult})
	if err != nil {
		t.Fatal(err)
	}
	if got := connectedOf(listed.GetModules()); got != want+" example/older= example/with-solver=" && got != want+" example/with-solver= example/older=" {
		t.Errorf("connected = %s, want the two with no digest after %s", got, want)
	}

	// Its repeat is no refusal: a module connected already stays as it is,
	// though it has no current version for the learner now.
	repeat, err := connectTo(l.adult, "example/with-solver")
	if err != nil || len(repeat.GetModules()) != 4 {
		t.Errorf("ConnectModule of a module connected already = %v, %v; want the modules connected", repeat, err)
	}

	none, err := w.modules.DisconnectModule(l.ctx, &v1.DisconnectModuleRequest{ProfileId: l.adult, ModuleId: "example/none"})
	if err != nil || len(none.GetModules()) != 4 {
		t.Errorf("DisconnectModule of a module not connected = %v, %v", none, err)
	}
	gone, err := w.modules.DisconnectModule(l.ctx, &v1.DisconnectModuleRequest{ProfileId: l.adult, ModuleId: "example/with-media-and-notice"})
	if err != nil || len(gone.GetModules()) != 3 || gone.GetModules()[0].GetModuleId() != "example/smallest" {
		t.Errorf("DisconnectModule = %v, %v", gone, err)
	}

	child, err := connectTo(l.child, "example/with-solver")
	if err != nil || connectedOf(child.GetModules()) != "example/with-solver="+string(w.solver.Digest) {
		t.Errorf("the child's connection = %v, %v", child, err)
	}
}

// A task skill is set on a connected module, a skill of the graph of its
// current version, comes with the modules connected and is given back to the
// tutor with none; a skill the graph does not have, or the graph of the current
// version no longer has, is none. A module not connected, or a skill the graph
// does not have, is "not found", a module with no current version for the
// learner is refused so, and one solved on the sheet is malformed.
func TestATaskSkillIsSetOnAConnectedModule(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	l := w.learner(t, "uid-owner")
	skill := "example/with-solver/skill/arithmetic-tricks"
	set := func(profileID, module, skill string) (*v1.SetTaskSkillResponse, error) {
		return w.modules.SetTaskSkill(l.ctx, &v1.SetTaskSkillRequest{ProfileId: profileID, ModuleId: module, Skill: skill})
	}
	if _, err := w.modules.ConnectModule(l.ctx, &v1.ConnectModuleRequest{ProfileId: l.child, ModuleId: "example/with-solver"}); err != nil {
		t.Fatal(err)
	}
	res, err := set(l.child, "example/with-solver", skill)
	if err != nil || len(res.GetModules()) != 1 || res.GetModules()[0].GetTaskSkill() != skill {
		t.Fatalf("SetTaskSkill = %v, %v; want the module with its skill", res, err)
	}
	listed, err := w.modules.ListConnectedModules(l.ctx, &v1.ListConnectedModulesRequest{ProfileId: l.child})
	if err != nil || listed.GetModules()[0].GetTaskSkill() != skill {
		t.Errorf("ListConnectedModules = %v, %v; want the task skill", listed, err)
	}
	if res, err := set(l.child, "example/with-solver", ""); err != nil || res.GetModules()[0].GetTaskSkill() != "" {
		t.Errorf("the skill given back = %v, %v; want none", res, err)
	}
	// A skill the current graph no longer has is the tutor's choice again.
	if _, err := w.pool.Exec(t.Context(), `UPDATE connected_modules SET task_skill = 'example/with-solver/skill/gone' WHERE profile_id = $1`, l.child); err != nil {
		t.Fatal(err)
	}
	if listed, err := w.modules.ListConnectedModules(l.ctx, &v1.ListConnectedModulesRequest{ProfileId: l.child}); err != nil || listed.GetModules()[0].GetTaskSkill() != "" {
		t.Errorf("a skill gone = %v, %v; want none", listed, err)
	}

	_, err = set(l.child, "example/with-solver", "example/with-solver/skill/none")
	refusedAs(t, err, connect.CodeNotFound, v1.Cause_CAUSE_NOT_FOUND)
	_, err = set(l.child, "example/with-solver", "example/smallest/skill/arithmetic-tricks")
	refusedAs(t, err, connect.CodeNotFound, v1.Cause_CAUSE_NOT_FOUND)
	_, err = set(l.child, "example/with-media-and-notice", "")
	refusedAs(t, err, connect.CodeNotFound, v1.Cause_CAUSE_NOT_FOUND)
	_, err = set(l.adult, "example/with-solver", "")
	refusedAs(t, err, connect.CodeNotFound, v1.Cause_CAUSE_NOT_FOUND)
	if err := store.ConnectModule(t.Context(), w.pool, l.adult, "example/with-solver"); err != nil {
		t.Fatal(err)
	}
	_, err = set(l.adult, "example/with-solver", skill)
	refusedAs(t, err, connect.CodeFailedPrecondition, v1.Cause_CAUSE_NO_CURRENT_VERSION)
}

// A module whose current version names the selection fixed is solved on the
// sheet: connected, it says so, and a task skill of it is malformed. Its older
// version, adaptive, makes no difference.
func TestAFixedSetIsOnTheSheet(t *testing.T) {
	t.Parallel()

	board := packagestest.As("example/board", "[under_13, adult]")
	w := newWorldWith(t, []packagestest.Entry{
		{Pkg: packagestest.OwnEdited(t, "choices", "0.9.0", board), Release: "v0.1.0"},
		{Pkg: packagestest.OwnEdited(t, "choices", "1.0.0", packagestest.Then(board, packagestest.Fixed)), Release: "v0.2.0"},
	})
	l := w.learner(t, "uid-owner")
	connected, err := w.modules.ConnectModule(l.ctx, &v1.ConnectModuleRequest{ProfileId: l.child, ModuleId: "example/board"})
	if err != nil || len(connected.GetModules()) != 1 || !connected.GetModules()[0].GetOnSheet() {
		t.Fatalf("ConnectModule = %v, %v; want the board on the sheet", connected, err)
	}
	_, err = w.modules.SetTaskSkill(l.ctx, &v1.SetTaskSkillRequest{ProfileId: l.child, ModuleId: "example/board", Skill: "example/board/skill/adding"})
	refusedAs(t, err, connect.CodeInvalidArgument, v1.Cause_CAUSE_UNSPECIFIED)
	listed, err := w.modules.ConnectModule(l.ctx, &v1.ConnectModuleRequest{ProfileId: l.child, ModuleId: "example/with-solver"})
	if err != nil || len(listed.GetModules()) != 2 || listed.GetModules()[1].GetOnSheet() {
		t.Errorf("ConnectModule = %v, %v; want an adaptive module off the sheet", listed, err)
	}
}

// The courses are each course of the index by its current version, in the order
// of their IDs, with those of its grades whose module the catalog gives the
// learner, from the lowest: a module of another age category, of no current
// version, or not in the index is no grade, and a course left with none, or
// of a format api does not read, is none. The deployment's list narrows them as
// it narrows the catalog, a course has its icon or none, and a profile whose
// consent is not confirmed gets none.
func TestTheCoursesAreTheirCurrentVersionsWithTheLearnersGrades(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	l := w.learner(t, "uid-owner")
	of := func(profileID string) string {
		t.Helper()
		res, err := w.modules.ListCourses(l.ctx, &v1.ListCoursesRequest{ProfileId: profileID})
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, c := range res.GetCourses() {
			line := c.GetCourseId() + " " + c.GetVersion() + " " + c.GetTitle()
			for _, g := range c.GetGrades() {
				line += fmt.Sprintf(" %d=%s", g.GetGrade(), g.GetModuleId())
			}
			out = append(out, line)
		}
		return strings.Join(out, "; ")
	}
	if got, want := of(l.adult), "example/adults 0.1.0 Adults 1=example/smallest; "+
		"example/course 1.1.0 Course 1=example/smallest 3=example/with-media-and-notice"; got != want {
		t.Errorf("the courses of an adult = %s, want %s", got, want)
	}
	if got, want := of(l.child), "example/course 1.1.0 Course 2=example/with-solver 3=example/with-media-and-notice"; got != want {
		t.Errorf("the courses of a child = %s, want %s", got, want)
	}
	res, err := w.modules.ListCourses(l.ctx, &v1.ListCoursesRequest{ProfileId: l.child})
	if err != nil {
		t.Fatal(err)
	}
	if c := res.GetCourses()[0]; !c.GetEvolving() || c.GetSubject() != "mathematics" || c.GetLanguage() != "en" || c.GetDescription() != "A course of Course." ||
		c.GetIcon().GetGlyph() != "star" || c.GetIcon().GetColour() != "blue" {
		t.Errorf("the course = %v, want its fields of the index", c)
	}
	if adults, err := w.modules.ListCourses(l.ctx, &v1.ListCoursesRequest{ProfileId: l.adult}); err != nil || len(adults.GetCourses()) == 0 || adults.GetCourses()[0].GetIcon() != nil {
		t.Errorf("the course with no icon = %v, %v; want no icon", adults, err)
	}
	// The title and the description come in the text language the screen finds
	// among the course's languages, else in its explanation language.
	for screen, want := range map[string]string{"": "en Course A course of Course.", "ru-RU": "ru Курс Курс для курса.", "de": "en Course A course of Course."} {
		res, err := w.modules.ListCourses(l.ctx, &v1.ListCoursesRequest{ProfileId: l.child, ScreenLanguage: screen})
		if err != nil {
			t.Fatal(err)
		}
		c := res.GetCourses()[0]
		if got := c.GetTextLanguage() + " " + c.GetTitle() + " " + c.GetDescription(); got != want || !slices.Equal(c.GetTranslations(), []string{"ru"}) || c.GetLanguage() != "en" {
			t.Errorf("the course on a screen in %q = %s, %v; want %s, translations [ru]", screen, got, c.GetTranslations(), want)
		}
	}
	_, err = w.modules.ListCourses(l.ctx, &v1.ListCoursesRequest{ProfileId: l.child, ScreenLanguage: "en_GB"})
	if connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Errorf("the courses on a screen of no tag = %v; want invalid_argument", err)
	}

	if err := w.set.List([]formatv0.ModuleID{"example/with-media-and-notice"}); err != nil {
		t.Fatal(err)
	}
	if got, want := of(l.adult), "example/course 1.1.0 Course 3=example/with-media-and-notice"; got != want {
		t.Errorf("the courses of an adult by the deployment's list = %s, want %s", got, want)
	}

	if _, err := w.pool.Exec(t.Context(), `DELETE FROM consents WHERE profile_id = $1`, l.child); err != nil {
		t.Fatal(err)
	}
	_, err = w.modules.ListCourses(l.ctx, &v1.ListCoursesRequest{ProfileId: l.child})
	refusedAs(t, err, connect.CodeFailedPrecondition, v1.Cause_CAUSE_NO_CONSENT)
}

// The deployment's list narrows the catalog: a module it leaves out is given to
// nobody, is refused a connection as a module with no current version is, and
// connected already, it stays, with no digest.
func TestTheListOfTheDeploymentNarrowsTheCatalog(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	l := w.learner(t, "uid-owner")
	if err := store.ConnectModule(t.Context(), w.pool, l.adult, "example/smallest"); err != nil {
		t.Fatal(err)
	}
	if err := w.set.List([]formatv0.ModuleID{"example/with-media-and-notice"}); err != nil {
		t.Fatal(err)
	}
	if adult := catalogOf(t, w, l.ctx, l.adult); len(adult) != 1 || adult["example/with-media-and-notice"] != string(w.media.Digest) {
		t.Errorf("the catalog of an adult = %v, want the one with media alone", adult)
	}
	if child := catalogOf(t, w, l.ctx, l.child); len(child) != 1 || child["example/with-media-and-notice"] != string(w.media.Digest) {
		t.Errorf("the catalog of a child = %v, want the one with media alone", child)
	}
	_, err := w.modules.ConnectModule(l.ctx, &v1.ConnectModuleRequest{ProfileId: l.child, ModuleId: "example/with-solver"})
	refusedAs(t, err, connect.CodeFailedPrecondition, v1.Cause_CAUSE_NO_CURRENT_VERSION)
	connected, err := w.modules.ConnectModule(l.ctx, &v1.ConnectModuleRequest{ProfileId: l.adult, ModuleId: "example/with-media-and-notice"})
	if err != nil {
		t.Fatal(err)
	}
	want := "example/smallest= example/with-media-and-notice=" + string(w.media.Digest)
	if got := connectedOf(connected.GetModules()); got != want {
		t.Errorf("connected = %s, want %s", got, want)
	}
}

// A profile whose consent is not confirmed gets none of the modules, and a
// profile that is not the account's is none.
func TestTheModulesWaitForTheConsent(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	l := w.learner(t, "uid-owner")
	if _, err := w.pool.Exec(t.Context(), `DELETE FROM consents WHERE profile_id = $1`, l.child); err != nil {
		t.Fatal(err)
	}
	_, err := w.modules.ListCatalog(l.ctx, &v1.ListCatalogRequest{ProfileId: l.child})
	refusedAs(t, err, connect.CodeFailedPrecondition, v1.Cause_CAUSE_NO_CONSENT)
	_, err = w.modules.ConnectModule(l.ctx, &v1.ConnectModuleRequest{ProfileId: l.child, ModuleId: "example/with-solver"})
	refusedAs(t, err, connect.CodeFailedPrecondition, v1.Cause_CAUSE_NO_CONSENT)
	_, err = w.modules.DisconnectModule(l.ctx, &v1.DisconnectModuleRequest{ProfileId: l.child, ModuleId: "example/with-solver"})
	refusedAs(t, err, connect.CodeFailedPrecondition, v1.Cause_CAUSE_NO_CONSENT)
	_, err = w.modules.ListConnectedModules(l.ctx, &v1.ListConnectedModulesRequest{ProfileId: l.child})
	refusedAs(t, err, connect.CodeFailedPrecondition, v1.Cause_CAUSE_NO_CONSENT)

	other := w.learner(t, "uid-other")
	_, err = w.modules.ListCatalog(other.ctx, &v1.ListCatalogRequest{ProfileId: l.adult})
	refusedAs(t, err, connect.CodeNotFound, v1.Cause_CAUSE_NO_PROFILE)
}

// failing is the pool, whose statements that hold failOn fail.
type failing struct {
	*pgxpool.Pool
	failOn string
}

var errDown = errors.New("the test's database is down")

type failedRow struct{}

func (failedRow) Scan(...any) error { return errDown }

func (f *failing) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if strings.Contains(sql, f.failOn) {
		return failedRow{}
	}
	return f.Pool.QueryRow(ctx, sql, args...)
}

func (f *failing) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if strings.Contains(sql, f.failOn) {
		return nil, errDown
	}
	return f.Pool.Query(ctx, sql, args...)
}

func (f *failing) Begin(ctx context.Context) (pgx.Tx, error) {
	if f.failOn == "BEGIN" {
		return nil, errDown
	}
	tx, err := f.Pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	return &failingTx{Tx: tx, failOn: f.failOn}, nil
}

// failingTx is a transaction of the pool, whose statements that hold failOn
// fail.
type failingTx struct {
	pgx.Tx
	failOn string
}

func (f *failingTx) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	if strings.Contains(sql, f.failOn) {
		return pgconn.CommandTag{}, errDown
	}
	return f.Tx.Exec(ctx, sql, args...)
}

func (f *failingTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if strings.Contains(sql, f.failOn) {
		return failedRow{}
	}
	return f.Tx.QueryRow(ctx, sql, args...)
}

func (f *failingTx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if strings.Contains(sql, f.failOn) {
		return nil, errDown
	}
	return f.Tx.Query(ctx, sql, args...)
}

// A database that fails is unavailable, at each step of a request.
func TestADatabaseThatFailsIsUnavailable(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		failOn string
		// fail is the requests that fail: connect, connect a module that cannot
		// be, disconnect and list.
		fail [4]bool
	}{
		{"consents", [4]bool{true, true, true, true}},
		{"BEGIN", [4]bool{true, false, true, false}},
		{"INSERT INTO connected_modules", [4]bool{true, false, false, false}},
		{"DELETE FROM connected_modules", [4]bool{false, false, true, false}},
		{"ORDER BY c.connected_at", [4]bool{true, true, true, true}},
		{"FROM stopped_tasks", [4]bool{true, true, true, true}},
	} {
		t.Run(tc.failOn, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t, func(pool *pgxpool.Pool) catalog.DB { return &failing{Pool: pool, failOn: tc.failOn} })
			l := w.learner(t, "uid-owner")
			requests := [4]func() error{
				func() error {
					_, err := w.modules.ConnectModule(l.ctx, &v1.ConnectModuleRequest{ProfileId: l.adult, ModuleId: "example/smallest"})
					return err
				},
				func() error {
					_, err := w.modules.ConnectModule(l.ctx, &v1.ConnectModuleRequest{ProfileId: l.adult, ModuleId: "example/with-solver"})
					return err
				},
				func() error {
					_, err := w.modules.DisconnectModule(l.ctx, &v1.DisconnectModuleRequest{ProfileId: l.adult, ModuleId: "example/smallest"})
					return err
				},
				func() error {
					_, err := w.modules.ListConnectedModules(l.ctx, &v1.ListConnectedModulesRequest{ProfileId: l.adult})
					return err
				},
			}
			for i, request := range requests {
				err := request()
				if tc.fail[i] {
					refusedAs(t, err, connect.CodeUnavailable, v1.Cause_CAUSE_UNSPECIFIED)
				} else if connect.CodeOf(err) == connect.CodeUnavailable {
					t.Errorf("request %d failed: %v", i, err)
				}
			}
		})
	}
}

// A task skill on a database that fails is unavailable: its write, and the read
// of the modules connected that says why a module is not offered.
func TestATaskSkillOnADatabaseThatFailsIsUnavailable(t *testing.T) {
	t.Parallel()

	for failOn, module := range map[string]string{
		"UPDATE connected_modules": "example/with-media-and-notice",
		"ORDER BY c.connected_at":  "example/with-solver",
	} {
		t.Run(failOn, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t, func(pool *pgxpool.Pool) catalog.DB { return &failing{Pool: pool, failOn: failOn} })
			l := w.learner(t, "uid-owner")
			if err := store.ConnectModule(t.Context(), w.pool, l.adult, module); err != nil {
				t.Fatal(err)
			}
			_, err := w.modules.SetTaskSkill(l.ctx, &v1.SetTaskSkillRequest{ProfileId: l.adult, ModuleId: module})
			refusedAs(t, err, connect.CodeUnavailable, v1.Cause_CAUSE_UNSPECIFIED)
		})
	}
}

// A request of an account marked "deleting" after the checks writes nothing.
func TestAnAccountMarkedMeanwhileIsGone(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	l := w.learner(t, "uid-owner")
	marked := &marking{Pool: w.pool, accountID: l.accountID}
	w2 := newWorldOn(t, w, marked)
	_, err := w2.ConnectModule(l.ctx, &v1.ConnectModuleRequest{ProfileId: l.adult, ModuleId: "example/smallest"})
	refusedAs(t, err, connect.CodeUnauthenticated, v1.Cause_CAUSE_ACCOUNT_GONE)
	if n, _ := store.ConnectedModules(t.Context(), w.pool, l.adult); len(n) != 0 {
		t.Errorf("an account marked has %d modules connected", len(n))
	}
}

// marking is the pool, which marks the account "deleting" as the request
// begins its write, as a deletion on another device would.
type marking struct {
	*pgxpool.Pool
	accountID string
}

func (m *marking) Begin(ctx context.Context) (pgx.Tx, error) {
	if _, err := m.Exec(ctx, `UPDATE accounts SET deleting_at = now() WHERE id = $1`, m.accountID); err != nil {
		return nil, err
	}
	return m.Pool.Begin(ctx)
}

// newWorldOn is a ModuleService of w's catalog on db, behind the same checks.
func newWorldOn(t *testing.T, w *world, db catalog.DB) apiv1connect.ModuleServiceClient {
	t.Helper()
	set := packagestest.Set(t, packagestest.Entry{Pkg: w.older, Release: "v0.1.0"})
	cat, err := catalog.New(set)
	if err != nil {
		t.Fatal(err)
	}
	log := logging.New(w.log, slog.LevelInfo)
	srv := rpc.NewServer(rpc.Deps{Signin: w.signin, DB: w.pool, Rights: w.rights, Log: log, RequestTimeout: 10 * time.Second},
		rpc.Handlers{Module: cat.Modules(db)})
	httpServer := httptest.NewServer(server.Routes(log, nil, func(mux *http.ServeMux) { rpc.Mount(mux, srv) }))
	t.Cleanup(httpServer.Close)
	return apiv1connect.NewModuleServiceClient(connect.NewClient(connecthttp.NewTransport(httpServer.Client(), httpServer.URL)))
}

// A package's texts come in the language of the screen, as the Lookup of RFC 4647
// finds it among the package's languages, else in its explanation language, and
// the open view names the language it is in; a malformed tag is refused.
func TestAPackageSpeaksTheLanguageOfTheScreen(t *testing.T) {
	t.Parallel()

	translated := packagestest.Translated(t, "choices")
	w := newWorldWith(t, []packagestest.Entry{{Pkg: translated, Release: "v0.2.0"}})
	ctx, digest := t.Context(), string(translated.Digest)
	for screen, want := range map[string]struct{ language, title, skill string }{
		"ru-RU": {"ru", "Выбор", "Сложение"}, "": {"en", "Choosing", "Adding"}, "de": {"en", "Choosing", "Adding"},
	} {
		manifest, err := w.packages.GetManifest(ctx, &v1.GetManifestRequest{PackageDigest: digest, ScreenLanguage: screen})
		if err != nil {
			t.Fatal(err)
		}
		if got := manifest.GetManifest(); got.GetTextLanguage() != want.language || !strings.Contains(string(got.GetJson()), want.title) {
			t.Errorf("the manifest on a screen in %q = %s in %q; want %q in %q", screen, got.GetJson(), got.GetTextLanguage(), want.title, want.language)
		}
		graph, err := w.packages.GetSkillGraph(ctx, &v1.GetSkillGraphRequest{PackageDigest: digest, ScreenLanguage: screen})
		if err != nil || graph.GetSkillGraph().GetTextLanguage() != want.language || !strings.Contains(string(graph.GetSkillGraph().GetJson()), want.skill) {
			t.Errorf("the skill graph on a screen in %q = %v, %v; want %q in %q", screen, graph, err, want.skill, want.language)
		}
		examples, err := w.packages.GetExamples(ctx, &v1.GetExamplesRequest{PackageDigest: digest, ScreenLanguage: screen})
		if err != nil || len(examples.GetExamples()) == 0 || examples.GetExamples()[0].GetTask().GetTextLanguage() != want.language {
			t.Errorf("the examples on a screen in %q = %v, %v; want them in %q", screen, examples, err, want.language)
		}
	}
	for name, call := range map[string]func(string) error{
		"GetManifest": func(screen string) error {
			_, err := w.packages.GetManifest(ctx, &v1.GetManifestRequest{PackageDigest: digest, ScreenLanguage: screen})
			return err
		},
		"GetSkillExamples": func(screen string) error {
			_, err := w.packages.GetSkillExamples(ctx, &v1.GetSkillExamplesRequest{PackageDigest: digest, ScreenLanguage: screen})
			return err
		},
	} {
		if err := call("en_GB"); connect.CodeOf(err) != connect.CodeInvalidArgument || !strings.Contains(err.Error(), "screen_language") {
			t.Errorf("%s on a malformed screen: %v, want screen_language refused", name, err)
		}
	}
}
