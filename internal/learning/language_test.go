package learning_test

import (
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"testing"

	"connectrpc.com/connect/v2"
	"github.com/altnovatrail/module-kit/modulepackage"
	v1 "github.com/altnovatrail/spec/contracts/novatrail/api/v1"
	observationv1 "github.com/altnovatrail/spec/contracts/novatrail/observation/v1"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/protobuf/proto"

	"github.com/altnovatrail/api/internal/admission"
	"github.com/altnovatrail/api/internal/config"
	"github.com/altnovatrail/api/internal/learning"
	"github.com/altnovatrail/api/internal/packages/packagestest"
	"github.com/altnovatrail/api/internal/rpc"
	"github.com/altnovatrail/api/internal/tutorstub"
)

// The module choices with its translation into Russian, built once.
var (
	translatedOnce sync.Once
	translated     *modulepackage.Package
)

// translatedWorldOf is worldOf on the module choices with its translation into
// Russian, whose attempts ask g, with opts.
func translatedWorldOf(t *testing.T, g *admission.Gate, opts []learning.Option) *world {
	t.Helper()
	translatedOnce.Do(func() { translated = packagestest.Translated(t, "choices") })
	w := worldOn(t, packagestest.Set(t, packagestest.Entry{Pkg: translated, Release: "v0.2.0"}), g, opts)
	w.current, w.connected = translated, []string{module}
	return w
}

// The module whose answers are a decimal fraction and a number below zero.
const numbers = "example/numbers"

// numbersWorld is the world of the module numbers with its translation into
// Russian, for which a comma writes a decimal fraction, with opts.
func numbersWorld(t *testing.T, opts ...learning.Option) *world {
	t.Helper()
	pkg := packagestest.Translated(t, "numbers")
	w := worldOn(t, packagestest.Set(t, packagestest.Entry{Pkg: pkg, Release: "v0.2.0"}), gate(t, adultFacts, config.RungAuthor), opts)
	w.current, w.connected = pkg, []string{numbers}
	return w
}

// beginNumber begins an attempt of the task of numbers on the profile, on a
// screen in the language screen.
func (w *world) beginNumber(t *testing.T, l learner, profile, task, screen string) *v1.AttemptStart {
	t.Helper()
	res, err := w.learning.BeginAttempt(l.ctx, &v1.BeginAttemptRequest{ProfileId: profile, IdempotencyKey: uuid.NewString(),
		Start: &v1.BeginAttemptRequest_ChoiceId{ChoiceId: w.choiceOf(t, profile, numbers, task)}, ScreenLanguage: screen})
	if err != nil {
		t.Fatalf("BeginAttempt %s in %q: %v", task, screen, err)
	}
	return res.GetAttempt()
}

// beginOn begins an attempt of the task on the profile by a new choice, on a
// screen in the language screen.
func (w *world) beginOn(t *testing.T, l learner, profile, task, screen string) *v1.AttemptStart {
	t.Helper()
	res, err := w.learning.BeginAttempt(l.ctx, &v1.BeginAttemptRequest{ProfileId: profile, IdempotencyKey: uuid.NewString(),
		Start: &v1.BeginAttemptRequest_ChoiceId{ChoiceId: w.choice(t, profile, task)}, ScreenLanguage: screen})
	if err != nil {
		t.Fatalf("BeginAttempt %s in %q: %v", task, screen, err)
	}
	return res.GetAttempt()
}

// statementOf is the first text of the statement of the open view of a task.
func statementOf(t *testing.T, view *v1.OpenView) string {
	t.Helper()
	var task struct {
		Statement []struct {
			Text string `json:"text"`
		} `json:"statement"`
	}
	if err := json.Unmarshal(view.GetJson(), &task); err != nil || len(task.Statement) == 0 {
		t.Fatalf("the open view %s: %v", view.GetJson(), err)
	}
	return task.Statement[0].Text
}

