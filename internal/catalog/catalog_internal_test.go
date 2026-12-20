package catalog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	"connectrpc.com/connect/v2"
	"github.com/altnovatrail/module-kit/modulepackage"
	"github.com/altnovatrail/spec/types/formatv0"

	"github.com/altnovatrail/api/internal/packages"
	"github.com/altnovatrail/api/internal/packages/packagestest"
	"github.com/altnovatrail/api/internal/store"
)

// A file is of its media type by its extension under media/, a license or a
// notice is text, and anything else is bytes, which nosniff keeps so.
func TestTheMediaTypeIsByTheExtension(t *testing.T) {
	t.Parallel()

	for path, want := range map[string]string{
		"media/a/b.jpg":              "image/jpeg",
		"media/b.webp":               "image/webp",
		"media/c.mp3":                "audio/mpeg",
		"media/d.png":                "image/png",
		"media/e.gif":                "application/octet-stream",
		"f.png":                      "application/octet-stream",
		"LICENSE":                    "text/plain; charset=utf-8",
		"NOTICE":                     "text/plain; charset=utf-8",
		"media/LICENSE":              "application/octet-stream",
		"widgets/cards.bundle.json":  "application/json",
		"widgets/cards.handles.json": "application/json",
		"widgets/cards.html":         "application/octet-stream",
	} {
		if got := mediaType(path); got != want {
			t.Errorf("mediaType(%s) = %s, want %s", path, got, want)
		}
	}
}

// A profile or an account gone after the checks is refused as gone, and
// anything else is a failure.
func TestWhatARequestMeetsAfterTheChecks(t *testing.T) {
	t.Parallel()

	for err, want := range map[error]connect.Code{
		store.ErrNoProfile:       connect.CodeNotFound,
		store.ErrAccountDeleting: connect.CodeUnauthenticated,
		store.ErrNoAccount:       connect.CodeUnauthenticated,
		errors.New("down"):       connect.CodeUnavailable,
	} {
		if got := connect.CodeOf(refused(context.Background(), err)); got != want {
			t.Errorf("refused(%v) = %v, want %v", err, got, want)
		}
	}
}

// A package whose open views do not build is a failed start, not a refusal of
// a request.
func TestAPackageWhoseViewsDoNotBuildFailsTheCatalog(t *testing.T) {
	t.Parallel()

	valid := formatv0.Manifest{
		ModuleFormatVersion: "0.6", ID: "example/x", Version: "0.1.0", Title: "X", Subject: "mathematics",
		Audience:  formatv0.Audience{AgeCategories: []formatv0.AgeCategory{formatv0.AgeCategoryAdult}},
		Languages: formatv0.Languages{Explanation: "en"}, Authors: []formatv0.Author{{Name: "A"}}, License: "Apache-2.0",
	}
	if _, err := viewsOf(packages.Spoken{View: formatv0.CanonicalView{Manifest: valid}}); err != nil {
		t.Fatalf("the views of a valid manifest: %v", err)
	}
	translated := valid
	translated.Languages.Translations = []formatv0.LanguageTag{"ru"}
	withExample := valid
	withExample.Examples = []formatv0.TaskID{"x"}
	for name, view := range map[string]formatv0.CanonicalView{
		"manifest":           {},
		"skill graph":        {Manifest: valid, SkillGraph: &formatv0.SkillGraph{}},
		"techniques":         {Manifest: valid, Techniques: &formatv0.Techniques{}},
		"example it lacks":   {Manifest: withExample},
		"template example":   {Manifest: withExample, Tasks: map[formatv0.TaskID]formatv0.Task{"x": {Template: &formatv0.Template{}}}},
		"example's task":     {Manifest: withExample, Tasks: map[formatv0.TaskID]formatv0.Task{"x": {}}},
		"example for adults": {Manifest: withExample, Tasks: map[formatv0.TaskID]formatv0.Task{"x": {AgeCategories: []formatv0.AgeCategory{formatv0.AgeCategoryAdult}}}},
		"skill's example":    {Manifest: valid, Tasks: map[formatv0.TaskID]formatv0.Task{"x": {Skills: formatv0.Skills{Primary: []formatv0.SkillID{"a"}}, Items: []formatv0.Item{{}}}}},
		"translation": {Manifest: translated, Translations: map[formatv0.LanguageTag]formatv0.ModuleTranslation{
			"ru": {Manifest: json.RawMessage(`{"title": 1}`)}}},
	} {
		set := &packages.Set{Packages: map[formatv0.Digest]*modulepackage.Package{"sha256:x": {View: view}}}
		if _, err := New(set); err == nil {
			t.Errorf("New of a package with a broken %s: no error", name)
		}
	}
}

