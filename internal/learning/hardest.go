package learning

import (
	"cmp"
	"strings"

	learnermodel "github.com/altnovatrail/learner-model"

	"github.com/altnovatrail/api/internal/store"
)

// hardAnswers is the fewest answers of a skill the rule of the hardest skill
// takes it at.
const hardAnswers = 3

// triedSkill is a skill's answered tasks as the rule of the hardest skill counts
// them: how many, how many of them were right at the first try and how many
// needed a hint, and how many times the tasks counted beside them found a trap
// of the skill.
type triedSkill struct {
	id                               string
	answered, firstTry, hinted, seen int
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

// skillTasks is the answered tasks of a pool of skills, the one count the
// hardest skill is taken from — an ability's skills for the profile of
// abilities, the skills a letter may name for the portrait's letter: each
// skill's tasks, by its full ID, and how many times the pool's tasks found each
// trap of the skill, by the trap's full ID.
type skillTasks struct {
	tried map[string]*triedSkill
	traps map[string]map[string]int
}

func newSkillTasks() *skillTasks {
	return &skillTasks{tried: map[string]*triedSkill{}, traps: map[string]map[string]int{}}
}

// take counts for the skill a task whose practice is p: a hint first, as the
// indicators count it.
func (c *skillTasks) take(skill string, p store.Practice) {
	tried := c.tried[skill]
	if tried == nil {
		tried = &triedSkill{id: skill}
		c.tried[skill] = tried
	}
	tried.answered++
	switch {
	case p.Hinted:
		tried.hinted++
	case p.FirstTry:
		tried.firstTry++
	}
}

// found counts for the skill the trap that a task of the pool found.
func (c *skillTasks) found(skill, trap string) {
	if c.traps[skill] == nil {
		c.traps[skill] = map[string]int{}
	}
	c.traps[skill][trap]++
}

// skills is each skill with a task, as hardestOf takes them: with how many
// times a trap of the skill was found, every trap counted. In no order.
func (c *skillTasks) skills() []triedSkill {
	out := make([]triedSkill, 0, len(c.tried))
	for _, tried := range c.tried {
		sk := *tried
		sk.seen = 0
		for _, n := range c.traps[sk.id] {
			sk.seen += n
		}
		out = append(out, sk)
	}
	return out
}

// countTasks counts the answered tasks of pools of skills from the closed
// attempts with their evidence, the evidence owed folded, and the practice,
// against the graphs of the current versions. An attempt counts when its
// practice counts for the answers, as the indicators count it, and then for
// each skill primary in one of its items — an item's own skills taking the
// place of the task's —, as the current version names the skills: a retired
// skill's evidence goes to those that replaced it. poolOf gives the pool a
// skill is counted in, nil for a skill counted nowhere; task, when given, is
// called once for each pool the attempt counts in. The traps the attempt found
// count for each skill of theirs whose pool the attempt counts in.
func (s *Service) countTasks(closed []store.ClosedAttempt, practice []store.Practice, graphs learnermodel.Graphs,
	poolOf func(skill string) *skillTasks, task func(pool *skillTasks, p store.Practice)) {
	answered := map[string]store.Practice{}
	for _, p := range practice {
		if p.Answered && s.model.Reads(p.PackageDigest, p.Journaled) {
			answered[p.ID] = p
		}
	}
	for _, a := range closed {
		p, ok := answered[a.ID]
		if !ok || a.Evidence == nil {
			continue
		}
		e, err := learnermodel.DecodeEvidence(a.Evidence)
		if err != nil {
			continue
		}
		counted := map[*skillTasks]bool{}
		for skill := range tallyOfEvidence(e, graphs) {
			pool := poolOf(skill)
			if pool == nil {
				continue
			}
			pool.take(skill, p)
			if !counted[pool] {
				counted[pool] = true
				if task != nil {
					task(pool, p)
				}
			}
		}
		for _, found := range e.Traps {
			for _, skill := range translated(graphs, found.Skills) {
				if pool := poolOf(skill); pool != nil && counted[pool] {
					pool.found(skill, found.ID)
				}
			}
		}
	}
}
