package learning

import (
	"cmp"
	"context"
	"maps"
	"slices"
	"strings"
	"time"

	learnermodel "github.com/altnovatrail/learner-model"
	"github.com/altnovatrail/module-kit/modulepackage"
	v1 "github.com/altnovatrail/spec/contracts/novatrail/api/v1"
	"github.com/altnovatrail/spec/types/formatv0"
	"github.com/altnovatrail/tutor"
	"github.com/jackc/pgx/v5"

	"github.com/altnovatrail/api/internal/model"
	"github.com/altnovatrail/api/internal/store"
)

// The bounds of what the request of a letter offers the model: the skills it
// may name, the traps of a skill, and the books, tutor's bound.
const (
	letterSkills = 20
	letterTraps  = 3
	letterBooks  = 12
)

// letterSkill is a skill of the map as a letter counts it over the window: what
// the learner model reads of it now, its module's package, and the counts and
// traps of the window's answered attempts of its tasks.
type letterSkill struct {
	id      string
	pkg     *modulepackage.Package
	local   formatv0.SkillID
	read    learnermodel.SkillReadout
	counted tutor.LetterSkill
}

// letterRequestOf is the request of the portrait's letter of the profile, of
// the learner of category, from its portrait p at now, in language, on route:
// aggregates alone — the counts of the window and of the 28 days before it, the
// skills of the map it may name with their states, counts and traps, the skill
// where it is hard, the areas with their words, the goal for the tutor, and the
// books of the reading lists of the map's modules that serve them —, never the
// learner's work, the pseudonym or an identifier. The tasks of the window it
// rests on come beside it.
//
// The skills' tasks and traps, and the skill where it is hard, are counted as
// the profile of abilities counts an ability's, by countTasks and hardestOf,
// over the window's answers, with the skills the letter may name as one pool:
// so the letter and the tab Skills never part on what a task counts for.
func (s *Service) letterRequestOf(ctx context.Context, tx pgx.Tx, profileID string, category formatv0.AgeCategory, p portrait,
	now time.Time, language string, route tutor.Route) (tutor.LetterRequest, error) {
	r := tutor.LetterRequest{Route: route, Window: countsOf(p.answer.GetCurrent()), Language: language,
		Style: styles[category]}
	if prev := p.answer.GetPrevious(); prev != nil {
		c := countsOf(prev)
		r.Previous = &c
	}
	var window []store.Practice
	for _, a := range p.practice {
		if a.StartedAt.Before(p.win.start) || !a.StartedAt.Before(p.win.end) {
			continue
		}
		window = append(window, a)
	}
	if len(p.weeks.pkgs) == 0 {
		return r, nil
	}
	skills := map[string]*letterSkill{}
	current := p.weeks.reads[len(p.weeks.reads)-1]
	for _, sk := range mapSkills(p.weeks.pkgs, current) {
		pkg, local := skillOf(p.weeks.pkgs, sk.Skill)
		skills[sk.Skill] = &letterSkill{id: sk.Skill, pkg: pkg, local: local, read: sk}
	}
	tasks := newSkillTasks()
	s.countTasks(p.weeks.closed, window, p.weeks.graphs, func(skill string) *skillTasks {
		if skills[skill] == nil {
			return nil
		}
		return tasks
	}, nil)
	goal, held, err := store.GoalOf(ctx, tx, profileID)
	if err != nil {
		return tutor.LetterRequest{}, err
	}
	var before map[string]bool
	if p.then != nil {
		before = map[string]bool{}
		for _, id := range mastered(p.weeks.pkgs, *p.then) {
			before[id] = true
		}
	}
	var chosen []*letterSkill
	for _, sk := range skills {
		if tried := tasks.tried[sk.id]; tried != nil {
			sk.counted.Answered, sk.counted.FirstTry, sk.counted.Hinted = tried.answered, tried.firstTry, tried.hinted
		}
		if sk.counted.Answered == 0 && !(sk.read.Mastered && due(sk.read, now)) {
			continue
		}
		sk.counted.ID, sk.counted.State = sk.id, skillOfLetter(sk.read, now)
		sk.counted.MasteredInWindow = sk.read.Mastered && !before[sk.id]
		sk.counted.Title = string(viewIn(sk.pkg, language).SkillGraph.Skills[sk.local].Title)
		sk.counted.Area = string(sk.pkg.View.SkillAreas[sk.local])
		sk.counted.Traps = trapsOf(p.weeks.pkgs, tasks.traps[sk.id], language)
		chosen = append(chosen, sk)
	}
	if hard, ok := hardestOf(tasks.skills()); ok {
		r.Hard = hard.id
	}
	slices.SortFunc(chosen, func(a, b *letterSkill) int {
		return cmp.Or(compareTrue(a.id == r.Hard, b.id == r.Hard),
			cmp.Compare(b.counted.Answered, a.counted.Answered), strings.Compare(a.id, b.id))
	})
	chosen = chosen[:min(len(chosen), letterSkills)]
	inRequest := map[string]bool{}
	areaCodes := map[string]bool{}
	for _, sk := range chosen {
		r.Skills = append(r.Skills, sk.counted)
		inRequest[sk.id] = true
		if sk.counted.Area != "" {
			areaCodes[sk.counted.Area] = true
		}
	}
	// The goal in force, its area; one whose month is over the next reading of
	// it ends.
	if held && now.Before(goal.Until) {
		r.Goal = []tutor.LetterGoal{{Area: goal.Area}}
		areaCodes[goal.Area] = true
	}
	if r.Areas, err = letterAreas(areaCodes, language); err != nil {
		return tutor.LetterRequest{}, err
	}
	r.Books = bookCandidates(p.weeks.pkgs, inRequest, knownAreas(&r), r.Hard, language)
	return r, nil
}

