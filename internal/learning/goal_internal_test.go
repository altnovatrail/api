package learning

import (
	"maps"
	"slices"
	"testing"
	"testing/fstest"

	"github.com/altnovatrail/spec/types/formatv0"
)

// The closed list of areas is the codes of areas.yaml of the module format at
// the tag api pins, which are the values of its schema's enum.
func TestTheAreasAreTheFormats(t *testing.T) {
	t.Parallel()

	got, err := areas()
	if err != nil {
		t.Fatal(err)
	}
	want := []formatv0.Area{formatv0.AreaCreativity, formatv0.AreaLanguage, formatv0.AreaLogic, formatv0.AreaNumbers,
		formatv0.AreaScience, formatv0.AreaSpace, formatv0.AreaStrategy}
	if list := slices.Sorted(maps.Keys(got)); !slices.Equal(list, want) {
		t.Errorf("the areas = %v, want %v", list, want)
	}
	for name, fsys := range map[string]fstest.MapFS{
		"no file":  {},
		"not YAML": {"areas.yaml": {Data: []byte("areas: [")}},
		"no list":  {"areas.yaml": {Data: []byte("areas: 3\n")}},
	} {
		if _, err := readAreas(fsys); err == nil {
			t.Errorf("%s: read", name)
		}
	}
}

// A full skill ID is `<publisher>/<name>/skill/<ID>`, none of its parts empty,
// and its ID may hold slashes.
func TestAFullSkillIDHasItsFourParts(t *testing.T) {
	t.Parallel()

	for id, want := range map[string]string{
		"example/choices/skill/adding": "example/choices adding",
		"a/skill/skill/b/c":            "a/skill b/c",
	} {
		module, local, ok := fullSkill(id)
		if got := string(module) + " " + string(local); !ok || got != want {
			t.Errorf("fullSkill(%q) = %q, %v; want %q", id, got, ok, want)
		}
	}
	for _, id := range []string{"", "adding", "a/b/skill", "a/b/skill/", "a/b/task/c", "/b/skill/c", "a//skill/c"} {
		if _, _, ok := fullSkill(id); ok {
			t.Errorf("fullSkill(%q) took it", id)
		}
	}
}
