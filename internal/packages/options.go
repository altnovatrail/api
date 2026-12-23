package packages

import (
	"slices"

	"github.com/altnovatrail/module-kit/template"
	"github.com/altnovatrail/module-kit/verdict"
	"github.com/altnovatrail/spec/types/formatv0"
)

// fewestOptions and mostOptions bound the answer options: fewer than two are
// no choice, and the key with four wrong values are all that is shown.
const (
	fewestOptions = 2
	mostOptions   = 5
)

// OneSlot is the one answer slot of task and its place, of its item and in it,
// each from 0, when the task has exactly one.
func OneSlot(task formatv0.Task) (slot verdict.AnswerSlot, item, at int, ok bool) {
	n := 0
	for i, it := range task.Items {
		for j, s := range verdict.AnswerSlots(it) {
			slot, item, at = s, i, j
			n++
		}
	}
	return slot, item, at, n == 1
}

// AnswerOptions is the options of the answer of task, a task itself or an
// instance, in the module's order: none unless the task has exactly one answer
// slot. A slot bound choice, or a check choice with options, has its options;
// any other check its key and its trap values not equal to it, the first four
// distinct ones in the module's order, the key first: the module writes every
// wrong value shown, and the program adds none. Each value is as the module
// writes it; fewer than two are none.
func AnswerOptions(task formatv0.Task) []string {
	slot, _, _, ok := OneSlot(task)
	if !ok {
		return nil
	}
	var out []string
	if slot.Binding == string(formatv0.AnswerSlotBindingChoice) ||
		(slot.Check.Kind == formatv0.CheckKindChoice && len(slot.Check.Options) > 0) {
		for _, o := range slot.ChoiceOptions() {
			out = append(out, string(o))
		}
	} else {
		out = keyAndWrong(slot)
	}
	if len(out) < fewestOptions {
		return nil
	}
	return out
}

// keyAndWrong is the key of slot's check and its wrong values, distinct as the
// check compares them, the key first: none without a key.
func keyAndWrong(slot verdict.AnswerSlot) []string {
	if slot.Check.Key == nil {
		return nil
	}
	out := []string{*slot.Check.Key}
	for _, t := range slot.Check.TrapValues {
		if len(out) < mostOptions && !slices.ContainsFunc(out, func(o string) bool { return verdict.Same(slot, o, t.Value) }) {
			out = append(out, t.Value)
		}
	}
	return out
}

// HasAnswerOptions says whether every attempt of the task id of view shows
// answer options: the task has them, or, of a template, each of its instances
// does, as an instance is picked only as the attempt begins.
func HasAnswerOptions(view formatv0.CanonicalView, id formatv0.TaskID) bool {
	task := view.Tasks[id]
	if task.Template == nil {
		return len(AnswerOptions(task)) > 0
	}
	numbers := view.Instances[id]
	return len(numbers) > 0 && !slices.ContainsFunc(numbers, func(n formatv0.Numbers) bool {
		instance, err := template.Instance(task, n)
		return err != nil || len(AnswerOptions(instance)) == 0
	})
}
