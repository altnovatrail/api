package learning

import (
	"context"
	"slices"
	"strings"

	"github.com/altnovatrail/module-kit/leak"
	"github.com/altnovatrail/module-kit/openview"
	"github.com/altnovatrail/module-kit/verdict"
	v1 "github.com/altnovatrail/spec/contracts/novatrail/api/v1"
	paperv1 "github.com/altnovatrail/spec/contracts/novatrail/paper/v1"
	"github.com/altnovatrail/spec/types/formatv0"
	"github.com/altnovatrail/tutor"
	"github.com/altnovatrail/tutor/words"
	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/proto"

	"github.com/altnovatrail/api/internal/logging"
	"github.com/altnovatrail/api/internal/packages"
	"github.com/altnovatrail/api/internal/store"
)

// lastRung is the hint ladder's last rung: from the fourth wrong answer on, no
// rung is new, and the ladder speaks as its third.
const lastRung = 3

// rungOf is the rung of the attempt row: each wrong answer and each rung "More
// hint" raised raises it by one, up to lastRung; none before the first wrong
// answer, before which no rung is raised. On a task from paper it never goes
// back when a later Check gives a shorter ladder: its words are that ladder's
// rung at it, its last when it has fewer (ladderRung).
func rungOf(row store.Attempt) int { return min(row.WrongAnswers+row.RungsRaised, lastRung) }

// ladderLast is the last rung of the ladder of the Check c of a task from
// paper, which "More hint" raises no further: its length, or lastRung when it
// gave none, whose rungs are then the platform's fallback texts.
func ladderLast(c *paperv1.Check) int {
	if n := len(c.GetHints()); n > 0 {
		return min(n, lastRung)
	}
	return lastRung
}

// lastRungOf is the last rung of the ladder of the attempt row, which its
// answers name to app: lastRung, or on a task from paper that of the ladder its
// latest Check gave (ladderLast).
func lastRungOf(row store.Attempt) (int32, error) {
	if !row.Paper {
		return lastRung, nil
	}
	check, err := keptCheck(row)
	return int32(ladderLast(check)), err
}

// noNewRung says whether the last wrong answer of the attempt row raised no
// rung: the rung before it, of the wrong answers before and the rungs raised,
// was lastRung already. Its words are given all the same while the attempt has
// not given that rung's.
func noNewRung(row store.Attempt) bool {
	return row.WrongAnswers > 0 && row.WrongAnswers-1+row.RungsRaised >= lastRung
}

// slotWrong is the count of wrong answers of the submission whose answer slot
// the rung of the attempt row speaks of: the wrong answer that gave the rung,
// or that gave the rung before a rung "More hint" raised, which keeps its
// slot. No rung is raised past the last, so the wrong answers that reached it
// are the rung less the rungs raised.
func slotWrong(row store.Attempt, rung int) int { return max(rung-row.RungsRaised, 1) }

// spot is the answer slot a rung speaks of: the first "not_yet" in order in the
// submission that gave the rung — items by place, slots by order in an item —
// with the slot and the trap value its value matched, if any. It is not kept:
// the verdicts of the submission give it again. An item below 0 is no slot
// found, which a rung of a submission this code wrote always has: the rung then
// speaks as its template, and the open attempt stays readable.
type spot struct {
	item int
	slot verdict.AnswerSlot
	trap *formatv0.TrapValue
}

// spotOf is the answer slot rung speaks of on the attempt h, in the text
// language of the request: of the first submission whose wrong answers reached
// the rung's (slotWrong), the first slot "not_yet", whose trap is found again by
// module-kit's verdict of the value it holds, in that language.
func spotOf(ctx context.Context, tx pgx.Tx, profileID string, h held, rung int) (spot, error) {
	return spotOfWrong(ctx, tx, profileID, h, slotWrong(h.row, rung))
}

// spotOfWrong is the answer slot the wrong answer of the attempt h with the
// count wrong was given in, as spotOf finds the rung's.
func spotOfWrong(ctx context.Context, tx pgx.Tx, profileID string, h held, wrong int) (spot, error) {
	answers, err := store.Answers(ctx, tx, profileID, h.row.ID)
	if err != nil {
		return spot{}, err
	}
	for _, written := range answers {
		answer := &v1.SubmitWorkResponse{}
		if err := proto.Unmarshal(written.Answer, answer); err != nil {
			return spot{}, err
		}
		if answer.GetWrongAnswers() != int32(wrong) {
			continue
		}
		for _, item := range answer.GetItems() {
			for _, s := range item.GetAnswerSlots() {
				if s.GetVerdict() != string(verdict.NotYet) {
					continue
				}
				if s.Value != nil {
					value := h.said(int(s.GetAnswerSlot().GetItem())-1, int(s.GetAnswerSlot().GetSlot())-1, s.GetValue())
					s.Value = &value
				}
				at, err := spotAt(ctx, h.spoken.Language, h.in, s)
				if err != nil || at.trap != nil || s.Value == nil {
					return at, err
				}
				return h.trapElsewhere(ctx, at, s)
			}
		}
	}
	return noSpot, nil
}

