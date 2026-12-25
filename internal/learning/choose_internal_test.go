package learning

import (
	"slices"
	"testing"
	"time"

	"github.com/altnovatrail/engine"
	learnermodel "github.com/altnovatrail/learner-model"
	"github.com/altnovatrail/module-kit/modulepackage"
	v1 "github.com/altnovatrail/spec/contracts/novatrail/api/v1"
	"github.com/altnovatrail/spec/types/formatv0"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/altnovatrail/api/internal/admission"
	"github.com/altnovatrail/api/internal/config"
	"github.com/altnovatrail/api/internal/packages/packagestest"
	"github.com/altnovatrail/api/internal/store"
)

// A skill of a package before is named as the current version names it: kept,
// replaced by its retired skill's replacements, or dropped when the graph knows
// it not or the module has no current version.
func TestASkillOfAPackageBeforeIsTranslated(t *testing.T) {
	t.Parallel()

	graphs := learnermodel.Graphs{
		"example/m": {Current: true, Graph: learnermodel.Graph{
			Skills:  []learnermodel.Skill{{ID: "example/m/skill/a"}, {ID: "example/m/skill/c"}, {ID: "example/m/skill/d"}},
			Retired: []learnermodel.RetiredSkill{{ID: "example/m/skill/b", ReplacedBy: []string{"example/m/skill/c", "example/m/skill/d"}}},
		}},
		"example/gone": {},
	}
	got := translated(graphs, []string{"example/m/skill/a", "example/m/skill/b", "example/m/skill/x", "example/gone/skill/y", "example/none/skill/z"})
	if want := []string{"example/m/skill/a", "example/m/skill/c", "example/m/skill/d"}; !slices.Equal(got, want) {
		t.Errorf("translated = %v, want %v", got, want)
	}
}

// The result on a skill is of the items it is primary in — an item's own
// skills taking the place of the task's —: how many got a first verdict, how
// many right, and whether the solution was shown; no evidence, or evidence that
// does not decode, gives none.
func TestTheResultOnASkillIsOfItsItems(t *testing.T) {
	t.Parallel()

	graphs := learnermodel.Graphs{"example/m": {Current: true, Graph: learnermodel.Graph{
		Skills: []learnermodel.Skill{{ID: "example/m/skill/a"}, {ID: "example/m/skill/b"}},
	}}}
	e := learnermodel.Evidence{Kind: learnermodel.EvidenceKind, Outcome: learnermodel.Outcome{Kind: learnermodel.OutcomeSolutionShown},
		Task: learnermodel.Task{ID: "example/m/task/t", Difficulty: 1, Band: learnermodel.BandRef{Place: 1, ID: "b"},
			Primary: []string{"example/m/skill/a"}, KeyProvenance: learnermodel.ProvenanceAuthor, SkillTagsProvenance: learnermodel.ProvenanceAuthor,
			Items: []learnermodel.TaskItem{
				{Place: 1, Slots: []learnermodel.Slot{{Check: learnermodel.CheckKindNumber}}},
				{Place: 2, Slots: []learnermodel.Slot{{Check: learnermodel.CheckKindNumber}}},
				{Place: 3, OwnSkills: true, Primary: []string{"example/m/skill/b"}, Slots: []learnermodel.Slot{{Check: learnermodel.CheckKindNumber}}},
			}},
		StartBand: learnermodel.BandRef{Place: 1, ID: "b"},
		Items: []learnermodel.ItemAnswer{
			{Place: 1, Submitted: true, FirstVerdict: learnermodel.VerdictCorrect, HasFirstVerdict: true},
			{Place: 2, Submitted: true, FirstVerdict: learnermodel.VerdictNotYet, HasFirstVerdict: true},
			{Place: 3},
		}}
	data, err := learnermodel.EncodeEvidence(e)
	if err != nil {
		t.Fatal(err)
	}
	got := tallyOf(store.ClosedAttempt{Evidence: data}, graphs).results()
	if len(got) != 2 || got[0].Skill != "example/m/skill/a" || got[0].Answered != 2 || got[0].FirstRight != 1 || !got[0].SolutionShown ||
		got[1].Skill != "example/m/skill/b" || got[1].Answered != 0 {
		t.Errorf("results = %+v", got)
	}
	if none := tallyOf(store.ClosedAttempt{}, graphs).results(); none != nil {
		t.Errorf("the results of no evidence = %+v", none)
	}
	if none := tallyOf(store.ClosedAttempt{Evidence: []byte{0xff}}, graphs).results(); none != nil {
		t.Errorf("the results of evidence that does not decode = %+v", none)
	}
}

