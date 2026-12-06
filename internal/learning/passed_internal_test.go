package learning

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/altnovatrail/engine"
	learnermodel "github.com/altnovatrail/learner-model"
	"github.com/altnovatrail/module-kit/modulepackage"
	v1 "github.com/altnovatrail/spec/contracts/novatrail/api/v1"
	"github.com/altnovatrail/spec/types/formatv0"
	"google.golang.org/protobuf/proto"

	"github.com/altnovatrail/api/internal/admission"
	"github.com/altnovatrail/api/internal/config"
	"github.com/altnovatrail/api/internal/packages/packagestest"
	"github.com/altnovatrail/api/internal/store"
)

// The skills of the module choices, by full ID.
const (
	comparing = "example/choices/skill/comparing"
	adding    = "example/choices/skill/adding"
)

// choicesGraphs is the graph of the module choices as the learner model has it.
var choicesGraphs = learnermodel.Graphs{"example/choices": {Current: true, Graph: learnermodel.Graph{
	Skills: []learnermodel.Skill{{ID: adding}, {ID: comparing}},
}}}

// closedOn is an attempt closed "correct" of the task of the module choices
// whose items, all on the skills primary, got the first verdicts given,
// VerdictUnspecified for none.
func closedOn(t *testing.T, task string, primary []string, verdicts ...learnermodel.Verdict) store.ClosedAttempt {
	t.Helper()
	e := learnermodel.Evidence{Kind: learnermodel.EvidenceKind, Outcome: learnermodel.Outcome{Kind: learnermodel.OutcomeFirstSubmission},
		Task: learnermodel.Task{ID: "example/choices/task/" + task, Difficulty: 1, Band: learnermodel.BandRef{Place: 1, ID: "b"},
			Primary: primary, KeyProvenance: learnermodel.ProvenanceAuthor, SkillTagsProvenance: learnermodel.ProvenanceAuthor},
		StartBand: learnermodel.BandRef{Place: 1, ID: "b"}}
	for i, v := range verdicts {
		place := int32(i + 1)
		e.Task.Items = append(e.Task.Items, learnermodel.TaskItem{Place: place, Slots: []learnermodel.Slot{{Check: learnermodel.CheckKindChoice, Options: 2, HasOptions: true}}})
		answer := learnermodel.ItemAnswer{Place: place}
		if v != learnermodel.VerdictUnspecified {
			answer.Submitted, answer.FirstVerdict, answer.HasFirstVerdict = true, v, true
		}
		e.Items = append(e.Items, answer)
	}
	data, err := learnermodel.EncodeEvidence(e)
	if err != nil {
		t.Fatal(err)
	}
	return store.ClosedAttempt{ModuleID: "example/choices", TaskID: task, CloseReason: closeCorrect, Evidence: data}
}

// closedAs is the attempt a closed by reason in place of "correct", its
// evidence as it is.
func closedAs(a store.ClosedAttempt, reason string) store.ClosedAttempt {
	a.CloseReason = reason
	return a
}

// ownSkills is an edit for OwnEdited: each item of the task pairs names adding,
// its own primary skill, in place of the task's comparing.
func ownSkills(path string, data []byte) []byte {
	if path != "tasks/pairs.yaml" {
		return data
	}
	s := strings.Replace(string(data), "    simpler_case:", "    skills: {primary: [adding]}\n    simpler_case:", 1)
	return []byte(strings.Replace(s, "check: {kind: choice, key: \"30\"}", "check: {kind: choice, key: \"30\"}\n    skills: {primary: [adding]}", 1))
}

// poolsOf is the pool of each skill of the module choices, for a learner of
// category, by the closed attempts, the last closed first, on the deployment
// of s.
func poolsOf(s *Service, pkg *modulepackage.Package, category formatv0.AgeCategory, closed ...store.ClosedAttempt) passing {
	return s.tasksPassed([]*modulepackage.Package{pkg}, category, firstTriesOf(closed, choicesGraphs))
}

// passedOf is the skills whose tasks are passed in the module choices, as
// poolsOf counts them.
func passedOf(s *Service, pkg *modulepackage.Package, category formatv0.AgeCategory, closed ...store.ClosedAttempt) []string {
	pools := poolsOf(s, pkg, category, closed...)
	var out []string
	for _, skill := range slices.Sorted(maps.Keys(pools)) {
		if pools[skill].passed() {
			out = append(out, skill)
		}
	}
	return out
}