// A task comes in the text language that the screen finds among the module's
// languages, else in its explanation language: its open view, which names the
// language, and its answer options, in the same order in every language. A
// later request on the attempt names that language, taps an option of it, and
// gets its answer in it, judged by the option's place; what api keeps is the
// base's, which an attempt read in another language gives in that one.
func TestATaskSpeaksTheLanguageOfTheScreen(t *testing.T) {
	t.Parallel()

	w := translatedWorldOf(t, gate(t, "", config.RungFull), nil)
	l := w.learner(t)
	english := map[string]string{"три и четыре": "three and four", "пять": "five", "шесть": "six"}
	for screen, want := range map[string]string{"ru-RU": "ru", "ru": "ru", "": "en", "de": "en"} {
		start := w.beginOn(t, l, l.child, "pick", screen)
		if start.GetTask().GetTextLanguage() != want {
			t.Errorf("the text language on a screen in %q = %q, want %s", screen, start.GetTask().GetTextLanguage(), want)
		}
		russian := strings.HasPrefix(statementOf(t, start.GetTask()), "Что больше")
		if russian != (want == "ru") {
			t.Errorf("the statement on a screen in %q = %q", screen, statementOf(t, start.GetTask()))
		}
		if want == "ru" {
			var said []string
			for _, o := range start.GetAnswerOptions() {
				said = append(said, english[o])
			}
			if len(said) != 3 || slices.Contains(said, "") {
				t.Errorf("the answer options in Russian = %q", start.GetAnswerOptions())
			}
		}
	}
	_, err := w.learning.BeginAttempt(l.ctx, &v1.BeginAttemptRequest{ProfileId: l.child, IdempotencyKey: uuid.NewString(),
		Start: &v1.BeginAttemptRequest_ChoiceId{ChoiceId: w.choice(t, l.child, "pick")}, ScreenLanguage: "ru_RU"})
	refusedAs(t, err, connect.CodeInvalidArgument, v1.Cause_CAUSE_UNSPECIFIED)

	a := w.beginOn(t, l, l.child, "pick", "ru").GetAttemptId()
	submit := func(language, value string) (*v1.SubmitWorkResponse, error) {
		return w.attempts.SubmitWork(l.ctx, &v1.SubmitWorkRequest{ProfileId: l.child, AttemptId: a, IdempotencyKey: uuid.NewString(),
			TappedChoices: []*v1.TappedChoice{tap(1, 1, value)}, TextLanguage: language})
	}
	_, err = submit("ru__", "пять")
	refusedAs(t, err, connect.CodeInvalidArgument, v1.Cause_CAUSE_UNSPECIFIED)

	key := uuid.NewString()
	wrong := &v1.SubmitWorkRequest{ProfileId: l.child, AttemptId: a, IdempotencyKey: key,
		TappedChoices: []*v1.TappedChoice{tap(1, 1, "пять")}, TextLanguage: "ru"}
	res, err := w.attempts.SubmitWork(l.ctx, wrong)
	if err != nil {
		t.Fatal(err)
	}
	if verdicts(res) != "not_yet[not_yet пять]" || res.GetLastAnswer().GetRemovedOption() != "пять" ||
		!sameSet(res.GetLastAnswer().GetAnswerOptions(), "три и четыре", "шесть") {
		t.Errorf("a wrong option in Russian = %s, last answer %v", verdicts(res), res.GetLastAnswer())
	}
	again, err := w.attempts.SubmitWork(l.ctx, wrong)
	if err != nil || verdicts(again) != verdicts(res) || again.GetLastAnswer().GetRemovedOption() != "пять" {
		t.Errorf("the repeat = %v, %v; want the answer in Russian again", again, err)
	}

	// The open attempt reads what api keeps in the language of each screen.
	for screen, want := range map[string]string{"ru": "пять", "en": "five"} {
		open, err := w.learning.GetOpenAttempt(l.ctx, &v1.GetOpenAttemptRequest{ProfileId: l.child, AttemptId: a, ScreenLanguage: screen})
		if err != nil {
			t.Fatal(err)
		}
		o := open.GetAttempt()
		if got := o.GetItems()[0].GetAnswerSlots()[0].GetValue(); got != want || o.GetLastAnswer().GetRemovedOption() != want ||
			o.GetStart().GetTask().GetTextLanguage() != screen {
			t.Errorf("the open attempt in %s: the value %q, removed %q, language %q; want %q", screen, got,
				o.GetLastAnswer().GetRemovedOption(), o.GetStart().GetTask().GetTextLanguage(), want)
		}
		if screen == "ru" && o.GetRung().GetWords() != "Посмотри на оба числа, прежде чем выбрать." {
			t.Errorf("the rung's fallback text in Russian = %q, want the trap's advice in Russian", o.GetRung().GetWords())
		}
	}
	hint, err := w.attempts.GetHint(l.ctx, &v1.GetHintRequest{ProfileId: l.child, AttemptId: a, TextLanguage: "ru"})
	if err != nil || hint.GetRung().GetWords() != "Посмотри на оба числа, прежде чем выбрать." {
		t.Errorf("the hint in Russian = %v, %v", hint, err)
	}

	solved, err := submit("ru", "три и четыре")
	if err != nil {
		t.Fatal(err)
	}
	if verdicts(solved) != "correct[correct три и четыре]" || len(solved.GetSolved().GetKeys()) != 1 ||
		solved.GetSolved().GetKeys()[0].GetKey() != "три и четыре" || !strings.Contains(string(solved.GetSolved().GetSolution()), "7 больше 5") {
		t.Errorf("the correct option in Russian = %s, solved %v", verdicts(solved), solved.GetSolved())
	}

	// A trap found twice repeats in the progress, described in the language of
	// the adult's screen.
	b := w.beginOn(t, l, l.child, "pick", "ru").GetAttemptId()
	for _, value := range []string{"пять", "три и четыре"} {
		if _, err := w.attempts.SubmitWork(l.ctx, &v1.SubmitWorkRequest{ProfileId: l.child, AttemptId: b, IdempotencyKey: uuid.NewString(),
			TappedChoices: []*v1.TappedChoice{tap(1, 1, value)}, TextLanguage: "ru"}); err != nil {
			t.Fatal(err)
		}
	}
	for screen, want := range map[string]string{"ru": "Выбрал первое увиденное число, а не большее.", "": "Chose the first number seen, not the greater one."} {
		page, err := w.progress.GetProgress(l.ctx, &v1.GetProgressRequest{ProfileId: l.child, ScreenLanguage: screen})
		if err != nil {
			t.Fatal(err)
		}
		if traps := page.GetRepeatingTraps(); len(traps) != 1 || traps[0].GetDescription() != want {
			t.Errorf("the traps that repeat on a screen in %q = %v; want %q", screen, traps, want)
		}
		abilities, err := w.progress.GetAbilityProfile(l.ctx, &v1.GetAbilityProfileRequest{ProfileId: l.child, Action: v1.Action_ACTION_ADULT,
			TimeZone: "UTC", ScreenLanguage: screen})
		if err != nil {
			t.Fatal(err)
		}
		for _, a := range abilities.GetAbilities() {
			if trap := a.GetHardestTrap(); trap != nil && trap.GetDescription() != want {
				t.Errorf("the hardest trap on a screen in %q = %v; want %q", screen, trap, want)
			}
		}
	}
}

