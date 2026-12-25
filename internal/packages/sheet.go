package packages

import (
	"maps"
	"slices"

	"github.com/altnovatrail/module-kit/module"
	"github.com/altnovatrail/module-kit/modulepackage"
	"github.com/altnovatrail/spec/types/formatv0"

	"github.com/altnovatrail/api/internal/stops"
)

// OnSheet says whether the module id is solved on the sheet of a task from
// paper: whether the manifest of its current version names the selection
// fixed, a fixed set, whose tasks a model checks, as it checks a task from
// paper, and none of which is evidence of the learner model. A module with no
// current version is solved nowhere.
func (s *Set) OnSheet(id formatv0.ModuleID) bool {
	pkg, ok := s.Current(id)
	return ok && fixed(pkg)
}

// fixed says whether the manifest of pkg names the selection fixed.
func fixed(pkg *modulepackage.Package) bool {
	return module.SelectionOf(pkg.View.Manifest) == formatv0.ManifestSelectionFixed
}

// SheetDigests is every digest of a package whose manifest names the selection
// fixed, or of a module solved on the sheet, of each version, withdrawn ones
// too, in the order of their bytes: the engine begins none of their tasks, so
// the job after a rollout closes the attempts it began on them before, an older
// adaptive version's too once the current version is a fixed set.
func (s *Set) SheetDigests() []string {
	var out []string
	for digest, pkg := range s.Packages {
		if fixed(pkg) || s.OnSheet(pkg.View.Manifest.ID) {
			out = append(out, string(digest))
		}
	}
	slices.Sort(out)
	return out
}

// MaxSheetTasks is how many tasks a page of tasks from paper holds at most,
// the contract's bound, and so a module on the sheet too.
const MaxSheetTasks = 20

// SheetTasks is the IDs of the tasks of pkg, a module solved on the sheet,
// that its page holds for a learner of category, in the page's order: by their
// IDs, those that suit the learner, at most MaxSheetTasks. A template is left
// out, as its instance would need a seed the attempt of a page does not keep,
// and so is a task of stopped. The page begins them, and Home counts the
// learner's solved ones by them, so both go by this one rule.
func SheetTasks(pkg *modulepackage.Package, category formatv0.AgeCategory, stopped stops.Set) []formatv0.TaskID {
	ids := slices.DeleteFunc(slices.Sorted(maps.Keys(pkg.View.Tasks)), func(id formatv0.TaskID) bool {
		return len(pkg.View.Instances[id]) > 0 || !Suits(pkg, pkg.View.Tasks[id], category) ||
			stopped.Has(string(pkg.View.Manifest.ID), string(id))
	})
	return ids[:min(len(ids), MaxSheetTasks)]
}

// Suits says whether the task of pkg is for a learner of category: by the
// task's own age categories, or else by the audience of the module.
func Suits(pkg *modulepackage.Package, task formatv0.Task, category formatv0.AgeCategory) bool {
	categories := task.AgeCategories
	if len(categories) == 0 {
		categories = pkg.View.Manifest.Audience.AgeCategories
	}
	return slices.Contains(categories, category)
}
