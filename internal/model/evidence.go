package model

import (
	"context"
	"fmt"
	"maps"
	"slices"

	learnermodel "github.com/altnovatrail/learner-model"
	"github.com/altnovatrail/module-kit/modulepackage"
	"github.com/altnovatrail/module-kit/template"
	"github.com/altnovatrail/module-kit/verdict"
	v1 "github.com/altnovatrail/spec/contracts/novatrail/api/v1"
	"github.com/altnovatrail/spec/types/formatv0"
	"google.golang.org/protobuf/proto"

	"github.com/altnovatrail/api/internal/packages"
	"github.com/altnovatrail/api/internal/store"
)

// lastRung is the hint ladder's last rung: wrong answers past it give no rung
// of their own.
const lastRung = 3

// outcomeOf is the outcome of an attempt closed with reason after wrong wrong
// answers: correct at the first submission, or after the hint of the rung its
// wrong answers reached; the solution shown; left unfinished, when the learner
// left it, it was abandoned or its lesson run ended "not suitable"; its answers
// used up, a task with answer options failed twice; or unchecked. A hint asked for and "explain differently" do not change it, and
// no hint of api is a sketch.
func outcomeOf(reason string, wrong int) learnermodel.Outcome {
	switch reason {
	case "correct":
		if wrong == 0 {
			return learnermodel.Outcome{Kind: learnermodel.OutcomeFirstSubmission}
		}
		return learnermodel.Outcome{Kind: learnermodel.OutcomeAfterHint, Rung: int32(min(wrong, lastRung)), HasRung: true}
	case "solution_shown":
		return learnermodel.Outcome{Kind: learnermodel.OutcomeSolutionShown}
	case "unchecked":
		return learnermodel.Outcome{Kind: learnermodel.OutcomeUnchecked}
	case "answers_used_up":
		return learnermodel.Outcome{Kind: learnermodel.OutcomeAnswersUsedUp}
	}
	return learnermodel.Outcome{Kind: learnermodel.OutcomeLeftUnfinished}
}

// evidence is the evidence of the attempt o, of a learner of grade, on its
// package pkg. What it holds is the facts of the attempt, as learner-model
// describes them: the task, its slot a choice where the first verdict came by a
// tap of its answer options (guessedOf), the start band by the grade, the outcome, the time
// of the last action, the techniques given at a step and on request, whether a
// hint asked for gave the leading question — a hint gives it only before the
// first wrong answer, and only when asked for —, how many times "explain
// differently" was asked for, whether the solution of the task — not of a
// template — reached the device before, what came of each item, and the traps
// the program found.
func evidence(ctx context.Context, pkg *modulepackage.Package, o store.Owed, grade learnermodel.Grade) (learnermodel.Evidence, error) {
	task, ok := pkg.View.Tasks[formatv0.TaskID(o.TaskID)]
	if !ok {
		return learnermodel.Evidence{}, fmt.Errorf("model: the package has no task %s", o.TaskID)
	}
	got, err := instanceOf(pkg, task, o.Instance)
	if err != nil {
		return learnermodel.Evidence{}, err
	}
	described, err := Describe(pkg, task)
	if err != nil {
		return learnermodel.Evidence{}, err
	}
	start, err := learnermodel.BandByGrade(grade, bandsOf(pkg))
	if err != nil {
		return learnermodel.Evidence{}, fmt.Errorf("model: the start band: %w", err)
	}
	answers := make([]*v1.SubmitWorkResponse, len(o.Answers))
	for i, written := range o.Answers {
		answers[i] = &v1.SubmitWorkResponse{}
		if err := proto.Unmarshal(written, answers[i]); err != nil {
			return learnermodel.Evidence{}, fmt.Errorf("model: read a submission: %w", err)
		}
	}
	guessedOf(&described, got, answers, o.Observed)
	in, err := inLanguages(pkg, got.ID, o.Instance)
	if err != nil {
		return learnermodel.Evidence{}, err
	}
	traps, err := trapsOf(ctx, pkg, append([]formatv0.Task{got}, in...), answers)
	if err != nil {
		return learnermodel.Evidence{}, err
	}
	return learnermodel.Evidence{
		Kind: learnermodel.EvidenceKind, Task: described, StartBand: start,
		Outcome: outcomeOf(o.CloseReason, o.WrongAnswers), PracticeTime: o.LastActionAt.Unix(),
		TechniqueOnRequest:       o.RequestedTechniques,
		LeadingQuestionOnRequest: o.LeadingQuestion,
		ExplainAgainCount:        int32(o.ExplainedAgain),
		RungsRaisedCount:         int32(o.RungsRaised),
		SolutionSeenBefore:       o.SolutionSeenBefore && task.Template == nil, HasSolutionSeenFact: task.Template == nil,
		Items: itemsOf(len(got.Items), answers), Traps: traps,
	}, nil
}