// factsAt is the gate of a deployment with the facts given, at the stage rung,
// with the platform's key of Anthropic.
func factsAt(t *testing.T, facts, rung string) *admission.Gate {
	t.Helper()
	path := filepath.Join(t.TempDir(), "facts.yaml")
	if err := os.WriteFile(path, []byte(facts), 0o600); err != nil {
		t.Fatal(err)
	}
	return gateAt(t, rung, "API_ADMISSION_FACTS_FILE="+path)
}

// The pool of adding is the tasks the deployment gives the learner: with no AI
// admitted, pick alone, which a tap checks — apples and parity, which AI reads,
// and table, on a workbook page no task is solved on, are never given —, so
// pick right passes it. Where AI reads handwriting for an adult, apples is an
// adult's too, and pick alone passes it no more; a child's pool stays pick. The
// pool counts the tasks given alone, and pick as the one with a try, solved.
func TestATaskTheDeploymentDoesNotGiveHoldsNoSkillBack(t *testing.T) {
	t.Parallel()

	pkg := packagestest.Own(t, "choices")
	pick := closedOn(t, "pick", []string{adding}, learnermodel.VerdictCorrect)
	want, alone := []string{adding}, pool{tasks: 1, tried: 1, right: 1, solved: 1}
	for name, tc := range map[string]struct {
		gate     *admission.Gate
		category formatv0.AgeCategory
		want     []string
		pool     pool
	}{
		"no AI, a child":          {noAI(t), formatv0.AgeCategoryUnder13, want, alone},
		"no AI, an adult":         {noAI(t), formatv0.AgeCategoryAdult, want, alone},
		"AI for adults, a child":  {factsAt(t, adultReading, config.RungAuthor), formatv0.AgeCategoryUnder13, want, alone},
		"AI for adults, an adult": {factsAt(t, adultReading, config.RungAuthor), formatv0.AgeCategoryAdult, nil, pool{tasks: 2, tried: 1, right: 1, solved: 1}},
	} {
		s := &Service{admits: gateTutor{tc.gate}}
		if got := passedOf(s, pkg, tc.category, pick); !slices.Equal(got, tc.want) {
			t.Errorf("%s: passed = %v, want %v", name, got, tc.want)
		}
		if got := poolsOf(s, pkg, tc.category, pick)[adding]; got != tc.pool {
			t.Errorf("%s: the pool of adding = %+v, want %+v", name, got, tc.pool)
		}
	}
}

// adultReading are the facts that open the reading of handwriting by
// Anthropic's models on platform AI for an adult.
const adultReading = `anthropic:
  data_processing_agreement: [adult]
  minimal_retention: [adult]
`

// A task whose items all name a skill of their own trains that skill alone, not
// the task's: pairs, its items on adding, leaves comparing with greater alone.
func TestATaskTrainsItsItemsOwnSkills(t *testing.T) {
	t.Parallel()

	s := &Service{admits: gateTutor{noAI(t)}}
	pkg := packagestest.OwnEdited(t, "choices", "1.0.0", ownSkills)
	if got := passedOf(s, pkg, formatv0.AgeCategoryUnder13, closedOn(t, "pairs", []string{adding}, learnermodel.VerdictCorrect, learnermodel.VerdictCorrect),
		closedOn(t, "greater", []string{comparing}, learnermodel.VerdictCorrect)); !slices.Equal(got, []string{comparing}) {
		t.Errorf("greater right, pairs right on adding = %v, want %v", got, []string{comparing})
	}
}

