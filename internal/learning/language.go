package learning

import (
	"context"
	"slices"

	"github.com/altnovatrail/module-kit/modulepackage"
	"github.com/altnovatrail/module-kit/openview"
	"github.com/altnovatrail/module-kit/verdict"
	v1 "github.com/altnovatrail/spec/contracts/novatrail/api/v1"
	"github.com/altnovatrail/spec/types/formatv0"
	"google.golang.org/protobuf/proto"

	"github.com/altnovatrail/api/internal/langtag"
	"github.com/altnovatrail/api/internal/packages"
	"github.com/altnovatrail/api/internal/rpc"
)

// textKey holds, in the context of a request that gives a module's texts, the
// language it names for them: the language of its screen, or on a request on an
// attempt the text language of the open view the learner reads. api keeps
// neither: each request names it again.
type textKey struct{}

// textAsked is ctx with the language a request names for a module's texts, by
// its field: a well-formed tag of BCP 47, or none, which is the module's
// explanation language.
func textAsked(ctx context.Context, tag, field string) (context.Context, error) {
	if tag == "" {
		return ctx, nil
	}
	if !langtag.WellFormed(tag) {
		return ctx, rpc.Malformed(field)
	}
	return context.WithValue(ctx, textKey{}, tag), nil
}

// textOf is the language the request of ctx names for a module's texts, empty
// for none.
func textOf(ctx context.Context) string {
	tag, _ := ctx.Value(textKey{}).(string)
	return tag
}

// spokenIn is the canonical view of pkg in the text language the request of
// ctx finds among its languages.
func spokenIn(ctx context.Context, pkg *modulepackage.Package) (packages.Spoken, error) {
	return packages.In(pkg, textOf(ctx))
}

// speaking is the attempt h of a task of a module with its task in the text
// language that the request of ctx finds among the languages of its package: the
// same instance, its texts in that language. What api keeps of the attempt
// stays in the module's base.
func (h held) speaking(ctx context.Context) (held, error) {
	spoken, err := spokenIn(ctx, h.pkg)
	if err != nil {
		return held{}, err
	}
	h.spoken = spoken
	h.in, err = instanceAgain(spoken.View, formatv0.TaskID(h.row.TaskID), h.row.Instance)
	return h, err
}

// numberAt is the answer slot of a number or a fraction at item and slot, each
// from 0, of the attempt's task in its text language, and the values its data
// name, the key and the trap values: none for another slot, and for a place the
// task does not have. They are the same in every language of the module.
func (h held) numberAt(item, slot int) (verdict.AnswerSlot, []string) {
	if item < 0 || item >= len(h.in.Items) {
		return verdict.AnswerSlot{}, nil
	}
	slots := verdict.AnswerSlotsIn(h.in.Items[item], h.spoken.Language)
	if slot < 0 || slot >= len(slots) {
		return verdict.AnswerSlot{}, nil
	}
	at := slots[slot]
	if at.Check.Kind != formatv0.CheckKindNumber && at.Check.Kind != formatv0.CheckKindFraction {
		return at, nil
	}
	var values []string
	if at.Check.Key != nil {
		values = append(values, *at.Check.Key)
	}
	for _, t := range at.Check.TrapValues {
		values = append(values, t.Value)
	}
	return at, values
}

// choicesAt is the options of the answer slot at item and slot, each from 0, of
// task, as verdict.AnswerSlots orders an item's answer slots: none for a place
// the task does not have, or a slot with no options.
func choicesAt(task formatv0.Task, item, slot int) []formatv0.Text {
	if item < 0 || item >= len(task.Items) {
		return nil
	}
	slots := verdict.AnswerSlots(task.Items[item])
	if slot < 0 || slot >= len(slots) {
		return nil
	}
	return slots[slot].ChoiceOptions()
}

// based is value, written in the slot at item and slot of the attempt's task in
// its text language, as the base of the module writes it: an option is the
// base's option at its place, as a choice is judged by its place; a number the
// task names, its key or a trap value, is as the data write it; any other value
// stays as it is.
func (h held) based(item, slot int, value string) string {
	if base, ok := openview.BaseOption(h.task, h.in, item, slot, formatv0.Text(value)); ok {
		return string(base)
	}
	at, values := h.numberAt(item, slot)
	for _, v := range values {
		if packages.Shown(at, v) == value {
			return v
		}
	}
	return value
}

// said is value, as the base of the module writes it in the slot at item and
// slot, in the attempt's text language: the option at the place of the base's
// option, a number the task names as the learner sees it (packages.Shown), or the
// value itself.
func (h held) said(item, slot int, value string) string {
	base, in := choicesAt(h.task, item, slot), choicesAt(h.in, item, slot)
	for i, o := range base {
		if string(o) == value && i < len(in) {
			return string(in[i])
		}
	}
	if at, values := h.numberAt(item, slot); slices.Contains(values, value) {
		return packages.Shown(at, value)
	}
	return value
}

