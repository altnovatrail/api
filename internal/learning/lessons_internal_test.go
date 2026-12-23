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

// A lesson by stages counts the stages its learner sees, each where it first
// comes, its tasks as the one stage of practice, and a run goes on at the stage
// of the segment after the last that ended; a lesson that goes by its segments
// has none.
func TestTheStagesOfALesson(t *testing.T) {
	t.Parallel()

	task := func(id formatv0.TaskID) formatv0.Segment { return formatv0.Segment{Task: &id} }
	walk := func(stages ...formatv0.WalkthroughStepStage) formatv0.Segment {
		var steps []formatv0.WalkthroughStep
		for _, stage := range stages {
			steps = append(steps, formatv0.WalkthroughStep{Stage: stage})
		}
		return formatv0.Segment{Interactive: &formatv0.Interactive{Walkthrough: formatv0.Walkthrough{Steps: steps}}}
	}
	told := formatv0.Segment{Explanation: []formatv0.ExplanationPart{{}}}
	begin, end := walk("riddle", "key", "key", "fork"), walk("recognize", "box", "box")
	for _, c := range []struct {
		name     string
		segments []formatv0.Segment
		ended    []int
		count    int
		stage    int
	}{
		{"begun", []formatv0.Segment{begin, task("a"), task("b"), end}, nil, 6, 1},
		{"in practice", []formatv0.Segment{begin, task("a"), task("b"), end}, []int{2}, 6, 4},
		{"past practice", []formatv0.Segment{begin, task("a"), task("b"), end}, []int{3, 2}, 6, 5},
		{"its last segment ended", []formatv0.Segment{begin, task("a")}, []int{2}, 4, 4},
		{"tasks alone", []formatv0.Segment{task("a"), task("b")}, []int{1}, 0, 0},
		{"an explanation", []formatv0.Segment{told, begin, task("a")}, []int{3}, 0, 0},
	} {
		s := stagesOf(formatv0.Lesson{Segments: c.segments})
		if got := s.after(c.ended); s.count != c.count || got != c.stage {
			t.Errorf("%s: stage %d of %d, want %d of %d", c.name, got, s.count, c.stage, c.count)
		}
	}
}