// knownAreas keeps of r's skills and goal only the areas r gives with their
// words, and gives their codes: an area the format's list at api's spec does
// not hold — of a module of a newer format — has no words, so the request names
// it nowhere, as tutor asks.
func knownAreas(r *tutor.LetterRequest) map[string]bool {
	known := map[string]bool{}
	for _, a := range r.Areas {
		known[a.Code] = true
	}
	for i := range r.Skills {
		if !known[r.Skills[i].Area] {
			r.Skills[i].Area = ""
		}
	}
	r.Goal = slices.DeleteFunc(r.Goal, func(g tutor.LetterGoal) bool { return g.Area != "" && !known[g.Area] })
	return known
}

// countsOf is the indicators of a period as a letter takes them.
func countsOf(c *v1.IndicatorCounts) tutor.LetterCounts {
	return tutor.LetterCounts{Mastered: int(c.GetMastered()), DueForReview: int(c.GetDueForReview()),
		Answered: int(c.GetAnsweredAttempts()), FirstTry: int(c.GetFirstTryAttempts()), Hinted: int(c.GetHintedAttempts()),
		PracticeDays: int(c.GetPracticeDays()), PracticeMinutes: int(c.GetPracticeMinutes())}
}

// skillOf is the package of pkgs whose graph holds the skill of the full ID,
// and its local ID.
func skillOf(pkgs []*modulepackage.Package, id string) (*modulepackage.Package, formatv0.SkillID) {
	for _, pkg := range pkgs {
		if local, ok := strings.CutPrefix(id, string(pkg.View.Manifest.ID)+"/skill/"); ok {
			return pkg, formatv0.SkillID(local)
		}
	}
	return nil, ""
}

// skillOfLetter is the state of a skill of the map at now, as a letter names it:
// mastered, mastered with its review due, or practised and not mastered.
func skillOfLetter(sk learnermodel.SkillReadout, now time.Time) tutor.SkillState {
	switch {
	case sk.Mastered && due(sk, now):
		return tutor.SkillDue
	case sk.Mastered:
		return tutor.SkillMastered
	}
	return tutor.SkillLearning
}

