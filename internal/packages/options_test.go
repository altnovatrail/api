package packages_test

import (
	"bytes"
	"slices"
	"testing"

	"github.com/altnovatrail/spec/types/formatv0"

	"github.com/altnovatrail/api/internal/packages"
	"github.com/altnovatrail/api/internal/packages/packagestest"
)

// A task shows the key and the trap values its module writes, five at most and
// each once, or the options of its choice; one with several slots, no wrong
// value or no key shows none.
func TestTheAnswerOptionsOfATask(t *testing.T) {
	t.Parallel()

	tasks := packagestest.Own(t, "choices").View.Tasks
	if got := packages.AnswerOptions(packagestest.OwnEdited(t, "choices", "1.0.0", packagestest.Written).View.Tasks["apples"]); got != nil {
		t.Errorf("the options of a number with no trap value = %q, want none", got)
	}
	for id, want := range map[formatv0.TaskID][]string{
		"apples": {"7", "3", "34"},
		"pick":   {"three and four", "five", "six"},
		"parity": {"even", "odd"},
		"pairs":  nil,
		"table":  nil,
	} {
		if got := packages.AnswerOptions(tasks[id]); !slices.Equal(got, want) {
			t.Errorf("%s: the options = %q, want %q", id, got, want)
		}
	}
	apples := tasks["apples"]
	slot := apples.Items[0].AnswerSlots[0]
	trap := slot.Check.TrapValues[0]
	slot.Check.TrapValues = nil
	for _, v := range []string{"3", "7", "3", "4", "5", "6"} {
		trap.Value = v
		slot.Check.TrapValues = append(slot.Check.TrapValues, trap)
	}
	apples.Items = []formatv0.Item{{AnswerSlots: []formatv0.AnswerSlot{slot}}}
	if got, want := packages.AnswerOptions(apples), []string{"7", "3", "4", "5", "6"}; !slices.Equal(got, want) {
		t.Errorf("the options = %q, want %q: the key, then four distinct wrong values", got, want)
	}
	apples.Items[0].AnswerSlots[0].Check.Key = nil
	if got := packages.AnswerOptions(apples); got != nil {
		t.Errorf("the options with no key = %q, want none", got)
	}
}

// A template has answer options when each of its instances has: one whose trap
// value is the key in some instance alone has fewer than two there.
func TestATemplateHasAnswerOptionsInEachInstance(t *testing.T) {
	t.Parallel()

	view := packagestest.Own(t, "choices").View
	for id, want := range map[formatv0.TaskID]bool{"apples": true, "greater": true, "pairs": false} {
		if got := packages.HasAnswerOptions(view, id); got != want {
			t.Errorf("HasAnswerOptions(%s) = %v, want %v", id, got, want)
		}
	}
	// The sum as a number, with the greater of the two parameters as its trap value.
	number := func(trap string) formatv0.CanonicalView {
		return packagestest.OwnEdited(t, "choices", "1.0.0", func(path string, data []byte) []byte {
			if path == "tasks/greater.yaml" {
				data = bytes.Replace(data, []byte("binding: choice\n        options: [\"{a}\", \"{b}\"]\n        check: {kind: choice, key: \"{b}\"}"),
					[]byte("binding: anywhere\n        check: {kind: number, key: \"{b}\", trap_values: [{value: \""+trap+"\", trap: first-seen}]}"), 1)
			}
			return data
		}).View
	}
	if !packages.HasAnswerOptions(number("{a}"), "greater") {
		t.Error("a template with a wrong value in each instance has no answer options")
	}
	view = number("{a}")
	view.Instances = nil
	if packages.HasAnswerOptions(view, "greater") {
		t.Error("a template with no instance has answer options")
	}
}
