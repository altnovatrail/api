// Package catalog is api's way from a module to its package, in the contract
// novatrail.api.v1: PackageService, the open views of a package by its digest
// and which digests the image still gives; ModuleService, the catalog of a
// profile and the modules connected to it; and the files of the device parts,
// by HTTP GET, which are no method of Connect. All of it is read from the
// packages serve read at its start, packages.Set, and the open views are built
// once, there, in each language of the package: a request reads them in the
// text language its screen finds, and a package whose views do not build is a
// failed start.
package catalog

import (
	"cmp"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/altnovatrail/module-kit/module"
	"github.com/altnovatrail/module-kit/openview"
	v1 "github.com/altnovatrail/spec/contracts/novatrail/api/v1"
	"github.com/altnovatrail/spec/types/formatv0"

	"github.com/altnovatrail/api/internal/packages"
)

// The caching of the answers: what a digest gives never changes, so an open
// view and a file are kept for a day, and a withdrawal reaches the learners
// only with the author's pull request anyway. The examples change once a task
// is stopped, which holds within minutes, so they are kept for five. A refusal
// is kept by nobody: the next request may find the version given, or the
// deployment over.
const (
	cacheFor         = "public, max-age=86400"
	cacheExamplesFor = "public, max-age=300"
	noStore          = "no-store"
)

// Catalog is the packages of the image with the open views of each, in each of
// its languages.
type Catalog struct {
	set   *packages.Set
	views map[formatv0.Digest]map[formatv0.LanguageTag]views
}

// views is what PackageService gives of a package: the open view of each part
// it has, nil for a part it has not, the tiers and areas of its skills, its example
// tasks, the examples of each skill, how many tasks it holds, in all and by
// skill, and how many lessons.
type views struct {
	manifest, skillGraph, techniques, classes, memo *v1.OpenView
	tiers                                           map[string]int32
	areas                                           map[string]string
	examples                                        []example
	skillExamples                                   map[string][]skillExample
	taskCount, lessonCount                          int32
	skillTaskCounts                                 map[string]int32
}

// example and skillExample are an example task beside its local ID, by which a
// request leaves it out once it is stopped.
type example struct {
	id   formatv0.TaskID
	open *v1.Example
}

type skillExample struct {
	id   formatv0.TaskID
	open *v1.OpenView
}

// New is the catalog of set, with the open views of each of its packages built
// by module-kit, by the marks x-open of the format, in each of its languages.
func New(set *packages.Set) (*Catalog, error) {
	c := &Catalog{set: set, views: map[formatv0.Digest]map[formatv0.LanguageTag]views{}}
	for digest, pkg := range set.Packages {
		c.views[digest] = map[formatv0.LanguageTag]views{}
		for _, language := range packages.Languages(pkg) {
			spoken, err := packages.In(pkg, string(language))
			if err == nil {
				c.views[digest][language], err = viewsOf(spoken)
			}
			if err != nil {
				return nil, fmt.Errorf("catalog: the open views of %s in %s: %w", digest, language, err)
			}
		}
	}
	return c, nil
}

func viewsOf(spoken packages.Spoken) (views, error) {
	view := spoken.View
	version := opened{format: string(view.Manifest.ModuleFormatVersion), language: string(spoken.Language)}
	var v views
	var err error
	if v.manifest, err = openOf(&view.Manifest, openview.Manifest, version); err != nil {
		return views{}, err
	}
	if v.skillGraph, err = openOf(view.SkillGraph, openview.SkillGraph, version); err != nil {
		return views{}, err
	}
	if v.techniques, err = openOf(view.Techniques, openview.Techniques, version); err != nil {
		return views{}, err
	}
	if v.classes, err = openOf(view.Classes, openview.Classes, version); err != nil {
		return views{}, err
	}
	if v.memo, err = openOf(view.Memo, openview.Memo, version); err != nil {
		return views{}, err
	}
	if v.examples, err = examplesOf(view, version); err != nil {
		return views{}, err
	}
	if v.skillExamples, err = skillExamplesOf(view, version); err != nil {
		return views{}, err
	}
	v.taskCount = int32(len(view.Tasks))
	v.lessonCount = int32(len(view.Lessons))
	if counts := module.SkillTaskCounts(view.Tasks); len(counts) > 0 {
		v.skillTaskCounts = map[string]int32{}
		for skill, count := range counts {
			v.skillTaskCounts[string(skill)] = int32(count)
		}
	}
	if len(view.SkillTiers) > 0 {
		v.tiers = map[string]int32{}
		for skill, tier := range view.SkillTiers {
			v.tiers[string(skill)] = int32(tier)
		}
	}
	if len(view.SkillAreas) > 0 {
		v.areas = map[string]string{}
		for skill, area := range view.SkillAreas {
			v.areas[string(skill)] = string(area)
		}
	}
	return v, nil
}