// The pool holds the tasks a beginning takes, with the traps of their items,
// and says when AI that is not admitted left one out; a choice a close gave
// again is it, or nothing to give.
func TestThePoolIsWhatABeginningTakes(t *testing.T) {
	t.Parallel()

	pkg := packagestest.OwnEdited(t, "choices", "1.0.0", packagestest.Written)
	g := noAI(t)
	s := &Service{admits: gateTutor{g}}
	m, narrowed, err := s.candidates(pkg, learnermodel.Graph{}, formatv0.AgeCategoryUnder13, "", true)
	if err != nil {
		t.Fatal(err)
	}
	var pool []string
	for _, c := range m.Pool {
		pool = append(pool, c.Task.ID)
	}
	if want := []string{"example/choices/task/greater", "example/choices/task/pairs", "example/choices/task/pick"}; !slices.Equal(pool, want) || !narrowed {
		t.Errorf("the pool = %v (narrowed %v), want the tasks a tap checks, and the handwriting left out", pool, narrowed)
	}
	for _, c := range m.Pool {
		if c.Task.ID == "example/choices/task/pairs" && (len(c.Traps) != 1 || c.Traps[0].Place != 1 || c.Traps[0].Traps[0] != "example/choices/trap/first-seen") {
			t.Errorf("the traps of pairs = %+v", c.Traps)
		}
	}
	if len(m.Lessons) != 1 || m.Lessons[0].ID != "example/choices/lesson/basics" || len(m.Lessons[0].Tasks) != 2 {
		t.Errorf("the lessons = %+v, want basics alone: grown is the adult's, telling begins nothing", m.Lessons)
	}
	if c := madeChoice(store.MadeChoice{}, false); c != nil {
		t.Errorf("no choice given = %v, want none", c)
	}
	if c := madeChoice(store.MadeChoice{ID: "x", Kind: "nothing", NotAdmitted: true}, true); c.GetKind() != v1.ChoiceKind_CHOICE_KIND_NOTHING ||
		c.GetChoiceId() != "" || c.GetOutcome().GetCause() != v1.Cause_CAUSE_NOT_ADMITTED {
		t.Errorf("nothing given = %v, want nothing, no ID, with its outcome", c)
	}
	if c := madeChoice(store.MadeChoice{ID: "x", Kind: "lesson"}, true); c.GetKind() != v1.ChoiceKind_CHOICE_KIND_LESSON || c.GetChoiceId() != "x" {
		t.Errorf("a choice given = %v", c)
	}
}

