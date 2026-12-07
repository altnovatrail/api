package learning

import (
	"reflect"
	"testing"

	"github.com/altnovatrail/tutor"

	"github.com/altnovatrail/api/internal/admission"
	"github.com/altnovatrail/api/internal/config"
)

// The gate writes the letter through tutor, which refuses a request with no
// skill before any call.
func TestTheGateTutorWritesTheLetter(t *testing.T) {
	t.Parallel()

	g, _, err := admission.Load(config.Admission{Rung: config.RungFull})
	if err != nil {
		t.Fatal(err)
	}
	got := gateTutor{g}.WriteLetter(t.Context(), tutor.LetterRequest{Language: "en", Style: "an adult"}, "")
	if got.Outcome.Kind != tutor.Failed || len(got.Outcome.Usage) != 0 {
		t.Errorf("a letter of no skill = %+v, want a failure with no call", got)
	}
}

// An area the request gives no words of is named nowhere in it: a skill of it
// has no area and a goal item of it goes, and the codes given are the known.
func TestAnAreaWithNoWordsIsNamedNowhere(t *testing.T) {
	t.Parallel()

	r := tutor.LetterRequest{
		Areas:  []tutor.LetterArea{{Code: "numbers", Words: "Numbers and counting"}},
		Skills: []tutor.LetterSkill{{ID: "a", Area: "numbers"}, {ID: "b", Area: "stars"}},
		Goal:   []tutor.LetterGoal{{Area: "stars"}, {Skill: "a"}, {Area: "numbers"}},
	}
	known := knownAreas(&r)
	if !reflect.DeepEqual(known, map[string]bool{"numbers": true}) || r.Skills[0].Area != "numbers" || r.Skills[1].Area != "" ||
		!reflect.DeepEqual(r.Goal, []tutor.LetterGoal{{Skill: "a"}, {Area: "numbers"}}) {
		t.Errorf("the request = %+v, known %v", r, known)
	}
}