// sameSet says whether got holds the values want, in any order.
func sameSet(got []string, want ...string) bool {
	return len(got) == len(want) && !slices.ContainsFunc(want, func(v string) bool { return !slices.Contains(got, v) })
}

// Without AI the third rung is the simpler case behind the platform's lead-in,
// both in the text language of each request, whichever way the words are
// asked; the third rung of an item with no simpler case has no lead-in.
func TestTheSimplerCaseIsLedInInTheTextLanguage(t *testing.T) {
	t.Parallel()

	const (
		russian = "Сначала попробуй похожую задачу попроще: Что больше, два десятка или один десяток?"
		lead    = "Сначала попробуй"
	)
	w := translatedWorldOf(t, gate(t, "", config.RungFull), nil)
	l := w.learner(t)
	submit := func(attempt string, first, second string) {
		t.Helper()
		if _, err := w.attempts.SubmitWork(l.ctx, &v1.SubmitWorkRequest{ProfileId: l.child, AttemptId: attempt, IdempotencyKey: uuid.NewString(),
			TappedChoices: []*v1.TappedChoice{tap(1, 1, first), tap(2, 1, second)}, TextLanguage: "ru"}); err != nil {
			t.Fatal(err)
		}
	}
	a := w.beginOn(t, l, l.child, "pairs", "ru").GetAttemptId()
	for range 3 {
		submit(a, "12", "30")
	}
	// Each submission keeps the language the task was read in.
	var languages []string
	if err := w.pool.QueryRow(t.Context(), `SELECT array_agg(text_language) FROM submissions WHERE attempt_id = $1`, a).Scan(&languages); err != nil ||
		!slices.Equal(languages, []string{"ru", "ru", "ru"}) {
		t.Errorf("the languages of the submissions = %q, %v; want Russian three times", languages, err)
	}
	wrong := int32(3)
	words, err := w.attempts.GetRungWords(l.ctx, &v1.GetRungWordsRequest{ProfileId: l.child, AttemptId: a,
		IdempotencyKey: uuid.NewString(), WrongAnswers: &wrong, TextLanguage: "ru"})
	if err != nil || words.GetRung() != 3 || words.GetWords() != russian {
		t.Errorf("the third rung's words in Russian = %v, %v; want %q", words, err, russian)
	}
	// The attempt keeps them in Russian; each request reads them in its own language.
	for language, want := range map[string]string{"ru": russian, "en": simplerCase} {
		hint, err := w.attempts.GetHint(l.ctx, &v1.GetHintRequest{ProfileId: l.child, AttemptId: a, TextLanguage: language})
		if err != nil || hint.GetRung().GetWords() != want {
			t.Errorf("the hint in %s = %v, %v; want %q", language, hint, err, want)
		}
		open, err := w.learning.GetOpenAttempt(l.ctx, &v1.GetOpenAttemptRequest{ProfileId: l.child, AttemptId: a, ScreenLanguage: language})
		if err != nil || open.GetAttempt().GetRung().GetWords() != want {
			t.Errorf("the open attempt's rung in %s = %v, %v; want %q", language, open.GetAttempt().GetRung(), err, want)
		}
	}

	b := w.beginOn(t, l, l.child, "pairs", "ru").GetAttemptId()
	for range 3 {
		submit(b, "21", "13")
	}
	hint, err := w.attempts.GetHint(l.ctx, &v1.GetHintRequest{ProfileId: l.child, AttemptId: b, TextLanguage: "ru"})
	if err != nil || !cyrillic(hint.GetRung().GetWords()) || strings.Contains(hint.GetRung().GetWords(), lead) {
		t.Errorf("the third rung of an item with no simpler case = %v, %v; want the second's text with no lead-in", hint, err)
	}
}

