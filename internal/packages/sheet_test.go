package packages_test

import (
	"maps"
	"slices"
	"testing"

	"github.com/altnovatrail/spec/types/formatv0"

	"github.com/altnovatrail/api/internal/packages"
	"github.com/altnovatrail/api/internal/packages/packagestest"
	"github.com/altnovatrail/api/internal/stops"
	"github.com/altnovatrail/api/internal/store"
)

// A module is solved on the sheet when the manifest of its current version
// names the selection fixed: a module whose current version is adaptive is
// not, though an older version was fixed, and a module with no current version,
// or none in the index, is on no sheet.
func TestTheModulesOnTheSheet(t *testing.T) {
	t.Parallel()

	board := packagestest.OwnEdited(t, "choices", "1.0.0", packagestest.Then(packagestest.As("example/board", "[adult]"), packagestest.Fixed))
	wasFixed := packagestest.OwnEdited(t, "choices", "1.0.0", packagestest.Then(packagestest.As("example/was-fixed", "[adult]"), packagestest.Fixed))
	nowAdaptive := packagestest.OwnEdited(t, "choices", "1.1.0", packagestest.As("example/was-fixed", "[adult]"))
	gone := packagestest.OwnEdited(t, "choices", "1.0.0", packagestest.Then(packagestest.As("example/gone", "[adult]"), packagestest.Fixed))
	set := packagestest.Set(t,
		packagestest.Entry{Pkg: board, Release: "v0.1.0"},
		packagestest.Entry{Pkg: wasFixed, Release: "v0.1.0"},
		packagestest.Entry{Pkg: nowAdaptive, Release: "v0.2.0"},
		packagestest.Entry{Pkg: gone, Release: "v0.1.0", Withdrawn: "wrong_key"},
		packagestest.Entry{Pkg: packagestest.Own(t, "choices"), Release: "v0.1.0"},
	)
	for id, want := range map[formatv0.ModuleID]bool{
		"example/board": true, "example/was-fixed": false, "example/gone": false, "example/choices": false, "example/none": false,
	} {
		if got := set.OnSheet(id); got != want {
			t.Errorf("OnSheet(%s) = %v, want %v", id, got, want)
		}
	}
}

// The packages whose manifest names the selection fixed are named by their
// digests, of each version, withdrawn too, and so is an adaptive version of a
// module whose current version is fixed; an adaptive version of a module
// whose current version is adaptive, and another module, are not.
func TestTheDigestsOfTheModulesOnTheSheet(t *testing.T) {
	t.Parallel()

	first := packagestest.OwnEdited(t, "choices", "1.0.0", packagestest.Then(packagestest.As("example/board", "[adult]"), packagestest.Fixed))
	second := packagestest.OwnEdited(t, "choices", "1.1.0", packagestest.Then(packagestest.As("example/board", "[adult]"), packagestest.Fixed))
	adaptive := packagestest.OwnEdited(t, "choices", "1.2.0", packagestest.As("example/board", "[adult]"))
	before := packagestest.OwnEdited(t, "choices", "1.0.0", packagestest.As("example/now-fixed", "[adult]"))
	now := packagestest.OwnEdited(t, "choices", "2.0.0", packagestest.Then(packagestest.As("example/now-fixed", "[adult]"), packagestest.Fixed))
	other := packagestest.Built(t, "smallest")
	set := packagestest.Set(t,
		packagestest.Entry{Pkg: first, Release: "v0.1.0"},
		packagestest.Entry{Pkg: second, Release: "v0.2.0", Withdrawn: "wrong_key"},
		packagestest.Entry{Pkg: adaptive, Release: "v0.3.0"},
		packagestest.Entry{Pkg: before, Release: "v0.1.0"},
		packagestest.Entry{Pkg: now, Release: "v0.3.0"},
		packagestest.Entry{Pkg: other, Release: "v0.1.0"},
	)
	want := slices.Sorted(slices.Values([]string{string(first.Digest), string(second.Digest), string(before.Digest), string(now.Digest)}))
	if got := set.SheetDigests(); !slices.Equal(got, want) {
		t.Errorf("SheetDigests = %v, want %v", got, want)
	}
}

// The page of a module on the sheet holds its tasks for the learner by their
// IDs: a template and a task of another age category are left out, and one
// stopped at whatever version.
func TestTheTasksOfAPageOnTheSheet(t *testing.T) {
	t.Parallel()

	pkg := packagestest.Own(t, "choices")
	adult := packages.SheetTasks(pkg, "adult", stops.Set{})
	var want []string
	for _, id := range slices.Sorted(maps.Keys(pkg.View.Tasks)) {
		if len(pkg.View.Instances[id]) == 0 && packages.Suits(pkg, pkg.View.Tasks[id], "adult") {
			want = append(want, string(id))
		}
	}
	got := make([]string, len(adult))
	for i, id := range adult {
		got[i] = string(id)
	}
	if len(want) == 0 || len(want) > packages.MaxSheetTasks || !slices.Equal(got, want) {
		t.Errorf("SheetTasks = %v, want %v", got, want)
	}
	left := packages.SheetTasks(pkg, "adult", stops.Withdrawn{}.With([]store.StoppedTask{
		{Number: 1, ModuleID: string(pkg.View.Manifest.ID), ModuleVersion: "0.0.1", TaskID: want[0], Reason: "answer_leak"},
		{Number: 2, ModuleID: "example/other", ModuleVersion: "0.0.1", TaskID: want[1], Reason: "answer_leak"}}))
	if len(left) != len(want)-1 || string(left[0]) != want[1] {
		t.Errorf("SheetTasks with %s stopped = %v, want the others", want[0], left)
	}
	if len(pkg.View.Instances) == 0 {
		t.Error("the package has no template, which the page leaves out")
	}
	for id, task := range pkg.View.Tasks {
		if len(task.AgeCategories) == 0 && !packages.Suits(pkg, task, pkg.View.Manifest.Audience.AgeCategories[0]) {
			t.Errorf("task %s with no categories of its own does not suit the module's audience", id)
		}
	}
}
