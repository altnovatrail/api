package packages

import (
	"maps"
	"slices"

	"github.com/altnovatrail/module-kit/modulepackage"
	"github.com/altnovatrail/spec/types/formatv0"
)

// onSheet is the modules solved on the sheet of a task from paper: a model
// checks each of their tasks, as it checks a task from paper, and none is
// evidence of the learner model. The module format has no field for it while
// one module alone is solved so: a field would be a version of the format, and
// of every reader of it, for one module.
var onSheet = map[formatv0.ModuleID]bool{"novatrail/check-board": true}

// OnSheet says whether the module id is solved on the sheet of a task from
// paper.
func (s *Set) OnSheet(id formatv0.ModuleID) bool {
	if s.sheet != nil {
		return s.sheet[id]
	}
	return onSheet[id]
}

// Sheet names ids, in place of the platform's own, as the modules solved on
// the sheet, for a test whose packages are not the platform's. It is called
// before the set is served, as List is.
func (s *Set) Sheet(ids ...formatv0.ModuleID) {
	s.sheet = map[formatv0.ModuleID]bool{}
	for _, id := range ids {
		s.sheet[id] = true
	}
}

// SheetDigests is every digest of a package of a module solved on the sheet,
// in the order of their bytes: the engine begins none of their tasks, so the
// job after a rollout closes the attempts it began on them before.
func (s *Set) SheetDigests() []string {
	var out []string
	for digest, pkg := range s.Packages {
		if s.OnSheet(pkg.View.Manifest.ID) {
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
// out, as its instance would need a seed the attempt of a page does not keep.
// The page begins them, and Home counts the learner's solved ones by them, so
// both go by this one rule.
func SheetTasks(pkg *modulepackage.Package, category formatv0.AgeCategory) []formatv0.TaskID {
	ids := slices.DeleteFunc(slices.Sorted(maps.Keys(pkg.View.Tasks)), func(id formatv0.TaskID) bool {
		return len(pkg.View.Instances[id]) > 0 || !Suits(pkg, pkg.View.Tasks[id], category)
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