// The leading question a hint gives comes in the text language of the request,
// and so do the lessons: their titles in the list, and the open view of the
// lesson a run leads.
func TestAHintAndALessonSpeakTheLanguageOfTheScreen(t *testing.T) {
	t.Parallel()

	w := translatedWorldOf(t, gate(t, "", config.RungFull), nil)
	l := w.learner(t)
	a := w.beginOn(t, l, l.child, "pick", "ru").GetAttemptId()
	hint, err := w.attempts.GetHint(l.ctx, &v1.GetHintRequest{ProfileId: l.child, AttemptId: a, TextLanguage: "ru"})
	if err != nil || hint.GetLeadingQuestion() != "Что получится, если сложить первые два числа?" {
		t.Errorf("the leading question in Russian = %v, %v", hint, err)
	}
	_, err = w.attempts.GetHint(l.ctx, &v1.GetHintRequest{ProfileId: l.child, AttemptId: a, TextLanguage: "-"})
	refusedAs(t, err, connect.CodeInvalidArgument, v1.Cause_CAUSE_UNSPECIFIED)

	lessons, err := w.learning.ListLessons(l.ctx, &v1.ListLessonsRequest{ProfileId: l.child, ModuleId: module, ScreenLanguage: "ru"})
	if err != nil {
		t.Fatal(err)
	}
	var titles []string
	for _, lesson := range lessons.GetLessons() {
		titles = append(titles, lesson.GetTitle())
	}
	if !slices.Contains(titles, "Выбираем и складываем") {
		t.Errorf("the lessons in Russian = %q", titles)
	}
	_, err = w.learning.ListLessons(l.ctx, &v1.ListLessonsRequest{ProfileId: l.child, ModuleId: module, ScreenLanguage: "ru ru"})
	refusedAs(t, err, connect.CodeInvalidArgument, v1.Cause_CAUSE_UNSPECIFIED)

	opened, err := w.learning.OpenLesson(l.ctx, &v1.OpenLessonRequest{ProfileId: l.child, ChoiceId: w.lessonChoice(t, l.child, "basics"),
		ScreenLanguage: "ru"})
	if err != nil {
		t.Fatal(err)
	}
	run := opened.GetRun()
	if run.GetLesson().GetTextLanguage() != "ru" || !strings.Contains(string(run.GetLesson().GetJson()), "Выбираем и складываем") {
		t.Errorf("the lesson in Russian = %s, %q", run.GetLesson().GetJson(), run.GetLesson().GetTextLanguage())
	}
	again, err := w.learning.GetLessonRun(l.ctx, &v1.GetLessonRunRequest{ProfileId: l.child, LessonRunId: run.GetLessonRunId()})
	if err != nil || again.GetRun().GetLesson().GetTextLanguage() != "en" || !strings.Contains(string(again.GetRun().GetLesson().GetJson()), "Choosing and adding") {
		t.Errorf("the run read again on a screen of no language = %v, %v; want the lesson in English", again, err)
	}
	_, err = w.learning.OpenLesson(l.ctx, &v1.OpenLessonRequest{ProfileId: l.child, ChoiceId: w.lessonChoice(t, l.child, "basics"), ScreenLanguage: "_"})
	refusedAs(t, err, connect.CodeInvalidArgument, v1.Cause_CAUSE_UNSPECIFIED)
	_, err = w.learning.GetLessonRun(l.ctx, &v1.GetLessonRunRequest{ProfileId: l.child, LessonRunId: run.GetLessonRunId(), ScreenLanguage: "_"})
	refusedAs(t, err, connect.CodeInvalidArgument, v1.Cause_CAUSE_UNSPECIFIED)
	_, err = w.learning.GetOpenAttempt(l.ctx, &v1.GetOpenAttemptRequest{ProfileId: l.child, AttemptId: a, ScreenLanguage: "_"})
	refusedAs(t, err, connect.CodeInvalidArgument, v1.Cause_CAUSE_UNSPECIFIED)
	_, err = w.progress.GetProgress(l.ctx, &v1.GetProgressRequest{ProfileId: l.child, ScreenLanguage: "_"})
	refusedAs(t, err, connect.CodeInvalidArgument, v1.Cause_CAUSE_UNSPECIFIED)
	_, err = w.progress.GetAbilityProfile(l.ctx, &v1.GetAbilityProfileRequest{ProfileId: l.child, ScreenLanguage: "_"})
	refusedAs(t, err, connect.CodeInvalidArgument, v1.Cause_CAUSE_UNSPECIFIED)
	_, err = w.progress.GetAbilityProfile(l.ctx, &v1.GetAbilityProfileRequest{ProfileId: l.child, Action: v1.Action_ACTION_ADULT,
		TimeZone: "UTC", ScreenLanguage: "_"})
	refusedAs(t, err, connect.CodeInvalidArgument, v1.Cause_CAUSE_UNSPECIFIED)
}