// trapElsewhere is at, the slot of s matching no trap value in the attempt's
// text language, with the trap value its value matches in another language of
// the package, taken at its place in the text language: a value AI read keeps
// the units and the decimal mark of the language the learner read the task in,
// which api does not keep with it.
func (h held) trapElsewhere(ctx context.Context, at spot, s *v1.AnswerSlotVerdict) (spot, error) {
	if at.item < 0 {
		return at, nil
	}
	for _, language := range packages.Languages(h.pkg) {
		if language == h.spoken.Language {
			continue
		}
		spoken, err := packages.In(h.pkg, string(language))
		if err != nil {
			return at, err
		}
		task, err := instanceAgain(spoken.View, formatv0.TaskID(h.row.TaskID), h.row.Instance)
		if err != nil {
			return at, err
		}
		other, err := spotAt(ctx, language, task, s)
		if err != nil {
			return at, err
		}
		if other.trap == nil {
			continue
		}
		values := at.slot.Check.TrapValues
		for k, t := range other.slot.Check.TrapValues {
			if t.Value == other.trap.Value && t.Trap == other.trap.Trap && k < len(values) {
				trap := values[k]
				at.trap = &trap
				return at, nil
			}
		}
	}
	return at, nil
}

// noSpot is no answer slot found.
var noSpot = spot{item: -1}

// spotAt is the answer slot of the task, in language, where s stands, with the
// trap value of the value read in it.
func spotAt(ctx context.Context, language formatv0.LanguageTag, task formatv0.Task, s *v1.AnswerSlotVerdict) (spot, error) {
	i, j := int(s.GetAnswerSlot().GetItem())-1, int(s.GetAnswerSlot().GetSlot())-1
	if i < 0 || i >= len(task.Items) || j < 0 || j >= len(verdict.AnswerSlots(task.Items[i])) {
		return noSpot, nil
	}
	slot := verdict.AnswerSlotsIn(task.Items[i], language)[j]
	v, err := verdict.OfSlot(ctx, slot, s.Value)
	return spot{item: i, slot: slot, trap: v.Trap}, err
}

// fallback is the rung's fallback text on the answer slot at, by the chain of
// the format: at rungs 1 and 2, the text of the trap value the wrong value
// matched, then the advice of its trap, then the module's template of the rung;
// at rung 3, the simpler case of the slot's item behind its lead-in, then what
// rung 2 gives. spoken is the package's view in the language of task, whose
// traps and templates the chain reads.
func fallback(spoken packages.Spoken, task formatv0.Task, rung int, at spot) string {
	view := spoken.View
	if rung == lastRung {
		if c := simplerCase(task, at); c != nil {
			return ledIn(spoken.Language, string(*c))
		}
		rung = 2
	}
	if t := at.trap; t != nil {
		if t.Text != nil {
			return string(*t.Text)
		}
		if traps := view.Traps; traps != nil {
			if trap, ok := traps.Traps[t.Trap]; ok {
				return string(trap.TrapAdvice)
			}
		}
	}
	if templates := view.Manifest.RungTemplates; len(templates) >= rung {
		return string(templates[rung-1])
	}
	// A module with an item with a verdict has its templates (manifest.rung-templates).
	return ""
}

// leadIns are the platform's words before a simpler case, by the first subtag of
// the text language: without them a case about the task's own things with other
// numbers reads as a wrong description of its picture.
var leadIns = map[string]string{
	"en": "First try a similar, easier task:",
	"ru": "Сначала попробуй похожую задачу попроще:",
}

// ledIn is simpler, a simpler case in language, behind its lead-in, in one text
// that app shows and voices whole; alone in a language with no lead-in, since
// one voice reads the text in one language.
func ledIn(language formatv0.LanguageTag, simpler string) string {
	if lead, ok := leadIns[baseLanguage(string(language))]; ok {
		return lead + " " + simpler
	}
	return simpler
}

func simplerCase(task formatv0.Task, at spot) *formatv0.Text {
	if at.item < 0 {
		return nil
	}
	return task.Items[at.item].SimplerCase
}

// form is what words break of the form tutor's words set for them, as
// words.Hint does for a hint and words.Correct for the words after a correct
// answer: nil when they keep it.
type form func(text, language, statement string) []words.Breach

// turnedDown is the check that turns the tutor's words down, in a word of
// logging.WordsChecks, or none when they may reach the learner: empty words;
// the leak check of module-kit, which finds a key or a leak phrase of the task
// in them, on the instance the attempt got and in language, where 1,5 may be
// one number: tutor writes the comma into its words, and read with the point
// alone they would give the key 1.5 away — or cannot be made for the task,
// and then no words pass; or their form, by tutor's words, in language, the
// text language task is in, by its leak phrases and keys and by the letters and
// the limit of words of that language. A hint turned down gives way to the
// fallback text, and the words after a correct answer to none.
func turnedDown(language formatv0.LanguageTag, task formatv0.Task, text string, of form) string {
	if strings.TrimSpace(text) == "" {
		return logging.WordsCheckEmpty
	}
	search, err := leak.ForIn(task, language)
	if err != nil || len(search.In(text)) > 0 {
		return logging.WordsCheckLeak
	}
	if len(of(text, string(language), statementOf(task))) > 0 {
		return logging.WordsCheckForm
	}
	return ""
}

