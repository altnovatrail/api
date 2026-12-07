package learning

import (
	"maps"
	"slices"
	"testing"
	"testing/fstest"
	"time"

	"connectrpc.com/connect/v2"
	v1 "github.com/altnovatrail/spec/contracts/novatrail/api/v1"
	"github.com/altnovatrail/spec/types/formatv0"

	"github.com/altnovatrail/api/internal/store"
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

// A goal's month ends at the same moment of the same day of the next month in
// UTC, or of that month's last day when it has no such day, a December's in
// January of the next year; a moment of another zone is that moment in UTC.
func TestTheMonthOfAGoalEndsOnTheSameDayOfTheNextMonth(t *testing.T) {
	t.Parallel()

	moscow := time.FixedZone("MSK", 3*60*60)
	for _, c := range []struct{ at, want time.Time }{
		{time.Date(2026, 12, 3, 9, 15, 30, 0, time.UTC), time.Date(2027, 1, 3, 9, 15, 30, 0, time.UTC)},
		{time.Date(2026, 12, 31, 23, 59, 59, 0, time.UTC), time.Date(2027, 1, 31, 23, 59, 59, 0, time.UTC)},
		{time.Date(2027, 1, 31, 8, 0, 0, 0, time.UTC), time.Date(2027, 2, 28, 8, 0, 0, 0, time.UTC)},
		{time.Date(2028, 1, 31, 8, 0, 0, 0, time.UTC), time.Date(2028, 2, 29, 8, 0, 0, 0, time.UTC)},
		{time.Date(2028, 2, 29, 8, 0, 0, 0, time.UTC), time.Date(2028, 3, 29, 8, 0, 0, 0, time.UTC)},
		{time.Date(2027, 3, 31, 0, 0, 0, 0, time.UTC), time.Date(2027, 4, 30, 0, 0, 0, 0, time.UTC)},
		{time.Date(2027, 2, 1, 1, 0, 0, 0, moscow), time.Date(2027, 2, 28, 22, 0, 0, 0, time.UTC)},
	} {
		if got := monthAfter(c.at); !got.Equal(c.want) || got.Location() != time.UTC {
			t.Errorf("monthAfter(%v) = %v, want %v", c.at, got, c.want)
		}
	}
}

// A goal is one area of the closed list, or none; more than one item, an item
// of a skill or of neither, and a code off the list are invalid_argument.
func TestAGoalIsOneAreaOfTheList(t *testing.T) {
	t.Parallel()

	area := func(code string) *v1.GoalItem { return &v1.GoalItem{Item: &v1.GoalItem_Area{Area: code}} }
	if got, err := goalArea(nil); got != "" || err != nil {
		t.Errorf("no item = %q, %v; want none", got, err)
	}
	if got, err := goalArea([]*v1.GoalItem{area("logic")}); got != "logic" || err != nil {
		t.Errorf("an area = %q, %v; want logic", got, err)
	}
	for name, items := range map[string][]*v1.GoalItem{
		"two areas":         {area("logic"), area("numbers")},
		"a skill":           {{Item: &v1.GoalItem_Skill{Skill: "example/choices/skill/adding"}}},
		"neither":           {{}},
		"a code off it":     {area("algorithms")},
		"an empty code":     {area("")},
		"a code in capital": {area("Logic")},
	} {
		if _, err := goalArea(items); connect.CodeOf(err) != connect.CodeInvalidArgument {
			t.Errorf("%s = %v, want invalid_argument", name, err)
		}
	}
}

// A goal is reached by its result at a level of 80 or more on 20 tasks or
// more, which comes before nothing left of its area, and the level over the
// modules is their mean weighed by their tasks, rounded half up.
func TestAGoalIsReachedAtEightyOnTwentyTasks(t *testing.T) {
	t.Parallel()

	for _, c := range []struct {
		level int32
		tasks int
		want  bool
	}{{80, 20, true}, {100, 41, true}, {79, 20, false}, {80, 19, false}, {0, 0, false}} {
		if got := reachedBy(c.level, c.tasks); got != c.want {
			t.Errorf("reachedBy(%d, %d) = %v, want %v", c.level, c.tasks, got, c.want)
		}
	}
	// Past its month a goal ends by its level first, and only then by nothing left
	// of its area: both at once is reached, and nothing left below the level is no
	// success.
	for _, c := range []struct {
		level  int32
		tasks  int
		left   bool
		reason string
	}{
		{80, 20, true, store.GoalReached},
		{80, 20, false, store.GoalReached},
		{100, 19, false, store.GoalNothingLeft},
		{79, 40, false, store.GoalNothingLeft},
		{0, 0, false, store.GoalNothingLeft},
		{79, 40, true, ""},
		{0, 0, true, ""},
	} {
		if got, ended := resultOf(c.level, c.tasks, c.left); got != c.reason || ended != (c.reason != "") {
			t.Errorf("resultOf(%d, %d, %v) = %q, %v; want %q", c.level, c.tasks, c.left, got, ended, c.reason)
		}
	}
	for _, c := range []struct {
		sum, weight int64
		want        int32
	}{
		{0, 0, 0},
		{80 * 20, 20, 80},
		{79*3 + 80*1, 4, 79},  // 79.25
		{79*1 + 80*1, 2, 80},  // 79.5, half up
		{79*3 + 80*2, 5, 79},  // 79.4
		{100*1 + 60*3, 4, 70}, // 70
	} {
		if got := meanLevel(c.sum, c.weight); got != c.want {
			t.Errorf("meanLevel(%d, %d) = %d, want %d", c.sum, c.weight, got, c.want)
		}
	}
}