// The tutor's words on a task of a module are asked in the text language of the
// request, which goes to AI as their language, and are held by its form: the
// stub words them in Russian, and they pass. A value AI read is judged by the
// units of that language, and the task solved comes in it.
func TestTheTutorSpeaksTheTextLanguage(t *testing.T) {
	t.Parallel()

	g := stubGate(t)
	w := translatedWorldOf(t, g, []learning.Option{learning.WithTutor(tutorstub.New(g))})
	l := w.learner(t)
	start := w.beginOn(t, l, l.adult, "apples", "ru")
	a := start.GetAttemptId()
	submit := func(width, height int) *v1.SubmitWorkResponse {
		t.Helper()
		res, err := w.attempts.SubmitWork(l.ctx, &v1.SubmitWorkRequest{ProfileId: l.adult, AttemptId: a,
			IdempotencyKey: uuid.NewString(), Work: sheet(pngOf(t, width, height)), TextLanguage: "ru"})
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	if res := submit(10, 40); !strings.HasPrefix(verdicts(res), "not_yet") {
		t.Fatalf("a tall crop = %s; want not yet", verdicts(res))
	}
	wrong := int32(1)
	words, err := w.attempts.GetRungWords(l.ctx, &v1.GetRungWordsRequest{ProfileId: l.adult, AttemptId: a,
		IdempotencyKey: uuid.NewString(), WrongAnswers: &wrong, Work: sheet(pngOf(t, 10, 40)), TextLanguage: "ru"})
	if err != nil || !cyrillic(words.GetWords()) || words.GetOutcome() != nil {
		t.Errorf("the rung's words in Russian = %v, %v; want the stub's question in Russian", words, err)
	}
	other, err := w.attempts.ExplainDifferently(l.ctx, &v1.ExplainDifferentlyRequest{ProfileId: l.adult, AttemptId: a,
		IdempotencyKey: uuid.NewString(), WrongAnswers: &wrong, TextLanguage: "ru"})
	if err != nil || !cyrillic(other.GetWords()) || other.GetWords() == words.GetWords() {
		t.Errorf("explained differently in Russian = %v, %v", other, err)
	}
	raised, err := w.attempts.RaiseRung(l.ctx, &v1.RaiseRungRequest{ProfileId: l.adult, AttemptId: a,
		IdempotencyKey: uuid.NewString(), Rung: 1, TextLanguage: "ru"})
	if err != nil || !cyrillic(raised.GetWords()) {
		t.Errorf("more hint in Russian = %v, %v", raised, err)
	}
	asked, err := w.attempts.AskTutor(l.ctx, &v1.AskTutorRequest{ProfileId: l.adult, AttemptId: a, IdempotencyKey: uuid.NewString(),
		Question: "Как начать?", Work: sheet(pngOf(t, 10, 40)), TextLanguage: "ru"})
	if err != nil || !cyrillic(asked.GetWords()) {
		t.Errorf("a question in Russian = %v, %v", asked, err)
	}
	solved := submit(40, 10)
	if verdicts(solved) != "correct[correct 7]" || !strings.Contains(string(solved.GetSolved().GetSolution()), "у Ани 7 яблок") {
		t.Errorf("a wide crop in Russian = %s, solved %v", verdicts(solved), solved.GetSolved())
	}
	praise, err := w.attempts.GetCorrectAnswerWords(l.ctx, &v1.GetCorrectAnswerWordsRequest{ProfileId: l.adult, AttemptId: a,
		IdempotencyKey: uuid.NewString(), Work: sheet(pngOf(t, 40, 10)), TextLanguage: "ru"})
	if err != nil || !cyrillic(praise.GetWords()) {
		t.Errorf("the words after a correct answer in Russian = %v, %v", praise, err)
	}
	for name, err := range map[string]error{
		"words": func() error {
			_, err := w.attempts.GetRungWords(l.ctx, &v1.GetRungWordsRequest{ProfileId: l.adult, AttemptId: a, IdempotencyKey: uuid.NewString(), TextLanguage: "_"})
			return err
		}(),
		"explain": func() error {
			_, err := w.attempts.ExplainDifferently(l.ctx, &v1.ExplainDifferentlyRequest{ProfileId: l.adult, AttemptId: a, IdempotencyKey: uuid.NewString(), TextLanguage: "_"})
			return err
		}(),
		"raise": func() error {
			_, err := w.attempts.RaiseRung(l.ctx, &v1.RaiseRungRequest{ProfileId: l.adult, AttemptId: a, IdempotencyKey: uuid.NewString(), TextLanguage: "_"})
			return err
		}(),
		"correct": func() error {
			_, err := w.attempts.GetCorrectAnswerWords(l.ctx, &v1.GetCorrectAnswerWordsRequest{ProfileId: l.adult, AttemptId: a, IdempotencyKey: uuid.NewString(), TextLanguage: "_"})
			return err
		}(),
		"ask": func() error {
			_, err := w.attempts.AskTutor(l.ctx, &v1.AskTutorRequest{ProfileId: l.adult, AttemptId: a, IdempotencyKey: uuid.NewString(), Question: "?", TextLanguage: "_"})
			return err
		}(),
		"grown-up": func() error {
			_, err := w.attempts.AskGrownUp(l.ctx, &v1.AskGrownUpRequest{ProfileId: l.adult, AttemptId: a, IdempotencyKey: uuid.NewString(), TextLanguage: "_"})
			return err
		}(),
	} {
		if connect.CodeOf(err) != connect.CodeInvalidArgument {
			t.Errorf("%s with a text language of no tag = %v; want invalid_argument", name, err)
		}
	}
}

// cyrillic says whether words are written, and in Cyrillic letters.
func cyrillic(words string) bool {
	return words != "" && strings.ContainsFunc(words, func(r rune) bool { return r >= 'а' && r <= 'я' })
}

// A repeat of a submission gets the answer api keeps, in the base, once api no
// longer reads the attempt's package, and fails when the attempt cannot be held
// again or its package does not hold its task.
func TestARepeatOfASubmissionReadsItsAttemptAgain(t *testing.T) {
	t.Parallel()

	g := gate(t, "", config.RungFull)
	w := translatedWorldOf(t, g, nil)
	l := w.learner(t)
	a := w.beginOn(t, l, l.child, "pick", "ru").GetAttemptId()
	wrong := &v1.SubmitWorkRequest{ProfileId: l.child, AttemptId: a, IdempotencyKey: uuid.NewString(),
		TappedChoices: []*v1.TappedChoice{tap(1, 1, "пять")}, TextLanguage: "ru"}
	if _, err := w.attempts.SubmitWork(l.ctx, wrong); err != nil {
		t.Fatal(err)
	}

	down := &world{pool: w.pool, rights: w.rights, signin: w.signin, clock: w.clock, log: &lockedBuffer{}, connected: w.connected}
	down.serve(t, w.set, g, nil, func(p *pgxpool.Pool) rpc.DB { return &failing{Pool: p, failOn: "AND id = $2 FOR UPDATE"} })
	if _, err := down.attempts.SubmitWork(l.ctx, wrong); err == nil {
		t.Error("a repeat whose attempt cannot be held: nil error")
	}

	built(t)
	gone := w.released(t, packagestest.Set(t, packagestest.Entry{Pkg: current, Release: "v0.2.0"}), g, nil)
	again, err := gone.attempts.SubmitWork(l.ctx, wrong)
	if err != nil || verdicts(again) != "not_yet[not_yet five]" {
		t.Errorf("the repeat on a package gone = %s, %v; want the answer kept, in the base", verdicts(again), err)
	}

	w.exec(t, `UPDATE attempts SET task_id = 'gone' WHERE id = $1`, a)
	if _, err := w.attempts.SubmitWork(l.ctx, wrong); err == nil {
		t.Error("a repeat on a task its package does not hold: nil error")
	}
}

// A numeric option stands as its language writes the number, a comma for the
// point in Russian and a minus sign below zero in every language, and a tap on
// it is judged by the number; the answer, the last one removed and the keys of
// the task solved are written so too, while api keeps the number as the
// module has it.
func TestANumberIsTappedAsItsLanguageWritesIt(t *testing.T) {
	t.Parallel()

	w := numbersWorld(t)
	l := w.learner(t)
	for _, tc := range []struct {
		task, screen  string
		options       []string
		wrong, right  string
		keptWrong, of string
	}{
		{"ribbon", "ru", []string{"0,5", "1,5", "15"}, "0,5", "1,5", "0.5", "1.5"},
		{"ribbon", "en", []string{"0.5", "1.5", "15"}, "0.5", "1.5", "0.5", "1.5"},
		{"frost", "ru", []string{"−4", "4", "−10"}, "−10", "−4", "-10", "-4"},
		{"frost", "en", []string{"−4", "4", "−10"}, "−10", "−4", "-10", "-4"},
	} {
		start := w.beginNumber(t, l, l.child, tc.task, tc.screen)
		if !sameSet(start.GetAnswerOptions(), tc.options...) {
			t.Errorf("%s in %s: the options = %q, want %q", tc.task, tc.screen, start.GetAnswerOptions(), tc.options)
		}
		submit := func(value string) *v1.SubmitWorkResponse {
			t.Helper()
			res, err := w.attempts.SubmitWork(l.ctx, &v1.SubmitWorkRequest{ProfileId: l.child, AttemptId: start.GetAttemptId(),
				IdempotencyKey: uuid.NewString(), TappedChoices: []*v1.TappedChoice{tap(1, 1, value)}, TextLanguage: tc.screen})
			if err != nil {
				t.Fatalf("%s in %s: a tap on %q: %v", tc.task, tc.screen, value, err)
			}
			return res
		}
		wrong := submit(tc.wrong)
		if verdicts(wrong) != "not_yet[not_yet "+tc.wrong+"]" || wrong.GetLastAnswer().GetRemovedOption() != tc.wrong {
			t.Errorf("%s in %s: a wrong option = %s, removed %q", tc.task, tc.screen, verdicts(wrong), wrong.GetLastAnswer().GetRemovedOption())
		}
		if got := w.keptValue(t, start.GetAttemptId()); got != tc.keptWrong {
			t.Errorf("%s in %s: api keeps %q, want the module's %q", tc.task, tc.screen, got, tc.keptWrong)
		}
		solved := submit(tc.right)
		if verdicts(solved) != "correct[correct "+tc.right+"]" || len(solved.GetSolved().GetKeys()) != 1 ||
			solved.GetSolved().GetKeys()[0].GetKey() != tc.right {
			t.Errorf("%s in %s: the key = %s, solved %v, want %q", tc.task, tc.screen, verdicts(solved), solved.GetSolved().GetKeys(), tc.right)
		}
		if got := w.keptValue(t, start.GetAttemptId()); got != tc.of {
			t.Errorf("%s in %s: api keeps %q, want the module's %q", tc.task, tc.screen, got, tc.of)
		}
	}
}

// keptValue is the value of the first slot of the last submission of the
// attempt, as the database keeps it.
func (w *world) keptValue(t *testing.T, attempt string) string {
	t.Helper()
	var answer []byte
	if err := w.pool.QueryRow(t.Context(), `SELECT answer FROM submissions WHERE attempt_id = $1 ORDER BY number DESC LIMIT 1`, attempt).
		Scan(&answer); err != nil {
		t.Fatal(err)
	}
	res := &v1.SubmitWorkResponse{}
	if err := proto.Unmarshal(answer, res); err != nil || len(res.GetItems()) == 0 || len(res.GetItems()[0].GetAnswerSlots()) == 0 {
		t.Fatalf("the answer api keeps = %v, %v; want one slot", res, err)
	}
	return res.GetItems()[0].GetAnswerSlots()[0].GetValue()
}

// Two readers agree on a decimal fraction that one writes with a comma and the
// other with a point, and the answer is judged so; the tutor's words in Russian
// that hold the key with a comma leak it, and the fallback text stands for them.
func TestADecimalCommaIsReadAndKeptFromTheLearner(t *testing.T) {
	t.Parallel()

	ts, rs := &tellers{}, &readers{}
	w := numbersWorld(t, learning.WithWords(ts.tell), learning.WithReader(rs.read))
	l := w.learner(t)
	a := w.beginNumber(t, l, l.adult, "ribbon", "ru").GetAttemptId()
	submit := func(first, second string) *v1.SubmitWorkResponse {
		t.Helper()
		rs.give(answered(read(first), read(second)))
		res, err := w.attempts.SubmitWork(l.ctx, &v1.SubmitWorkRequest{ProfileId: l.adult, AttemptId: a,
			IdempotencyKey: uuid.NewString(), Work: sheet(crop(t)), TextLanguage: "ru"})
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	if res := submit("0,5 м", "0.5 м"); !strings.HasPrefix(verdicts(res), "not_yet[not_yet ") {
		t.Fatalf("half a metre = %s, want not yet", verdicts(res))
	}
	ts.say("Не 1,5 ли это?", &observationv1.CropBox{Ymin: 1, Xmin: 2, Ymax: 3, Xmax: 4})
	wrong := int32(1)
	before := len(w.log.String())
	words, err := w.attempts.GetRungWords(l.ctx, &v1.GetRungWordsRequest{ProfileId: l.adult, AttemptId: a,
		IdempotencyKey: uuid.NewString(), WrongAnswers: &wrong, Work: sheet(crop(t)), TextLanguage: "ru"})
	if err != nil || !cyrillic(words.GetWords()) || strings.Contains(words.GetWords(), "1,5") || len(words.GetMarks()) != 0 {
		t.Errorf("the words that leak = %v, %v; want the fallback text in Russian and no mark", words, err)
	}
	if line := w.log.String()[before:]; !strings.Contains(line, `"words_check":"leak"`) {
		t.Errorf("the request's line = %s, want the check leak", line)
	}
	if res := submit("1,5 м", "1.5 м"); !strings.HasPrefix(verdicts(res), "correct[correct ") || res.GetSolved().GetKeys()[0].GetKey() != "1,5" {
		t.Errorf("a metre and a half = %s, solved %v", verdicts(res), res.GetSolved())
	}
}
