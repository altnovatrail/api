package learning

import (
	"maps"
	"slices"
	"strings"
	"testing"

	learnermodel "github.com/altnovatrail/learner-model"
	"github.com/altnovatrail/module-kit/modulepackage"
	"github.com/altnovatrail/spec/types/formatv0"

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

// closedOn is a closed attempt of the task of the module choices whose items,
// all on the skills primary, got the first verdicts given, VerdictUnspecified for none.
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
	return store.ClosedAttempt{ModuleID: "example/choices", TaskID: task, Evidence: data}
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

// passedOf is the skills whose tasks are passed in the module choices, for a
// learner of category, by the closed attempts, the last closed first.
func passedOf(pkg *modulepackage.Package, category formatv0.AgeCategory, closed ...store.ClosedAttempt) []string {
	return slices.Sorted(maps.Keys(tasksPassed([]*modulepackage.Package{pkg}, category, firstTriesOf(closed, choicesGraphs))))
}

// A task whose items all name a skill of their own trains that skill alone, not
// the task's: pairs, its items on adding, leaves comparing with greater alone.
func TestATaskTrainsItsItemsOwnSkills(t *testing.T) {
	t.Parallel()

	pkg := packagestest.OwnEdited(t, "choices", "1.0.0", ownSkills)
	if got := passedOf(pkg, formatv0.AgeCategoryUnder13, closedOn(t, "pairs", []string{adding}, learnermodel.VerdictCorrect, learnermodel.VerdictCorrect),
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

	pkg := packagestest.Own(t, "choices")
	right, wrong := learnermodel.VerdictCorrect, learnermodel.VerdictNotYet
	child, adult := formatv0.AgeCategoryUnder13, formatv0.AgeCategoryAdult
	on := []string{comparing}

	// The template's second instance, tapped wrong later, keeps its first right.
	greaterTwice := []store.ClosedAttempt{closedOn(t, "greater", on, wrong), closedOn(t, "greater", on, right)}
	pairsRight := closedOn(t, "pairs", on, right, right)
	if got := passedOf(pkg, child, append([]store.ClosedAttempt{pairsRight}, greaterTwice...)...); !slices.Equal(got, on) {
		t.Errorf("a template tried twice, right first, and pairs right = %v, want %v", got, on)
	}
	// The task for adults alone was never tried, so an adult's comparing is not passed.
	if got := passedOf(pkg, adult, append([]store.ClosedAttempt{pairsRight}, greaterTwice...)...); len(got) != 0 {
		t.Errorf("an adult's skill with grown-ups never tried = %v, want none", got)
	}
	// One of two right at the first try is half, not more.
	if got := passedOf(pkg, child, closedOn(t, "pairs", on, right, wrong), closedOn(t, "greater", on, right)); len(got) != 0 {
		t.Errorf("one of two right = %v, want none", got)
	}
	// pairs left with no verdict is tried: two of an adult's three are right.
	left := store.ClosedAttempt{ModuleID: "example/choices", TaskID: "pairs", CloseReason: closeLeft}
	if got := passedOf(pkg, adult, left, closedOn(t, "grown-ups", on, right), closedOn(t, "greater", on, right)); !slices.Equal(got, on) {
		t.Errorf("two of three right, the third left = %v, want %v", got, on)
	}
	// An item with no first verdict is not right.
	if got := passedOf(pkg, child, closedOn(t, "pairs", on, right, learnermodel.VerdictUnspecified), closedOn(t, "greater", on, right)); len(got) != 0 {
		t.Errorf("pairs with an item unanswered = %v, want none", got)
	}
	// pairs, first tried on a version before when it trained adding, has its try
	// on comparing in the attempt after.
	if got := passedOf(pkg, child, closedOn(t, "pairs", on, right, right), closedOn(t, "pairs", []string{adding}, wrong), closedOn(t, "greater", on, right)); !slices.Equal(got, on) {
		t.Errorf("pairs retrained on comparing = %v, want %v", got, on)
	}
	// No task of the module suits a learner from 13: none of its skills is passed.
	if got := passedOf(pkg, formatv0.AgeCategoryFrom13ToConsent, pairsRight, closedOn(t, "greater", on, right)); len(got) != 0 {
		t.Errorf("a learner with no tasks = %v, want none", got)
	}
}