// trapsOf is the traps of a skill seen in the window, by full ID with how many
// attempts found each, as a letter takes them: each described by the catalog
// of its module's current version, the most seen first, then by ID, at most
// letterTraps. A trap the current version does not describe is left out. Each
// is in the text language that language finds among its module's languages.
func trapsOf(pkgs []*modulepackage.Package, seen map[string]int, language string) []tutor.LetterTrap {
	ids := make([]string, 0, len(seen))
	for id := range seen {
		ids = append(ids, id)
	}
	slices.SortFunc(ids, func(a, b string) int { return cmp.Or(cmp.Compare(seen[b], seen[a]), strings.Compare(a, b)) })
	var out []tutor.LetterTrap
	for _, id := range ids {
		for _, pkg := range pkgs {
			local, ok := strings.CutPrefix(id, string(pkg.View.Manifest.ID)+"/trap/")
			if !ok || pkg.View.Traps == nil {
				continue
			}
			if t, known := viewIn(pkg, language).Traps.Traps[formatv0.TrapID(local)]; known && len(out) < letterTraps {
				out = append(out, tutor.LetterTrap{Description: string(t.Description), Advice: string(t.TrapAdvice), Seen: seen[id]})
			}
		}
	}
	return out
}

// compareTrue orders what is true first.
func compareTrue(a, b bool) int {
	switch {
	case a == b:
		return 0
	case a:
		return -1
	}
	return 1
}

// letterAreas is the areas of the codes with their words in the letter's
// language, else English, from the module format's closed list, by code.
func letterAreas(codes map[string]bool, language string) ([]tutor.LetterArea, error) {
	if len(codes) == 0 {
		return nil, nil
	}
	list, err := areas()
	if err != nil {
		return nil, err
	}
	var out []tutor.LetterArea
	for _, code := range slices.Sorted(maps.Keys(codes)) {
		titles, ok := list[formatv0.Area(code)]
		if !ok {
			continue
		}
		words := string(titles.En)
		if baseLanguage(language) == "ru" {
			words = string(titles.Ru)
		}
		out = append(out, tutor.LetterArea{Code: code, Words: words})
	}
	return out, nil
}

// bookCandidates is the books a letter may offer: of the reading lists of the
// map's modules pkgs, each book that serves a skill of skills or an area of
// areas, with what of them it serves; those that serve the skill hard first,
// then by the order of the modules and of each list, at most letterBooks. A
// book has no ID: its module, title and author name it, the same in every
// language; what it helps with is in the text language that language finds
// among its module's languages.
func bookCandidates(pkgs []*modulepackage.Package, skills, areas map[string]bool, hard, language string) []tutor.BookCandidate {
	var out []tutor.BookCandidate
	for _, pkg := range pkgs {
		if pkg.View.ReadingList == nil {
			continue
		}
		module := pkg.View.Manifest.ID
		for _, b := range viewIn(pkg, language).ReadingList.Books {
			c := tutor.BookCandidate{Module: string(module), Title: string(b.Title), Author: string(b.Author), Helps: string(b.Helps)}
			for _, local := range b.Skills {
				if id := model.SkillID(module, string(local)); skills[id] {
					c.Skills = append(c.Skills, id)
				}
			}
			for _, area := range b.Areas {
				if areas[string(area)] {
					c.Areas = append(c.Areas, string(area))
				}
			}
			if len(c.Skills)+len(c.Areas) > 0 {
				out = append(out, c)
			}
		}
	}
	slices.SortStableFunc(out, func(a, b tutor.BookCandidate) int {
		return compareTrue(hard != "" && slices.Contains(a.Skills, hard), hard != "" && slices.Contains(b.Skills, hard))
	})
	return out[:min(len(out), letterBooks)]
}

// baseLanguage is the first subtag of a language tag, in small letters.
func baseLanguage(tag string) string {
	base, _, _ := strings.Cut(strings.ReplaceAll(tag, "_", "-"), "-")
	return strings.ToLower(base)
}
