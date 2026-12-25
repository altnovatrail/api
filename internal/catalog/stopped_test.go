package catalog_test

import (
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"

	"connectrpc.com/connect/v2"
	v1 "github.com/altnovatrail/spec/contracts/novatrail/api/v1"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/altnovatrail/api/internal/catalog"
	"github.com/altnovatrail/api/internal/packages/packagestest"
	"github.com/altnovatrail/api/internal/store"
)

// stop stops the tasks of the module example/choices at a version it never had.
func (w *world) stop(t *testing.T, tasks ...string) {
	t.Helper()
	var stops []store.StoppedTask
	for _, task := range tasks {
		stops = append(stops, store.StoppedTask{ModuleID: "example/choices", ModuleVersion: "0.0.1", TaskID: task, Reason: "answer_leak"})
	}
	if err := pgx.BeginFunc(t.Context(), w.pool, func(tx pgx.Tx) error {
		_, err := store.StopTasks(t.Context(), tx, stops)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

// idsOf is the local IDs of the tasks by their open views.
func idsOf(t *testing.T, views ...*v1.OpenView) []string {
	t.Helper()
	var ids []string
	for _, view := range views {
		var open struct{ ID string }
		if err := json.Unmarshal(view.GetJson(), &open); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, open.ID)
	}
	return ids
}

// From the next request on a task stopped at any version of its module is no
// example of it, nor of a skill, which goes without one in its place, and out of
// the answer once it has none left; the check of the packages names it on each
// package that holds it and is given.
func TestAStoppedTaskIsNoExampleAndIsNamed(t *testing.T) {
	t.Parallel()

	choices := packagestest.Own(t, "choices")
	withdrawn := packagestest.Own(t, "choices", "0.9.0")
	w := newWorldWith(t, []packagestest.Entry{{Pkg: choices, Release: "v0.2.0"}, {Pkg: withdrawn, Release: "v0.1.0", Withdrawn: "wrong_key"}})
	l := w.learner(t, "uid-owner")
	examples := func() (named []string, skills map[string][]string) {
		t.Helper()
		of, err := w.packages.GetExamples(t.Context(), &v1.GetExamplesRequest{PackageDigest: string(choices.Digest)})
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range of.GetExamples() {
			named = append(named, idsOf(t, e.GetTask())...)
		}
		each, err := w.packages.GetSkillExamples(t.Context(), &v1.GetSkillExamplesRequest{PackageDigest: string(choices.Digest)})
		if err != nil {
			t.Fatal(err)
		}
		skills = map[string][]string{}
		for skill, e := range each.GetSkills() {
			skills[skill] = idsOf(t, e.GetTasks()...)
		}
		return named, skills
	}
	checked := func() [][]string {
		t.Helper()
		res, err := w.packages.CheckPackages(l.ctx, &v1.CheckPackagesRequest{PackageDigests: []string{string(choices.Digest), string(withdrawn.Digest), string(w.media.Digest), unknown}})
		if err != nil {
			t.Fatal(err)
		}
		var out [][]string
		for _, p := range res.GetPackages() {
			out = append(out, p.GetStoppedTaskIds())
		}
		return out
	}

	named, before := examples()
	if !slices.Equal(named, []string{"pairs", "apples"}) || len(before["adding"]) != 3 || !slices.Equal(before["comparing"], []string{"pairs"}) {
		t.Fatalf("the examples = %v and %v", named, before)
	}
	for i, ids := range checked() {
		if len(ids) != 0 {
			t.Errorf("package %d has %v stopped, want none", i, ids)
		}
	}

	w.stop(t, "pairs", "apples", "greater", "no-more")
	named, skills := examples()
	want := map[string][]string{"adding": slices.DeleteFunc(slices.Clone(before["adding"]), func(id string) bool { return id == "apples" })}
	if len(named) != 0 || !maps.EqualFunc(skills, want, slices.Equal[[]string]) {
		t.Errorf("the examples after the stop = %v and %v, want none and %v", named, skills, want)
	}
	if got := checked(); !slices.Equal(got[0], []string{"apples", "greater", "pairs"}) || len(got[1])+len(got[2])+len(got[3]) != 0 {
		t.Errorf("the tasks stopped = %v, want apples, greater and pairs of the package given alone", got)
	}
}

// A task the index of the image withdraws, at whatever version of its module, is
// named and left out of the examples as one the operator stopped is, beside it.
func TestATaskTheIndexWithdrawsIsNoExampleAndIsNamed(t *testing.T) {
	t.Parallel()

	choices := packagestest.Own(t, "choices")
	w := newWorldWith(t, []packagestest.Entry{{Pkg: choices, Release: "v0.2.0"},
		{Pkg: packagestest.Own(t, "choices", "0.9.0"), Release: "v0.1.0", WithdrawnTasks: map[string]string{"pairs": "wrong_key"}}})
	l := w.learner(t, "uid-owner")
	w.stop(t, "greater")
	of, err := w.packages.GetExamples(t.Context(), &v1.GetExamplesRequest{PackageDigest: string(choices.Digest)})
	if err != nil {
		t.Fatal(err)
	}
	var named []string
	for _, e := range of.GetExamples() {
		named = append(named, idsOf(t, e.GetTask())...)
	}
	if !slices.Equal(named, []string{"apples"}) {
		t.Errorf("the examples = %v, want apples alone", named)
	}
	res, err := w.packages.CheckPackages(l.ctx, &v1.CheckPackagesRequest{PackageDigests: []string{string(choices.Digest)}})
	if err != nil || !slices.Equal(res.GetPackages()[0].GetStoppedTaskIds(), []string{"greater", "pairs"}) {
		t.Errorf("the check of the package = %v, %v; want greater and pairs stopped", res, err)
	}
}

// The examples and the check of the packages on a database that cannot give the
// stops are unavailable, and nobody keeps the refusal; the open views of a
// package, which hold no task, need no database.
func TestTheExamplesWithoutTheStopsAreUnavailable(t *testing.T) {
	t.Parallel()

	w := newWorld(t, func(pool *pgxpool.Pool) catalog.DB { return &failing{Pool: pool, failOn: "FROM stopped_tasks"} })
	l := w.learner(t, "uid-owner")
	digest := string(w.solver.Digest)
	for _, method := range []string{"GetExamples", "GetSkillExamples"} {
		res, body := w.get(t, connectGet(method, `{"package_digest":"`+digest+`"}`))
		if res.StatusCode != http.StatusServiceUnavailable || res.Header.Get("Cache-Control") != "no-store" || strings.Contains(string(body), "stopped") {
			t.Errorf("%s = %d, Cache-Control %q: %s; want it unavailable and kept by nobody", method, res.StatusCode, res.Header.Get("Cache-Control"), body)
		}
	}
	_, err := w.packages.CheckPackages(l.ctx, &v1.CheckPackagesRequest{PackageDigests: []string{digest}})
	refusedAs(t, err, connect.CodeUnavailable, v1.Cause_CAUSE_UNSPECIFIED)
	if _, err := w.packages.GetManifest(t.Context(), &v1.GetManifestRequest{PackageDigest: digest}); err != nil {
		t.Errorf("GetManifest = %v, want it given", err)
	}
}
