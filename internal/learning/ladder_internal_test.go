package learning

import (
	"context"
	"testing"

	v1 "github.com/altnovatrail/spec/contracts/novatrail/api/v1"
	observationv1 "github.com/altnovatrail/spec/contracts/novatrail/observation/v1"
	"github.com/altnovatrail/spec/types/formatv0"
	"github.com/altnovatrail/tutor/words"

	"github.com/altnovatrail/api/internal/logging"
	"github.com/altnovatrail/api/internal/packages/packagestest"
	"github.com/altnovatrail/api/internal/store"
)

// The lead-in of a simpler case goes by the first subtag of its language, and a
// language with none reads its case alone, in one language.
func TestTheLeadInGoesByTheLanguageOfTheCase(t *testing.T) {
	t.Parallel()

	for language, want := range map[formatv0.LanguageTag]string{
		"en": "First try a similar, easier task: 1 + 1 = ?", "en-GB": "First try a similar, easier task: 1 + 1 = ?",
		"ru": "Сначала попробуй похожую задачу попроще: 1 + 1 = ?", "RU-ru": "Сначала попробуй похожую задачу попроще: 1 + 1 = ?",
		"de": "1 + 1 = ?",
	} {
		if got := ledIn(language, "1 + 1 = ?"); got != want {
			t.Errorf("a simpler case in %s = %q, want %q", language, got, want)
		}
	}
}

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
		at, err := spotAt(ctx, h.spoken.Language, h.in, slot(tc.value))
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