// examplesOf is each task the manifest names in examples, in its order, by
// its open view, with what the format opens of an example alone: its band, its
// difficulty and its primary skills. An example the module lacks, one that is
// a template, which would need a seed, and one with age categories of its own,
// which every viewer would get, break the package: module-kit admits none.
func examplesOf(view formatv0.CanonicalView, version opened) ([]example, error) {
	var examples []example
	for _, id := range view.Manifest.Examples {
		task, ok := view.Tasks[id]
		switch {
		case !ok:
			return nil, fmt.Errorf("the example %s is no task of the module", id)
		case task.Template != nil:
			return nil, fmt.Errorf("the example %s is a template", id)
		case len(task.AgeCategories) > 0:
			return nil, fmt.Errorf("the example %s has age categories of its own", id)
		}
		open, err := openOf(&task, openview.Task, version)
		if err != nil {
			return nil, err
		}
		var skills []string
		for _, skill := range module.PrimarySkills(task) {
			skills = append(skills, string(skill))
		}
		examples = append(examples, example{id: id,
			open: &v1.Example{Task: open, BandId: string(task.Band), Difficulty: int32(task.Difficulty), SkillIds: skills}})
	}
	return examples, nil
}

// skillExampleLimit is how many examples the card of a skill shows at most.
const skillExampleLimit = 3

// skillExamplesOf is the examples of each skill that has any, by its local ID,
// each task by its open view, in the order skillExampleTasks gives.
func skillExamplesOf(view formatv0.CanonicalView, version opened) (map[string][]skillExample, error) {
	chosen := skillExampleTasks(view)
	if len(chosen) == 0 {
		return nil, nil
	}
	opened := map[formatv0.TaskID]*v1.OpenView{}
	examples := make(map[string][]skillExample, len(chosen))
	for skill, ids := range chosen {
		tasks := make([]skillExample, 0, len(ids))
		for _, id := range ids {
			open, ok := opened[id]
			if !ok {
				task := view.Tasks[id]
				var err error
				if open, err = openOf(&task, openview.Task, version); err != nil {
					return nil, err
				}
				opened[id] = open
			}
			tasks = append(tasks, skillExample{id: id, open: open})
		}
		examples[string(skill)] = tasks
	}
	return examples, nil
}

// skillExampleTasks is, for each skill, up to skillExampleLimit tasks of which
// it is a primary skill. A template would need a seed, and a task with age
// categories of its own would reach a viewer it does not suit, so neither is an
// example. The order is fixed, so that every reader gets the same: a picture first, since the
// card shows the task at a glance, and a choice with no picture last, since its
// options are closed and its statement alone reads as a bare question; then the
// easiest first, by the place of the band in the manifest, the difficulty and
// the ID.
func skillExampleTasks(view formatv0.CanonicalView) map[formatv0.SkillID][]formatv0.TaskID {
	bands := make(map[formatv0.BandID]int, len(view.Manifest.Bands))
	for i, band := range view.Manifest.Bands {
		bands[band.ID] = i
	}
	var ids []formatv0.TaskID
	for id, task := range view.Tasks {
		if task.Template == nil && len(task.AgeCategories) == 0 {
			ids = append(ids, id)
		}
	}
	slices.SortFunc(ids, func(a, b formatv0.TaskID) int {
		ta, tb := view.Tasks[a], view.Tasks[b]
		return cmp.Or(cmp.Compare(lookOf(ta), lookOf(tb)), cmp.Compare(bands[ta.Band], bands[tb.Band]),
			cmp.Compare(ta.Difficulty, tb.Difficulty), cmp.Compare(a, b))
	})
	chosen := map[formatv0.SkillID][]formatv0.TaskID{}
	for _, id := range ids {
		for _, skill := range module.PrimarySkills(view.Tasks[id]) {
			if len(chosen[skill]) < skillExampleLimit {
				chosen[skill] = append(chosen[skill], id)
			}
		}
	}
	return chosen
}

// lookOf is the rank of a task by how its statement shows on the card: 0 with
// a picture, 2 with none and an answer slot bound choice, 1 otherwise.
func lookOf(task formatv0.Task) int {
	if slices.ContainsFunc(task.Statement, func(part formatv0.StatementPart) bool { return part.Picture != nil }) {
		return 0
	}
	for _, item := range task.Items {
		if slices.ContainsFunc(item.AnswerSlots, func(slot formatv0.AnswerSlot) bool { return slot.Binding == formatv0.AnswerSlotBindingChoice }) {
			return 2
		}
	}
	return 1
}

// opened is what an open view names beside its JSON: the format version of its
// package and its text language.
type opened struct{ format, language string }

// openOf is the open view of part as the contract carries it, the JSON of the
// format, its version and its text language; none when the module has no such
// part.
func openOf[P, O any](part *P, open func(P) (O, error), version opened) (*v1.OpenView, error) {
	if part == nil {
		return nil, nil
	}
	view, err := open(*part)
	if err != nil {
		return nil, err
	}
	data, err := json.Marshal(view)
	if err != nil {
		return nil, err
	}
	return &v1.OpenView{Json: data, ModuleFormatVersion: version.format, TextLanguage: version.language}, nil
}
