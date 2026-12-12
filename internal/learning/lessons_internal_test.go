package learning

import (
	"testing"

	"github.com/altnovatrail/spec/types/formatv0"
)

// A lesson stands at the least of the tiers of its skills, whatever their order,
// and at 0 when the tiers hold none of them.
func TestALessonStandsAtTheLeastTierOfItsSkills(t *testing.T) {
	t.Parallel()

	tiers := formatv0.SkillTiers{"comparing": 1, "adding": 2, "times": 3}
	for _, c := range []struct {
		skills []formatv0.SkillID
		want   int32
	}{
		{[]formatv0.SkillID{"times", "adding"}, 2},
		{[]formatv0.SkillID{"adding", "comparing", "times"}, 1},
		{[]formatv0.SkillID{"times"}, 3},
		{[]formatv0.SkillID{"unknown", "times"}, 3},
		{[]formatv0.SkillID{"unknown"}, 0},
		{nil, 0},
	} {
		if got := lessonTier(tiers, c.skills); got != c.want {
			t.Errorf("lessonTier(%v) = %d, want %d", c.skills, got, c.want)
		}
	}
}