// guessedOf describes the one answer slot of described, the task of the attempt
// whose task or instance is got, as a choice of its answer options when the
// learner's first verdict came by a tap of one: whoever taps one of k options
// at random is right in one of k, whatever the slot's check, and learner-model
// takes a guess into account by a choice's options alone. A submission with a
// verdict that keeps no observation, on a task whose slot AI reads, is a tap. An
// answer AI read first stays as its check is: nobody guesses what they write.
func guessedOf(described *learnermodel.Task, got formatv0.Task, answers []*v1.SubmitWorkResponse, observed []bool) {
	options := int32(len(packages.AnswerOptions(got)))
	if options == 0 {
		return
	}
	_, item, slot, _ := packages.OneSlot(got)
	for i, answer := range answers {
		if item >= len(answer.GetItems()) {
			continue
		}
		switch verdict.Verdict(answer.GetItems()[item].GetVerdict()) {
		case verdict.Correct, verdict.NotYet:
			if i < len(observed) && !observed[i] {
				described.Items[item].Slots[slot] = learnermodel.Slot{Check: learnermodel.CheckKindChoice, Options: options, HasOptions: true}
			}
			return
		}
	}
}

// instanceOf is the task the attempt got: the task itself, or a template's
// instance by its number.
func instanceOf(pkg *modulepackage.Package, task formatv0.Task, picked *int) (formatv0.Task, error) {
	if picked == nil {
		return task, nil
	}
	numbers := pkg.View.Instances[task.ID]
	if *picked < 0 || *picked >= len(numbers) {
		return formatv0.Task{}, fmt.Errorf("model: the template %s has no instance %d", task.ID, *picked)
	}
	return template.Instance(task, numbers[*picked])
}

// itemsOf is what came of each of the n items of the attempt in its submissions,
// in order: each submitted with each submission; the reason of each submission
// before the first verdict that gave none; the first verdict, and the wrong
// answers of the attempt before the submission that gave it; the verdict at the
// end; and the wrong answers before the first "correct". A submission's wrong
// answers count it too, so those before it are the submission's before.
func itemsOf(n int, answers []*v1.SubmitWorkResponse) []learnermodel.ItemAnswer {
	items := make([]learnermodel.ItemAnswer, n)
	for i := range items {
		items[i] = learnermodel.ItemAnswer{Place: int32(i + 1), Submitted: len(answers) > 0}
	}
	before := int32(0)
	for _, answer := range answers {
		for i, item := range answer.GetItems() {
			if i >= n {
				break
			}
			it := &items[i]
			switch v := verdict.Verdict(item.GetVerdict()); v {
			case verdict.Correct, verdict.NotYet:
				given := learnermodel.VerdictNotYet
				if v == verdict.Correct {
					given = learnermodel.VerdictCorrect
				}
				if !it.HasFirstVerdict {
					it.FirstVerdict, it.HasFirstVerdict, it.WrongBeforeFirst = given, true, before
				}
				it.FinalVerdict, it.HasFinalVerdict = given, true
				if v == verdict.Correct && !it.HasFirstCorrect {
					it.WrongBeforeFirstCorrect, it.HasFirstCorrect = before, true
				}
			default:
				if !it.HasFirstVerdict {
					it.Unverdicted = append(it.Unverdicted, reasonOf(item))
				}
			}
		}
		before = answer.GetWrongAnswers()
	}
	return items
}