// Comparing has, for a child, the template greater and the task pairs; an
// adult has the task grown-ups too. A template is one task, whichever instance
// each attempt got, and its first attempt counts; an attempt closed with no
// verdict is a try, not a right one; exactly half right is not passed; a task
// of another age category is no task of the learner's; and a learner with no
// task of the skill has it not passed.
func TestTasksPassedAreCountedByFirstTries(t *testing.T) {
	t.Parallel()

	s := &Service{admits: gateTutor{noAI(t)}}
	pkg := packagestest.Own(t, "choices")
	right, wrong := learnermodel.VerdictCorrect, learnermodel.VerdictNotYet
	child, adult := formatv0.AgeCategoryUnder13, formatv0.AgeCategoryAdult
	on := []string{comparing}

	// The template's second instance, tapped wrong later, keeps its first right.
	greaterTwice := []store.ClosedAttempt{closedOn(t, "greater", on, wrong), closedOn(t, "greater", on, right)}
	pairsRight := closedOn(t, "pairs", on, right, right)
	if got := passedOf(s, pkg, child, append([]store.ClosedAttempt{pairsRight}, greaterTwice...)...); !slices.Equal(got, on) {
		t.Errorf("a template tried twice, right first, and pairs right = %v, want %v", got, on)
	}
	// The task for adults alone was never tried, so an adult's comparing is not passed.
	if got := passedOf(s, pkg, adult, append([]store.ClosedAttempt{pairsRight}, greaterTwice...)...); len(got) != 0 {
		t.Errorf("an adult's skill with grown-ups never tried = %v, want none", got)
	}
	// One of two right at the first try is half, not more.
	if got := passedOf(s, pkg, child, closedOn(t, "pairs", on, right, wrong), closedOn(t, "greater", on, right)); len(got) != 0 {
		t.Errorf("one of two right = %v, want none", got)
	}
	// pairs left with no verdict is tried: two of an adult's three are right.
	left := store.ClosedAttempt{ModuleID: "example/choices", TaskID: "pairs", CloseReason: closeLeft}
	if got := passedOf(s, pkg, adult, left, closedOn(t, "grown-ups", on, right), closedOn(t, "greater", on, right)); !slices.Equal(got, on) {
		t.Errorf("two of three right, the third left = %v, want %v", got, on)
	}
	// An item with no first verdict is not right.
	if got := passedOf(s, pkg, child, closedOn(t, "pairs", on, right, learnermodel.VerdictUnspecified), closedOn(t, "greater", on, right)); len(got) != 0 {
		t.Errorf("pairs with an item unanswered = %v, want none", got)
	}
	// pairs, first tried on a version before when it trained adding, has its try
	// on comparing in the attempt after.
	if got := passedOf(s, pkg, child, closedOn(t, "pairs", on, right, right), closedOn(t, "pairs", []string{adding}, wrong), closedOn(t, "greater", on, right)); !slices.Equal(got, on) {
		t.Errorf("pairs retrained on comparing = %v, want %v", got, on)
	}
	// No task of the module suits a learner from 13: none of its skills is
	// passed, and each skill with a verdict has no tasks; telling, of a rubric, is
	// neither.
	if got := passedOf(s, pkg, formatv0.AgeCategoryFrom13ToConsent, pairsRight, closedOn(t, "greater", on, right)); len(got) != 0 {
		t.Errorf("a learner with no tasks = %v, want none", got)
	}
	if got, want := poolsOf(s, pkg, formatv0.AgeCategoryFrom13ToConsent, pairsRight), (passing{adding: {}, comparing: {}}); !maps.Equal(got, want) {
		t.Errorf("the pools from 13 = %+v, want %+v, each empty", got, want)
	}

	// The count behind each: how many tasks the pool holds, how many have a try,
	// at how many it got the skill right, and how many are solved. The
	// template's two attempts are one task with a try, solved once, the task for
	// adults alone is in an adult's pool and not in a child's, and a task left
	// with no verdict has a try and is not solved.
	both := append([]store.ClosedAttempt{pairsRight}, greaterTwice...)
	for name, tc := range map[string]struct {
		category formatv0.AgeCategory
		closed   []store.ClosedAttempt
		want     pool
	}{
		"a child with no attempt":                {child, nil, pool{tasks: 2}},
		"a child, the template alone, twice":     {child, greaterTwice, pool{tasks: 2, tried: 1, right: 1, solved: 1}},
		"a child, the template twice and pairs":  {child, both, pool{tasks: 2, tried: 2, right: 2, solved: 2}},
		"an adult, grown-ups never tried":        {adult, both, pool{tasks: 3, tried: 2, right: 2, solved: 2}},
		"an adult, pairs left, the others right": {adult, []store.ClosedAttempt{left, closedOn(t, "grown-ups", on, right), closedOn(t, "greater", on, right)}, pool{tasks: 3, tried: 3, right: 2, solved: 2}},
	} {
		if got := poolsOf(s, pkg, tc.category, tc.closed...)[comparing]; got != tc.want {
			t.Errorf("%s: the pool of comparing = %+v, want %+v", name, got, tc.want)
		}
	}
}