// The open view of a skill graph holds the area its author wrote, and none
// where the skill stands in the fallback area of its subject.
func TestTheOpenViewOfASkillGraphHoldsTheAreasWritten(t *testing.T) {
	t.Parallel()

	v, err := viewsOf(packages.Spoken{View: packagestest.Built(t, "with-areas-and-books").View})
	if err != nil {
		t.Fatal(err)
	}
	var graph struct {
		Skills map[string]map[string]any `json:"skills"`
	}
	if err := json.Unmarshal(v.skillGraph.GetJson(), &graph); err != nil {
		t.Fatal(err)
	}
	if graph.Skills["plot"]["area"] != "logic" || graph.Skills["sentence"]["area"] != nil {
		t.Errorf("the open view of the graph = %s, want the plot's area alone", v.skillGraph.GetJson())
	}
}

// The examples of a skill are the tasks it is primary to, by an item of its
// own too, but for a template, a task with age categories of its own and a
// workbook task: a picture first, a choice with no picture last, then by the
// place of the band, not its ID, the difficulty and the ID, up to three. A
// skill with none of them is no key.
func TestTheExamplesOfASkillAreChosenInAFixedOrder(t *testing.T) {
	t.Parallel()

	on := func(skill formatv0.SkillID, band formatv0.BandID, difficulty int64) formatv0.Task {
		return formatv0.Task{Skills: formatv0.Skills{Primary: []formatv0.SkillID{skill}}, Band: band, Difficulty: difficulty,
			Items: []formatv0.Item{{AnswerSlots: []formatv0.AnswerSlot{{Binding: formatv0.AnswerSlotBindingAnywhere}}}}}
	}
	choice := on("a", "first", 1)
	choice.Items = append(choice.Items, formatv0.Item{AnswerSlots: []formatv0.AnswerSlot{{Binding: formatv0.AnswerSlotBindingChoice}}})
	path := formatv0.TaskPicturePath("pictures/a.png")
	pictured := choice
	pictured.Band, pictured.Difficulty = "later", 5
	pictured.Statement = []formatv0.StatementPart{{Picture: &path}}
	template := on("a", "first", 1)
	template.Template = &formatv0.Template{}
	adults := on("a", "first", 1)
	adults.AgeCategories = []formatv0.AgeCategory{formatv0.AgeCategoryAdult}
	workbook := on("a", "first", 1)
	workbook.Canvas.Kind = formatv0.CanvasKindWorkbook
	itemOwn := on("a", "first", 1)
	itemOwn.Items = append(itemOwn.Items, formatv0.Item{Skills: &formatv0.Skills{Primary: []formatv0.SkillID{"b"}}})
	templateOfD := on("d", "first", 1)
	templateOfD.Template = &formatv0.Template{}

	view := formatv0.CanonicalView{
		Manifest: formatv0.Manifest{Bands: []formatv0.Band{{ID: "first"}, {ID: "later"}}},
		Tasks: map[formatv0.TaskID]formatv0.Task{
			"a-choice": choice, "a-later": on("a", "later", 1), "b-harder": on("a", "first", 2), "c-pictured": pictured,
			"d-easy": on("a", "first", 1), "e-easy": on("a", "first", 1), "item-own": itemOwn,
			"a-template": template, "a-adults": adults, "a-workbook": workbook, "c-only": on("c", "first", 1), "d-template": templateOfD,
		},
	}
	for _, step := range []struct {
		drop []formatv0.TaskID
		want string
	}{
		{nil, "map[a:[c-pictured d-easy e-easy] b:[item-own] c:[c-only]]"},
		{[]formatv0.TaskID{"c-pictured", "d-easy", "e-easy"}, "map[a:[item-own b-harder a-later] b:[item-own] c:[c-only]]"},
		{[]formatv0.TaskID{"item-own"}, "map[a:[b-harder a-later a-choice] c:[c-only]]"},
	} {
		for _, id := range step.drop {
			delete(view.Tasks, id)
		}
		if got := fmt.Sprint(skillExampleTasks(view)); got != step.want {
			t.Errorf("skillExampleTasks without %v = %s, want %s", step.drop, got, step.want)
		}
	}
}
