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

// The skill where it is hard: of those with three answers or more, more than
// half not right at the first try, the one with the most such; of two with as
// many, the one whose traps were seen more, every trap counted, then by ID.
func TestTheHardSkillIsTheMostMissed(t *testing.T) {
	t.Parallel()

	skill := func(id string, answered, firstTry, seen int) *letterSkill {
		return &letterSkill{id: id, seen: seen, counted: tutor.LetterSkill{Answered: answered, FirstTry: firstTry,
			Traps: []tutor.LetterTrap{{Seen: min(seen, 1)}}}}
	}
	for name, tc := range map[string]struct {
		skills []*letterSkill
		want   string
	}{
		"none answered enough":      {[]*letterSkill{skill("a", 2, 0, 0)}, ""},
		"half missed is not hard":   {[]*letterSkill{skill("a", 4, 2, 0)}, ""},
		"the most missed":           {[]*letterSkill{skill("a", 3, 0, 0), skill("b", 6, 2, 0)}, "b"},
		"as many: the traps seen":   {[]*letterSkill{skill("a", 4, 0, 5), skill("b", 4, 0, 4)}, "a"},
		"as many, as seen: by ID":   {[]*letterSkill{skill("b", 4, 0, 1), skill("a", 4, 0, 1)}, "a"},
		"traps beyond the letter's": {[]*letterSkill{skill("b", 4, 0, 4), skill("a", 4, 0, 5)}, "a"},
	} {
		if got := hardest(tc.skills); got != tc.want {
			t.Errorf("%s: hardest = %q, want %q", name, got, tc.want)
		}
	}
}
