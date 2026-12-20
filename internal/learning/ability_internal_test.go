package learning

import (
	"slices"
	"testing"

	learnermodel "github.com/altnovatrail/learner-model"

	"github.com/altnovatrail/api/internal/packages/packagestest"
	"github.com/altnovatrail/api/internal/store"
)

// An ability's level is its skills' chances weighed by their evidence, as a
// level from 0 to 100 rounded half up.
func TestAnAbilityLevelIsTheWeighedMeanRoundedHalfUp(t *testing.T) {
	t.Parallel()

	var sum levelSum
	sum.add(learnermodel.SkillLevel{Chance: 0.2, Low: 0.1, High: 0.3}, 3)
	sum.add(learnermodel.SkillLevel{Chance: 0.6, Low: 0.5, High: 0.7}, 1)
	if level, low, high := sum.percents(); level != 30 || low != 20 || high != 40 {
		t.Errorf("the level = %d [%d, %d], want 30 [20, 40], weighed three to one", level, low, high)
	}
	for chance, want := range map[float64]int32{0: 0, 0.125: 13, 0.124: 12, 0.995: 100, 1: 100, 0.5: 50} {
		if got := percent(chance); got != want {
			t.Errorf("percent(%v) = %d, want %d", chance, got, want)
		}
	}
}

// The hardest skill has three answers or more, more than half of them missed:
// the most missed, then the traps found more often, then the first by ID,
// whatever the order of the skills.
func TestTheHardestSkillIsTheMostMissed(t *testing.T) {
	t.Parallel()

	for _, c := range []struct {
		name   string
		skills []triedSkill
		want   string
	}{
		{"none", nil, ""},
		{"too few answers", []triedSkill{{id: "a", answered: 2}}, ""},
		{"half missed", []triedSkill{{id: "a", answered: 4, firstTry: 2}}, ""},
		{"the most missed", []triedSkill{{id: "a", answered: 3}, {id: "b", answered: 6, firstTry: 2}}, "b"},
		{"then the traps", []triedSkill{{id: "a", answered: 3, seen: 1}, {id: "b", answered: 3, seen: 2}}, "b"},
		{"then the ID", []triedSkill{{id: "b", answered: 3}, {id: "a", answered: 3}}, "a"},
	} {
		got, ok := hardestOf(c.skills)
		if got.id != c.want || ok != (c.want != "") {
			t.Errorf("%s: the hardest = %q, %v; want %q", c.name, got.id, ok, c.want)
		}
	}
}

// The strongest skill has three answers or more and a level, and is not the
// hardest: the highest level, then more answers, then the first by ID,
// whatever the order of the skills.
func TestTheStrongestSkillIsTheHighestLevel(t *testing.T) {
	t.Parallel()

	levels := map[string]int32{"a": 70, "b": 70, "c": 90, "d": 80}
	levelOf := func(id string) (int32, bool) {
		level, ok := levels[id]
		return level, ok
	}
	for _, c := range []struct {
		name    string
		skills  []triedSkill
		hardest string
		want    string
		level   int32
	}{
		{"none", nil, "", "", 0},
		{"too few answers", []triedSkill{{id: "c", answered: 2}, {id: "a", answered: 3}}, "", "a", 70},
		{"no level", []triedSkill{{id: "x", answered: 9}}, "", "", 0},
		{"the highest level", []triedSkill{{id: "d", answered: 3}, {id: "c", answered: 3}}, "", "c", 90},
		{"never the hardest", []triedSkill{{id: "d", answered: 3}, {id: "c", answered: 3}}, "c", "d", 80},
		{"then more answers", []triedSkill{{id: "a", answered: 4}, {id: "b", answered: 5}}, "", "b", 70},
		{"then the ID", []triedSkill{{id: "b", answered: 4}, {id: "a", answered: 4}}, "", "a", 70},
	} {
		got, level, ok := strongest(c.skills, levelOf, c.hardest)
		if got != c.want || level != c.level || ok != (c.want != "") {
			t.Errorf("%s: the strongest = %q at %d, %v; want %q at %d", c.name, got, level, ok, c.want, c.level)
		}
	}
}

// The trap of the hardest skill is the one found most often, then the first by
// ID, described by the catalog of the current version: none when the catalog
// has it no more, even if another was found less often.
func TestTheTrapOfTheHardestIsByTheCurrentCatalog(t *testing.T) {
	t.Parallel()

	pkg := packagestest.Own(t, "choices")
	const skill = "example/choices/skill/adding"
	a := &ability{abilityKey: abilityKey{area: "numbers", module: "example/choices"}, pkg: pkg, traps: pkg.View.Traps, counted: newSkillTasks()}
	if got := a.trapOf(skill); got != nil {
		t.Errorf("the trap of a skill with none found = %v", got)
	}
	a.counted.traps[skill] = map[string]int{"example/choices/trap/first-seen": 2, "example/choices/trap/digits-joined": 2}
	if got := a.trapOf(skill); got.GetTrap() != "example/choices/trap/digits-joined" ||
		got.GetDescription() != "Wrote the two numbers side by side instead of adding them." {
		t.Errorf("the trap of two found as often = %v, want the first by ID with its description", got)
	}
	a.counted.traps[skill]["example/choices/trap/gone"] = 3
	if got := a.trapOf(skill); got != nil {
		t.Errorf("the trap the catalog no longer has = %v, want none", got)
	}
}

// A skill's tasks count a hint before the first try, and its traps every one
// found, whichever the trap; a skill with a trap and no task is no skill tried.
func TestTheTasksOfASkillCountAHintFirstAndEveryTrap(t *testing.T) {
	t.Parallel()

	c := newSkillTasks()
	c.take("a", store.Practice{Hinted: true, FirstTry: true})
	c.take("a", store.Practice{FirstTry: true})
	c.take("a", store.Practice{})
	for _, trap := range []string{"t1", "t2", "t2", "t3", "t4"} {
		c.found("a", trap)
	}
	c.found("b", "t1")
	want := []triedSkill{{id: "a", answered: 3, firstTry: 1, hinted: 1, seen: 5}}
	if got := c.skills(); !slices.Equal(got, want) {
		t.Errorf("the skills tried = %+v, want %+v", got, want)
	}
}
