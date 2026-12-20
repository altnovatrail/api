package learning

import (
	"context"
	"testing"

	v1 "github.com/altnovatrail/spec/contracts/novatrail/api/v1"
	observationv1 "github.com/altnovatrail/spec/contracts/novatrail/observation/v1"

	"github.com/altnovatrail/api/internal/packages/packagestest"
	"github.com/altnovatrail/api/internal/store"
)

// A value AI read keeps the units of the language the learner read the task in,
// which api does not keep: on a request in another language its trap value is
// found in the language whose units it has, and given in the request's.
func TestAValueReadFindsItsTrapInTheLanguageOfItsUnits(t *testing.T) {
	t.Parallel()

	pkg := packagestest.Translated(t, "choices")
	base, err := instanceAgain(pkg.View, "apples", nil)
	if err != nil {
		t.Fatal(err)
	}
	slot := func(value string) *v1.AnswerSlotVerdict {
		return &v1.AnswerSlotVerdict{AnswerSlot: &observationv1.AnswerSlotPlace{Item: 1, Slot: 1}, Value: &value}
	}
	for _, tc := range []struct{ screen, value, trap string }{
		{"", "3 яблока", "first-seen"}, {"ru", "3 apples", "first-seen"}, {"ru", "34 яблока", "digits-joined"},
		{"", "5 яблок", ""}, {"ru", "5", ""},
	} {
		ctx, err := textAsked(context.Background(), tc.screen, "text_language")
		if err != nil {
			t.Fatal(err)
		}
		h, err := held{pkg: pkg, task: base, row: store.Attempt{TaskID: "apples"}}.speaking(ctx)
		if err != nil {
			t.Fatal(err)
		}
		at, err := spotAt(ctx, h.in, slot(tc.value))
		if err != nil {
			t.Fatal(err)
		}
		if at, err = h.trapElsewhere(ctx, at, slot(tc.value)); err != nil {
			t.Fatal(err)
		}
		got := ""
		if at.trap != nil {
			got = string(at.trap.Trap)
		}
		if got != tc.trap {
			t.Errorf("%q read on a screen in %q matches trap %q; want %q", tc.value, tc.screen, got, tc.trap)
		}
	}
	h := held{pkg: pkg, task: base, row: store.Attempt{TaskID: "apples"}}
	if at, err := h.trapElsewhere(context.Background(), noSpot, slot("3 яблока")); err != nil || at.trap != nil {
		t.Errorf("no slot = %v, %v; want none", at, err)
	}
}
