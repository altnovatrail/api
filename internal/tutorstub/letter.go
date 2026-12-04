package tutorstub

import (
	"cmp"
	"context"
	"fmt"
	"slices"

	"github.com/altnovatrail/spec/types/formatv0"
	"github.com/altnovatrail/tutor"
)

// mostBooks is the most books a letter offers.
const mostBooks = 3

// Letter says whether the portrait's letter is admitted, where the table opens
// it to the learner on the route: the stub stands for the model that writes
// it, which the list may not hold yet, as the gate says (Gate.LetterOpen).
func (s *Stub) Letter(category formatv0.AgeCategory, ownKeyProvider string) bool {
	return s.gate.LetterOpen(category, ownKeyProvider)
}

// WriteLetter writes the stub's letter of r: three paragraphs of its own words
// in the language of r, English or Russian, with the names of the skills and
// areas of r among them — the skill with the most answers right at the first
// try in the first, the skill where it is hard, r.Hard, with its trap seen most
// in the second, and an area of r in the third, where r gives one —; the first
// three books of r, each with why; and r.Hard as the skill where it is hard.
// Its words name no sex and address no one. A request tutor's check refuses
// fails with no usage, as tutor's call does; past it an own key of an ending of
// the stub's, own being its value, is refused by it. The call spends the
// expected price of CallLetter.
func (s *Stub) WriteLetter(ctx context.Context, r tutor.LetterRequest, own string) tutor.LetterAnswer {
	if err := r.Check(); err != nil {
		return tutor.LetterAnswer{Outcome: tutor.Outcome{Kind: tutor.Failed, Err: fmt.Errorf("tutorstub: %w", err)}}
	}
	if o, refused := refusal(ctx, own); refused {
		return tutor.LetterAnswer{Outcome: o}
	}
	words := letterWords["en"]
	if w, ok := letterWords[base(r.Language)]; ok {
		words = w
	}
	text := func(t string) tutor.LetterPiece { return tutor.LetterPiece{Text: t} }
	skill := func(sk tutor.LetterSkill) tutor.LetterPiece { return tutor.LetterPiece{Text: sk.Title, Skill: sk.ID} }
	best := slices.MaxFunc(r.Skills, func(a, b tutor.LetterSkill) int {
		return cmp.Or(cmp.Compare(a.FirstTry, b.FirstTry), cmp.Compare(b.ID, a.ID))
	})
	first := []tutor.LetterPiece{text(fmt.Sprintf(words.counts, r.Window.Answered, r.Window.FirstTry)), skill(best), text(".")}
	second := []tutor.LetterPiece{text(words.even)}
	if i := slices.IndexFunc(r.Skills, func(sk tutor.LetterSkill) bool { return sk.ID == r.Hard }); r.Hard != "" && i >= 0 {
		hard := r.Skills[i]
		second = []tutor.LetterPiece{text(words.hard), skill(hard), text(".")}
		if len(hard.Traps) > 0 {
			second = append(second, text(fmt.Sprintf(words.trap, hard.Traps[0].Description)))
		}
	}
	third := []tutor.LetterPiece{text(words.advice)}
	if len(r.Areas) > 0 {
		third = []tutor.LetterPiece{text(words.inArea), {Text: r.Areas[0].Words, Area: r.Areas[0].Code}, text(".")}
	}
	answer := tutor.LetterAnswer{Paragraphs: [][]tutor.LetterPiece{first, second, third}, HardSkill: r.Hard,
		Outcome: tutor.Outcome{Kind: tutor.Answered, Usage: s.usage(tutor.CallLetter, r.Route, 1)}}
	for _, b := range r.Books[:min(len(r.Books), mostBooks)] {
		why := words.serves
		if r.Hard != "" && slices.Contains(b.Skills, r.Hard) {
			why = words.servesHard
		}
		answer.Books = append(answer.Books, tutor.LetterBook{Module: b.Module, Title: b.Title, Author: b.Author, Why: why})
	}
	return answer
}

// letterWords are the stub's words of a letter, by language: the counts before
// the skill of the most first tries, the words before the skill where it is
// hard and its trap, those when none is, the advice before an area and with
// none, and why a book is offered.
var letterWords = map[string]struct {
	counts, hard, trap, even, inArea, advice, serves, servesHard string
}{
	"en": {"In the last 28 days %d tasks were answered, %d of them right at the first try, most of all in ",
		"It was hardest in ", " The trap seen most: %s", "No skill stood out as hard this time.",
		"One piece of advice: a few tasks a day in ", "One piece of advice: a few tasks a day.",
		"It serves a skill or an area of this letter.", "It serves the skill where it is hard."},
	"ru": {"За последние 28 дней решено задач: %d, с первой попытки: %d, больше всего в навыке ",
		"Труднее всего было в навыке ", " Чаще всего встречалась ловушка: %s", "В этот раз ни один навык не выделился как трудный.",
		"Один совет: каждый день по нескольку задач в области ", "Один совет: каждый день по нескольку задач.",
		"Книга подходит к навыку или области этого письма.", "Книга подходит к навыку, где трудно."},
}