// saidAll is values, each as the base writes it in the one answer slot of the
// attempt's task, in its text language.
func (h held) saidAll(values []string) []string {
	_, place, ok := oneSlot(h.task)
	if !ok || values == nil {
		return values
	}
	out := make([]string, len(values))
	for i, v := range values {
		out[i] = h.said(int(place.GetItem())-1, int(place.GetSlot())-1, v)
	}
	return out
}

// lastSaid is the last answer last, as api keeps it in the base, in the
// attempt's text language.
func (h held) lastSaid(last *v1.LastAnswer) *v1.LastAnswer {
	if last == nil {
		return nil
	}
	removed := h.saidAll([]string{last.GetRemovedOption()})
	return &v1.LastAnswer{AnswerOptions: h.saidAll(last.GetAnswerOptions()), RemovedOption: removed[0]}
}

// lastBased is the last answer last, in the attempt's text language, as api
// keeps it: in the base.
func (h held) lastBased(last *v1.LastAnswer) *v1.LastAnswer {
	if last == nil {
		return nil
	}
	_, place, _ := oneSlot(h.task)
	item, slot := int(place.GetItem())-1, int(place.GetSlot())-1
	options := make([]string, len(last.GetAnswerOptions()))
	for i, o := range last.GetAnswerOptions() {
		options[i] = h.based(item, slot, o)
	}
	return &v1.LastAnswer{AnswerOptions: options, RemovedOption: h.based(item, slot, last.GetRemovedOption())}
}

// itemsSaid is the verdicts of a submission, as api keeps them, with each value
// read in the attempt's text language; items is left as it is.
func (h held) itemsSaid(items []*v1.ItemVerdict) []*v1.ItemVerdict {
	return h.itemsIn(items, h.said)
}

// itemsBased is the verdicts of a submission in the attempt's text language,
// with each value read as api keeps it, in the base.
func (h held) itemsBased(items []*v1.ItemVerdict) []*v1.ItemVerdict {
	return h.itemsIn(items, h.based)
}

func (h held) itemsIn(items []*v1.ItemVerdict, in func(item, slot int, value string) string) []*v1.ItemVerdict {
	out := make([]*v1.ItemVerdict, len(items))
	for i, item := range items {
		item = proto.Clone(item).(*v1.ItemVerdict)
		for _, s := range item.GetAnswerSlots() {
			if s.Value != nil {
				v := in(int(s.GetAnswerSlot().GetItem())-1, int(s.GetAnswerSlot().GetSlot())-1, s.GetValue())
				s.Value = &v
			}
		}
		out[i] = item
	}
	return out
}

// solvedSaid is what reaches the device of the attempt's task once it is solved,
// in its text language, each key as the learner sees it.
func (h held) solvedSaid() (*v1.SolvedTask, error) {
	out, err := solved(h.pkg, h.in)
	if err != nil {
		return nil, err
	}
	for _, k := range out.GetKeys() {
		at, _ := h.numberAt(int(k.GetAnswerSlot().GetItem())-1, int(k.GetAnswerSlot().GetSlot())-1)
		k.Key = packages.Shown(at, k.GetKey())
	}
	return out, nil
}

// answerSaid is the answer of a submission as api keeps it, in the base, in
// the attempt's text language: the values read, the last answer, and the keys
// and solution of the task solved. answer is left as it is.
func (h held) answerSaid(answer *v1.SubmitWorkResponse) (*v1.SubmitWorkResponse, error) {
	out := proto.Clone(answer).(*v1.SubmitWorkResponse)
	out.Items, out.LastAnswer = h.itemsSaid(answer.GetItems()), h.lastSaid(answer.GetLastAnswer())
	if answer.GetSolved() != nil {
		solvedIn, err := h.solvedSaid()
		if err != nil {
			return nil, err
		}
		out.Solved = solvedIn
	}
	return out, nil
}

// answerBased is the answer of a submission in the attempt's text language, as
// api keeps it: in the base.
func (h held) answerBased(answer *v1.SubmitWorkResponse) (*v1.SubmitWorkResponse, error) {
	out := proto.Clone(answer).(*v1.SubmitWorkResponse)
	out.Items, out.LastAnswer = h.itemsBased(answer.GetItems()), h.lastBased(answer.GetLastAnswer())
	if answer.GetSolved() != nil {
		solvedBase, err := solved(h.pkg, h.task)
		if err != nil {
			return nil, err
		}
		out.Solved = solvedBase
	}
	return out, nil
}

// viewIn is the canonical view of pkg in the text language that tag finds
// among its languages, for what api writes from several packages at once, as
// the portrait's letter. A translation that does not lay over its base breaks
// the start, where the catalog builds every view of every package in each of its
// languages, so a package api serves always has the view; the base stands in
// for one that has none.
func viewIn(pkg *modulepackage.Package, tag string) formatv0.CanonicalView {
	spoken, err := packages.In(pkg, tag)
	if err != nil {
		return pkg.View
	}
	return spoken.View
}