// Looking for the trap in another language fails as the request does, and on
// a row whose task the package does not hold.
func TestATrapElsewhereFailsWithItsRequestAndItsTask(t *testing.T) {
	t.Parallel()

	pkg := packagestest.Translated(t, "choices")
	base, err := instanceAgain(pkg.View, "apples", nil)
	if err != nil {
		t.Fatal(err)
	}
	value := "3 яблока"
	s := &v1.AnswerSlotVerdict{AnswerSlot: &observationv1.AnswerSlotPlace{Item: 1, Slot: 1}, Value: &value}
	h, err := held{pkg: pkg, task: base, row: store.Attempt{TaskID: "apples"}}.speaking(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	at, err := spotAt(context.Background(), h.spoken.Language, h.in, s)
	if err != nil {
		t.Fatal(err)
	}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := h.trapElsewhere(canceled, at, s); err == nil {
		t.Error("a request canceled: nil error")
	}
	h.row.TaskID = "gone"
	if _, err := h.trapElsewhere(context.Background(), at, s); err == nil {
		t.Error("a task the package does not hold: nil error")
	}
}

// A value is said in the text language at the place of its option, and is
// left as it is at a place the task does not have.
func TestAValueIsSaidAtThePlaceOfItsOption(t *testing.T) {
	t.Parallel()

	pkg := packagestest.Translated(t, "choices")
	base, err := instanceAgain(pkg.View, "pick", nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, err := textAsked(context.Background(), "ru", "text_language")
	if err != nil {
		t.Fatal(err)
	}
	h, err := held{pkg: pkg, task: base, row: store.Attempt{TaskID: "pick"}}.speaking(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		item, slot  int
		value, want string
	}{
		{0, 0, "five", "пять"}, {0, 0, "seven", "seven"},
		{1, 0, "five", "five"}, {-1, 0, "five", "five"}, {0, 1, "five", "five"}, {0, -1, "five", "five"},
	} {
		if got := h.said(tc.item, tc.slot, tc.value); got != tc.want {
			t.Errorf("%q at item %d, slot %d = %q, want %q", tc.value, tc.item, tc.slot, got, tc.want)
		}
	}
}

// numbersIn is an attempt of the task of the module numbers, read on a screen in
// the language screen.
func numbersIn(t *testing.T, task, screen string) held {
	t.Helper()
	pkg := packagestest.Translated(t, "numbers")
	base, err := instanceAgain(pkg.View, formatv0.TaskID(task), nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, err := textAsked(context.Background(), screen, "text_language")
	if err != nil {
		t.Fatal(err)
	}
	h, err := held{pkg: pkg, task: base, row: store.Attempt{TaskID: task}}.speaking(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

// The words of a hint are searched for the key in the language they are in:
// tutor writes the key 1.5 into Russian words as 1,5, which the point alone
// would read as 1 and 5. A list stays two numbers, and another decimal is no
// key.
func TestAKeyWithADecimalCommaIsALeak(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct{ task, screen, text, want string }{
		{"ribbon", "ru", "Не 1,5 ли это?", logging.WordsCheckLeak},
		{"ribbon", "ru", words.DecimalComma("Не 1.5 ли это?", "ru"), logging.WordsCheckLeak},
		{"ribbon", "ru", "Не 1.5 ли это?", logging.WordsCheckLeak},
		{"ribbon", "ru", "Не 3/2 ли это?", logging.WordsCheckLeak},
		{"ribbon", "ru", "Почему 2,5, а не меньше?", ""},
		{"ribbon", "ru", "Какие числа ты делишь, 1, 5?", ""},
		{"ribbon", "en", "Is it 1.5?", logging.WordsCheckLeak},
		{"ribbon", "en", "Is it 1,5?", ""},
		{"frost", "ru", "Не −4 ли это?", logging.WordsCheckLeak},
		{"frost", "ru", "Не 4,5 ли это?", ""},
	} {
		h := numbersIn(t, tc.task, tc.screen)
		if got := turnedDown(h.spoken.Language, h.in, tc.text, words.Hint); got != tc.want {
			t.Errorf("%q on %s in %s = %q, want %q", tc.text, tc.task, tc.screen, got, tc.want)
		}
	}
}

// A number the task names is kept as its data write it and said as the language
// of the request writes it; any other value read stays as it is, and so does
// one at a place the task does not have.
func TestANumberIsSaidAsItsLanguageWritesIt(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct{ task, screen, kept, said string }{
		{"ribbon", "ru", "1.5", "1,5"}, {"ribbon", "en", "1.5", "1.5"}, {"ribbon", "ru", "15", "15"},
		{"ribbon", "ru", "0,7 м", "0,7 м"}, {"frost", "ru", "-4", "−4"}, {"frost", "en", "-10", "−10"}, {"frost", "en", "-3", "-3"},
	} {
		h := numbersIn(t, tc.task, tc.screen)
		if got := h.said(0, 0, tc.kept); got != tc.said {
			t.Errorf("%q of %s said in %s = %q, want %q", tc.kept, tc.task, tc.screen, got, tc.said)
		}
		if got := h.based(0, 0, tc.said); got != tc.kept {
			t.Errorf("%q of %s in %s is kept as %q, want %q", tc.said, tc.task, tc.screen, got, tc.kept)
		}
	}
	h := numbersIn(t, "ribbon", "ru")
	for _, at := range [][2]int{{1, 0}, {-1, 0}, {0, 1}, {0, -1}} {
		if got := h.said(at[0], at[1], "1.5"); got != "1.5" {
			t.Errorf("a value at item %d, slot %d = %q, want it as it is", at[0], at[1], got)
		}
	}
}

// A decimal read on a Russian page, kept with its unit as it was read, finds its
// trap on a request in either language.
func TestADecimalReadFindsItsTrapInTheLanguageThatWritesIt(t *testing.T) {
	t.Parallel()

	value := "0,5 м"
	s := &v1.AnswerSlotVerdict{AnswerSlot: &observationv1.AnswerSlotPlace{Item: 1, Slot: 1}, Value: &value}
	for _, screen := range []string{"ru", "en"} {
		h := numbersIn(t, "ribbon", screen)
		at, err := spotAt(context.Background(), h.spoken.Language, h.in, s)
		if err != nil {
			t.Fatal(err)
		}
		if at.trap == nil {
			if at, err = h.trapElsewhere(context.Background(), at, s); err != nil {
				t.Fatal(err)
			}
		}
		if at.trap == nil || at.trap.Trap != "half-only" {
			t.Errorf("%q on a request in %s matches %v, want half-only", value, screen, at.trap)
		}
	}
}