// A task of the pool is solved once an attempt of it closed "correct" names the
// skill in its evidence: at the first submission or after a wrong answer,
// before or after an attempt that did not solve it, and once however many of
// its attempts solved it. No other attempt solves it: one opened and left, one
// closed any other way whatever its answers, one closed "correct" that gives no
// evidence, as an attempt grown-up mode acted on, and one on a version before
// when the task trained another skill. So a task with a try may be not solved,
// and one solved may have a try that was not right.
func TestATaskIsSolvedOnceAnAttemptOfItClosedCorrect(t *testing.T) {
	t.Parallel()

	s := &Service{admits: gateTutor{noAI(t)}}
	pkg := packagestest.Own(t, "choices")
	right, wrong := learnermodel.VerdictCorrect, learnermodel.VerdictNotYet
	on := []string{comparing}
	// An attempt of pairs with no evidence, closed by the reason.
	bare := func(reason string) store.ClosedAttempt {
		return store.ClosedAttempt{ModuleID: "example/choices", TaskID: "pairs", CloseReason: reason}
	}
	solved, missed := closedOn(t, "pairs", on, right, right), closedOn(t, "pairs", on, wrong, wrong)
	tried := pool{tasks: 2, tried: 1}
	cases := map[string]struct {
		closed []store.ClosedAttempt
		want   pool
	}{
		"opened and left":               {[]store.ClosedAttempt{bare(closeLeft)}, tried},
		"solved at the first answer":    {[]store.ClosedAttempt{solved}, pool{tasks: 2, tried: 1, right: 1, solved: 1}},
		"solved after a wrong answer":   {[]store.ClosedAttempt{closedOn(t, "pairs", on, wrong, right)}, pool{tasks: 2, tried: 1, solved: 1}},
		"grown-up mode acted":           {[]store.ClosedAttempt{bare(closeCorrect)}, tried},
		"left, then solved":             {[]store.ClosedAttempt{solved, bare(closeLeft)}, pool{tasks: 2, tried: 1, solved: 1}},
		"solved, then left":             {[]store.ClosedAttempt{bare(closeLeft), solved}, pool{tasks: 2, tried: 1, right: 1, solved: 1}},
		"the template solved twice":     {[]store.ClosedAttempt{closedOn(t, "greater", on, right), closedOn(t, "greater", on, wrong)}, pool{tasks: 2, tried: 1, solved: 1}},
		"solved when it trained adding": {[]store.ClosedAttempt{closedOn(t, "pairs", []string{adding}, right, right)}, pool{tasks: 2}},
	}
	for _, reason := range []string{closeLeft, closeAbandoned, closeShown, closeUnchecked, closeDone, "not_suitable"} {
		cases["answered wrong and closed "+reason] = struct {
			closed []store.ClosedAttempt
			want   pool
		}{[]store.ClosedAttempt{closedAs(missed, reason)}, tried}
	}
	for name, tc := range cases {
		if got := poolsOf(s, pkg, formatv0.AgeCategoryUnder13, tc.closed...)[comparing]; got != tc.want {
			t.Errorf("%s: the pool of comparing = %+v, want %+v", name, got, tc.want)
		}
	}
}

// The summary of issues gives the engine a skill with no tasks as one with its
// tasks passed, beside one passed, and keeps what it holds of either; a skill
// whose pool is tried in part it leaves as it is.
func TestASkillWithNoTasksGoesToTheEngineAsPassed(t *testing.T) {
	t.Parallel()

	last := map[string]engine.SkillIssue{comparing: {Skill: comparing, Issued: true, LastIssued: 7}}
	passing{comparing: {tasks: 1, tried: 1, right: 1}, adding: {}, "example/choices/skill/halving": {tasks: 2, tried: 1, right: 1}}.issues(last)
	want := map[string]engine.SkillIssue{
		comparing: {Skill: comparing, Issued: true, LastIssued: 7, TasksPassed: true},
		adding:    {Skill: adding, TasksPassed: true},
	}
	if !maps.Equal(last, want) {
		t.Errorf("the summary = %+v, want %+v", last, want)
	}
}

// A skill's state takes of its pool whether its tasks are passed, whether it
// has none, how many it holds and how many of them are solved, not how many
// have a try; a skill with no pool counted keeps them unset, and is not taken
// for one with no tasks.
func TestASkillsStateTakesWhatItsPoolSays(t *testing.T) {
	t.Parallel()

	pass := passing{comparing: {tasks: 3, tried: 3, right: 2, solved: 1}, adding: {}, "example/choices/skill/halving": {tasks: 2, tried: 1}}
	for skill, want := range map[string]*v1.SkillState{
		comparing:                       {TasksPassed: true, PoolTasks: 3, SolvedTasks: 1},
		adding:                          {NoTasks: true},
		"example/choices/skill/halving": {PoolTasks: 2},
		"example/choices/skill/unknown": {},
	} {
		got := &v1.SkillState{}
		if pass.state(skill, got); !proto.Equal(got, want) {
			t.Errorf("the state of %s = %v, want %v", skill, got, want)
		}
	}
}