// statementOf is the words of the task's statement, whose Latin letters may
// stand in a hint in another script.
func statementOf(task formatv0.Task) string {
	var parts []string
	for _, p := range task.Statement {
		if p.Text != nil {
			parts = append(parts, string(*p.Text))
		}
		if p.Alt != nil {
			parts = append(parts, *p.Alt)
		}
	}
	return strings.Join(parts, "\n")
}

// styles is what of the presentation style changes the tutor's words, by the
// learner's age category: the profile holds nothing else that goes to AI.
var styles = map[formatv0.AgeCategory]string{
	formatv0.AgeCategoryUnder13:         "a child in primary school; use short, simple, everyday words",
	formatv0.AgeCategoryFrom13ToConsent: "a teenager; use plain words",
	formatv0.AgeCategoryFromConsentTo18: "a teenager; use plain words",
	formatv0.AgeCategoryAdult:           "an adult",
}

// wordsAsked is the call of words of rung on the answer slot at of the attempt
// h, by the route, with the crop when the work went, and the tutor's questions
// asked so far, all in the text language of the request, whose tag the words
// are asked in: the task's key of the slot and its solution, which the model
// sees here alone, its traps that AI may name with the one the program found,
// and its techniques.
func wordsAsked(h held, route tutor.Route, rung int, at spot, crop []byte, asked []string) (tutor.WordsRequest, error) {
	view, err := openview.Task(h.in)
	if err != nil {
		return tutor.WordsRequest{}, err
	}
	w := tutor.WordsRequest{Route: route, Task: &view, Crop: crop, Rung: rung, Asked: asked,
		Language: string(h.spoken.Language), Style: styles[formatv0.AgeCategory(route.Category)]}
	if at.slot.Check.Key != nil {
		w.Key = *at.slot.Check.Key
	}
	w.Solution, w.Techniques = solutionOf(h.in), techniqueTitles(h.spoken.View, h.in)
	ids := slices.Clone(h.in.Traps)
	if at.trap != nil && !slices.Contains(ids, at.trap.Trap) {
		ids = append(ids, at.trap.Trap)
	}
	for _, id := range ids {
		if catalog := h.spoken.View.Traps; catalog != nil {
			if trap, ok := catalog.Traps[id]; ok {
				w.Traps = append(w.Traps, tutor.Trap{ID: string(id), Description: string(trap.Description)})
				if at.trap != nil && id == at.trap.Trap {
					// The trap found goes as one of those the model reads described.
					w.Found = string(id)
				}
			}
		}
	}
	return w, nil
}

func solutionOf(task formatv0.Task) []string {
	var out []string
	for _, p := range task.Solution {
		if p.Text != nil {
			out = append(out, string(*p.Text))
		}
	}
	return out
}

// techniqueTitles is the titles of the task's techniques in view, the
// package's view in the language of task.
func techniqueTitles(view formatv0.CanonicalView, task formatv0.Task) []string {
	var out []string
	for _, id := range task.Techniques {
		if catalog := view.Techniques; catalog != nil {
			if t, ok := catalog.Techniques[id]; ok {
				out = append(out, string(t.Title))
			}
		}
	}
	return out
}

// keysOf is the keys of the task's answer slots that have one, in their order,
// as one text: a correct answer is right in all of them. Of a choice the key is
// the option that is right; a predicate has none.
func keysOf(task formatv0.Task) string {
	var keys []string
	for _, item := range task.Items {
		for _, slot := range verdict.AnswerSlots(item) {
			if slot.Check.Key != nil {
				keys = append(keys, *slot.Check.Key)
			}
		}
	}
	return strings.Join(keys, "; ")
}

// correctAsked is the call of the words after a correct answer on the task, in
// the text language of spoken, the view of its package in that language, by the
// route, with the crop when the work went: the keys of the task and its
// solution, which the model sees here alone, its techniques, and that language,
// with the style of the learner's category.
func correctAsked(spoken packages.Spoken, task formatv0.Task, route tutor.Route, crop []byte) (tutor.CorrectRequest, error) {
	view, err := openview.Task(task)
	if err != nil {
		return tutor.CorrectRequest{}, err
	}
	return tutor.CorrectRequest{Route: route, Task: &view, Crop: crop, Key: keysOf(task), Solution: solutionOf(task),
		Techniques: techniqueTitles(spoken.View, task), Language: string(spoken.Language),
		Style: styles[formatv0.AgeCategory(route.Category)]}, nil
}
