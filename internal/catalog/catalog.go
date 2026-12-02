// Package catalog is api's way from a module to its package, in the contract
// novatrail.api.v1: PackageService, the open views of a package by its digest
// and which digests the image still gives; ModuleService, the catalog of a
// profile and the modules connected to it; and the files of the device parts,
// by HTTP GET, which are no method of Connect. All of it is read from the
// packages serve read at its start, packages.Set, and the open views are built
// once, there: a request reads them, and a package whose views do not build is
// a failed start.
package catalog

import (
	"encoding/json"
	"fmt"

	"github.com/altnovatrail/module-kit/module"
	"github.com/altnovatrail/module-kit/openview"
	v1 "github.com/altnovatrail/spec/contracts/novatrail/api/v1"
	"github.com/altnovatrail/spec/types/formatv0"

	"github.com/altnovatrail/api/internal/packages"
)

// The caching of the answers: what a digest gives never changes, so an open
// view and a file are kept for a day, and a withdrawal reaches the learners
// only with the author's pull request anyway. A refusal is kept by nobody: the
// next request may find the version given, or the deployment over.
const (
	cacheFor = "public, max-age=86400"
	noStore  = "no-store"
)

// Catalog is the packages of the image with the open views of each.
type Catalog struct {
	set   *packages.Set
	views map[formatv0.Digest]views
}

// views is what PackageService gives of a package: the open view of each part
// it has, nil for a part it has not, the tiers and areas of its skills, its example
// tasks, how many tasks it holds, in all and by skill, and how many lessons.
// The solving steps of a package are no view of it: no screen leads them.
type views struct {
	manifest, skillGraph, techniques *v1.OpenView
	tiers                            map[string]int32
	areas                            map[string]string
	examples                         []*v1.Example
	taskCount, lessonCount           int32
	skillTaskCounts                  map[string]int32
}

// New is the catalog of set, with the open views of each of its packages built
// by module-kit, by the marks x-open of the format.
func New(set *packages.Set) (*Catalog, error) {
	c := &Catalog{set: set, views: map[formatv0.Digest]views{}}
	for digest, pkg := range set.Packages {
		v, err := viewsOf(pkg.View)
		if err != nil {
			return nil, fmt.Errorf("catalog: the open views of %s: %w", digest, err)
		}
		c.views[digest] = v
	}
	return c, nil
}

func viewsOf(view formatv0.CanonicalView) (views, error) {
	version := string(view.Manifest.ModuleFormatVersion)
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
	if v.examples, err = examplesOf(view, version); err != nil {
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
func examplesOf(view formatv0.CanonicalView, version string) ([]*v1.Example, error) {
	var examples []*v1.Example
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
		examples = append(examples, &v1.Example{Task: open, BandId: string(task.Band), Difficulty: int32(task.Difficulty), SkillIds: skills})
	}
	return examples, nil
}

// openOf is the open view of part as the contract carries it, the JSON of the
// format and its version; none when the module has no such part.
func openOf[P, O any](part *P, open func(P) (O, error), version string) (*v1.OpenView, error) {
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
	return &v1.OpenView{Json: data, ModuleFormatVersion: version}, nil
}