// reasonOf is why an item gave no verdict: blank, when every answer slot that
// could not be read is blank; unreadable otherwise; or unchecked, when its
// check could not run.
func reasonOf(item *v1.ItemVerdict) learnermodel.UnverdictedReason {
	if verdict.Verdict(item.GetVerdict()) != verdict.Unreadable {
		return learnermodel.UnverdictedUnchecked
	}
	for _, s := range item.GetAnswerSlots() {
		if verdict.Verdict(s.GetVerdict()) == verdict.Unreadable && verdict.Reason(s.GetReason()) != verdict.Blank {
			return learnermodel.UnverdictedUnreadableOther
		}
	}
	return learnermodel.UnverdictedUnreadableBlank
}

// inLanguages is the instance picked of the task id of pkg in each language of
// its translations.
func inLanguages(pkg *modulepackage.Package, id formatv0.TaskID, picked *int) ([]formatv0.Task, error) {
	var out []formatv0.Task
	for _, language := range pkg.View.Manifest.Languages.Translations {
		spoken, err := packages.In(pkg, string(language))
		if err != nil {
			return nil, err
		}
		task, err := instanceOf(pkg, spoken.View.Tasks[id], picked)
		if err != nil {
			return nil, err
		}
		out = append(out, task)
	}
	return out, nil
}

// trapsOf is the traps the program found in the attempt by its wrong values —
// the trap value each value "not yet" matches, found again by module-kit's
// verdict of the instance's answer slot — with their skills in the trap catalog
// of the attempt's version and the places of the items they were found in, by
// ID. A trap that AI suggested is not among them. in is the instance in each
// language of pkg, in the order of packages.Languages, the base first: a value
// AI read may have the units and the decimal mark of any of them, while an
// option tapped is kept as the base writes it.
func trapsOf(ctx context.Context, pkg *modulepackage.Package, in []formatv0.Task, answers []*v1.SubmitWorkResponse) ([]learnermodel.FoundTrap, error) {
	task, languages := in[0], packages.Languages(pkg)
	found := map[formatv0.TrapID]map[int32]bool{}
	for _, answer := range answers {
		for _, item := range answer.GetItems() {
			for _, s := range item.GetAnswerSlots() {
				if verdict.Verdict(s.GetVerdict()) != verdict.NotYet {
					continue
				}
				i, j := int(s.GetAnswerSlot().GetItem())-1, int(s.GetAnswerSlot().GetSlot())-1
				if i < 0 || i >= len(task.Items) || j < 0 || j >= len(verdict.AnswerSlots(task.Items[i])) {
					continue
				}
				slot := verdict.AnswerSlotsIn(task.Items[i], languages[0])[j]
				v, err := verdict.OfSlot(ctx, slot, s.Value)
				if err != nil {
					return nil, fmt.Errorf("model: the verdict of a slot again: %w", err)
				}
				for k, other := range in[1:] {
					if v.Trap != nil || len(slot.ChoiceOptions()) > 0 {
						break
					}
					if v, err = verdict.OfSlot(ctx, verdict.AnswerSlotsIn(other.Items[i], languages[k+1])[j], s.Value); err != nil {
						return nil, fmt.Errorf("model: the verdict of a slot again: %w", err)
					}
				}
				if v.Trap == nil {
					continue
				}
				if found[v.Trap.Trap] == nil {
					found[v.Trap.Trap] = map[int32]bool{}
				}
				found[v.Trap.Trap][int32(i+1)] = true
			}
		}
	}
	module := pkg.View.Manifest.ID
	var traps []learnermodel.FoundTrap
	for _, id := range slices.Sorted(maps.Keys(found)) {
		t := learnermodel.FoundTrap{ID: trapID(module, id), ItemPlaces: slices.Sorted(maps.Keys(found[id]))}
		if catalog := pkg.View.Traps; catalog != nil {
			t.Skills = skillIDs(module, catalog.Traps[id].Skills)
		}
		traps = append(traps, t)
	}
	return traps, nil
}