// The pool goes by the route the request names: platform AI, which a deployment
// with no facts closes, leaves the tasks a tap checks and says so, and so does
// the own key of a provider whose models are not admitted; the adult's own key
// of Anthropic, which the stage "author" admits, gives the handwriting of a
// sheet too, and at the stage "full" none of it.
func TestThePoolGoesByTheRoute(t *testing.T) {
	t.Parallel()

	pkg := packagestest.OwnEdited(t, "choices", "1.0.0", packagestest.Written)
	for _, tc := range []struct {
		rung     string
		ownKey   string
		read     bool
		lessons  int
		narrowed bool
	}{
		{"author", "", false, 2, true},
		{"author", "openai", false, 2, true},
		{"author", "anthropic", true, 2, false},
		{"full", "anthropic", false, 2, true},
	} {
		s := &Service{admits: gateTutor{gateAt(t, tc.rung)}}
		m, narrowed, err := s.candidates(pkg, learnermodel.Graph{}, formatv0.AgeCategoryAdult, tc.ownKey, true)
		if err != nil {
			t.Fatal(err)
		}
		in := slices.ContainsFunc(m.Pool, func(c engine.Candidate) bool { return c.Task.ID == "example/choices/task/apples" })
		if in != tc.read {
			t.Errorf("the pool at %s by %q holds apples %v, want %v", tc.rung, tc.ownKey, in, tc.read)
		}
		// A number written in a zone, which AI does not read, is in no pool.
		if slices.ContainsFunc(m.Pool, func(c engine.Candidate) bool { return c.Task.ID == "example/choices/task/table" }) {
			t.Errorf("the pool at %s by %q holds table, of a zone", tc.rung, tc.ownKey)
		}
		if len(m.Lessons) != tc.lessons || narrowed != tc.narrowed {
			t.Errorf("the pool at %s by %q holds %d lessons, narrowed %v; want %d, %v", tc.rung, tc.ownKey,
				len(m.Lessons), narrowed, tc.lessons, tc.narrowed)
		}
	}
}

// noAI is the gate of a deployment that declares no facts, at the stage "full":
// no AI is admitted to read handwriting.
func noAI(t *testing.T) *admission.Gate {
	t.Helper()
	return gateAt(t, "full")
}

