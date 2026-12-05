package learning

import (
	"cmp"
	"strings"
)

// hardAnswers is the fewest answers of a skill the rule of the hardest skill
// takes it at.
const hardAnswers = 3

// triedSkill is a skill's answered tasks as the rule of the hardest skill counts
// them: how many, how many of them were right at the first try, and how many
// times their attempts found a trap of the skill.
type triedSkill struct {
	id                       string
	answered, firstTry, seen int
}

// missed is how many of the skill's answers were not right at the first try.
func (t triedSkill) missed() int { return t.answered - t.firstTry }

// hardestOf is the skill where it is hard, the one rule of the portrait's
// letter and the profile of abilities: of the skills with at least hardAnswers
// answers, the one with the most answers not right at the first try, once they
// are more than half of its answers; of two with as many, the one whose traps
// were found more often, then the first by ID. The order of skills does not
// matter. False when no skill holds.
func hardestOf(skills []triedSkill) (triedSkill, bool) {
	var best triedSkill
	found := false
	for _, sk := range skills {
		if sk.answered < hardAnswers || 2*sk.missed() <= sk.answered {
			continue
		}
		if !found || cmp.Or(cmp.Compare(sk.missed(), best.missed()), cmp.Compare(sk.seen, best.seen),
			strings.Compare(best.id, sk.id)) > 0 {
			best, found = sk, true
		}
	}
	return best, found
}