// gateAt is the gate of a deployment that declares no facts, at the stage rung,
// with the platform's key of Anthropic and the variables more: platform AI is closed, and at "author"
// an adult's own key of Anthropic is open.
func gateAt(t *testing.T, rung string, more ...string) *admission.Gate {
	t.Helper()
	cfg, err := config.AdmissionFrom(append([]string{"API_ADMISSION_RUNG=" + rung, "API_ANTHROPIC_KEY=sk-test", "API_READING_MODE=pair"}, more...))
	if err != nil {
		t.Fatal(err)
	}
	g, _, err := admission.Load(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return g
}

// Nothing to give says why only when the closed AI left a task out of the pool:
// "not admitted" — as a choice not admitted that keeps no cause —, "quota"
// with when the next family day begins, or "platform limit"; a choice no module
// of the engine holds has no package.
func TestNothingToGiveSaysWhyOnlyForAI(t *testing.T) {
	t.Parallel()

	next := time.Date(2026, 11, 13, 5, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		made  store.MadeChoice
		cause v1.Cause
	}{
		{store.MadeChoice{Kind: "nothing", NotAdmitted: true}, v1.Cause_CAUSE_NOT_ADMITTED},
		{store.MadeChoice{Kind: "nothing", NotAdmitted: true, Closed: store.NothingNotAdmitted}, v1.Cause_CAUSE_NOT_ADMITTED},
		{store.MadeChoice{Kind: "nothing", NotAdmitted: true, Closed: store.NothingQuota, NextDay: &next}, v1.Cause_CAUSE_QUOTA},
		{store.MadeChoice{Kind: "nothing", NotAdmitted: true, Closed: store.NothingPlatformLimit}, v1.Cause_CAUSE_PLATFORM_LIMIT},
	} {
		c := nothing(tc.made)
		if c.GetKind() != v1.ChoiceKind_CHOICE_KIND_NOTHING || c.GetOutcome().GetCause() != tc.cause ||
			(tc.cause == v1.Cause_CAUSE_QUOTA) != (c.GetOutcome().GetNextFamilyDay() != nil) {
			t.Errorf("nothing of %+v = %v, want %v", tc.made, c, tc.cause)
		}
	}
	if c := nothing(store.MadeChoice{Kind: "nothing"}); c.GetOutcome() != nil {
		t.Errorf("nothing for another reason = %v, want no outcome", c)
	}
	if cause, day := closedCause(true, &v1.Outcome{Cause: v1.Cause_CAUSE_QUOTA, NextFamilyDay: timestamppb.New(next)}); cause != store.NothingQuota || !day.Equal(next) {
		t.Errorf("the cause of a quota = %q, %v", cause, day)
	}
	if cause, _ := closedCause(false, nil); cause != store.NothingNotAdmitted {
		t.Errorf("the cause of no admission = %q", cause)
	}
	pkg := packagestest.Own(t, "choices")
	if got, _, _, _ := chosenIn([]*modulepackage.Package{pkg}, engine.Choice{Kind: engine.ChoiceTask, ID: "example/choices/task/none"}); got != nil {
		t.Error("a task the package has not was found")
	}
	if got, kind, local, skills := chosenIn([]*modulepackage.Package{pkg}, engine.Choice{Kind: engine.ChoiceLesson, ID: "example/choices/lesson/basics"}); got != pkg ||
		kind != "lesson" || local != "basics" || len(skills) != 2 {
		t.Errorf("the lesson chosen = %v %q %q %v", got != nil, kind, local, skills)
	}
}

// The next task segment of a run is its first task segment that has not ended
// and whose task is not stopped: an explanation is none, and a run past every
// task segment has none.
func TestTheNextTaskOfARunIsItsFirstNotEnded(t *testing.T) {
	t.Parallel()

	lesson := packagestest.Own(t, "choices").View.Lessons["basics"]
	for _, c := range []struct {
		segments runSegments
		want     formatv0.TaskID
		found    bool
	}{
		{runSegments{}, "pick", true},
		{runSegments{ended: []int{2}}, "pairs", true},
		{runSegments{ended: []int{4}}, "pick", true},
		{runSegments{ended: []int{2, 4}}, "", false},
		{runSegments{stopped: []int{2}}, "pairs", true},
		{runSegments{ended: []int{2}, stopped: []int{4}}, "", false},
	} {
		if got, found := nextTask(lesson, c.segments); got != c.want || found != c.found {
			t.Errorf("the next task after %v = %q (%v), want %q (%v)", c.segments, got, found, c.want, c.found)
		}
	}
}

// The lesson of a run that waits leaves the lessons of every module of the
// engine, and the others stay.
func TestTheLessonOfARunThatWaitsLeavesTheEngine(t *testing.T) {
	t.Parallel()

	in := engine.Input{Modules: []engine.Module{
		{Lessons: []engine.Lesson{{ID: "example/a/lesson/one"}, {ID: "example/a/lesson/two"}}},
		{Lessons: []engine.Lesson{{ID: "example/b/lesson/one"}}},
	}}
	withoutLesson(&in, "example/a/lesson/one")
	if l := in.Modules[0].Lessons; len(l) != 1 || l[0].ID != "example/a/lesson/two" || len(in.Modules[1].Lessons) != 1 {
		t.Errorf("the lessons = %+v, want all but example/a/lesson/one", in.Modules)
	}
}

// A choice toward the goal leads to the goal's area the engine got; one toward
// no goal is no choice, and a choice of any other reason leads to none.
func TestAChoiceTowardTheGoalNamesItsArea(t *testing.T) {
	t.Parallel()

	if got, err := goalItemOf(engine.Choice{Reason: engine.ReasonToGoal}, "numbers"); err != nil || got == nil || *got != (store.GoalItem{Area: "numbers"}) {
		t.Errorf("the item of a choice toward the goal = %+v, %v; want the area numbers", got, err)
	}
	if got, err := goalItemOf(engine.Choice{Reason: engine.ReasonToGoal}, ""); err == nil {
		t.Errorf("a choice toward no goal = %+v, want an error", got)
	}
	if got, err := goalItemOf(engine.Choice{Reason: engine.ReasonQueue}, "numbers"); err != nil || got != nil {
		t.Errorf("the item of a choice of the queue = %+v, %v; want none", got, err)
	}
}
