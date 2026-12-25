package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/altnovatrail/module-kit/module"
	"github.com/altnovatrail/module-kit/modulepackage"
	"github.com/altnovatrail/spec/types/formatv0"
	"github.com/jackc/pgx/v5"

	"github.com/altnovatrail/api/internal/packages"
	"github.com/altnovatrail/api/internal/stops"
	"github.com/altnovatrail/api/internal/store"
)

// stopPlan is what the stop of a task changes, as the command prints it before
// it stops anything: versions, lessons, skills and counts, and nobody's ID.
type stopPlan struct {
	stopArgs
	// already is when the task was stopped for the same reason, by the version.
	already map[string]time.Time
	// notes is what the operator is to know of the versions.
	notes []string
	work  store.TaskWork
	// runs is the open runs of each lesson that holds the task, by its local ID.
	runs map[formatv0.LessonID]int
	// emptied is the learners, by their age category, whom each skill has no
	// other task for.
	emptied map[formatv0.SkillID][]formatv0.AgeCategory
}

// errRefused marks a stop that the packages and the database do not know: of no
// module, task or version there is.
var errRefused = errors.New("nothing is changed")

// planStop reads in tx, which writes nothing, what the stop of args changes, or
// refuses it with errRefused.
func planStop(ctx context.Context, tx pgx.Tx, set *packages.Set, args stopArgs) (stopPlan, error) {
	plan := stopPlan{stopArgs: args, already: map[string]time.Time{}, runs: map[formatv0.LessonID]int{}}
	tried, onSheet, err := store.TaskVersions(ctx, tx, args.module, args.task)
	if err != nil {
		return stopPlan{}, err
	}
	rows, err := store.StoppedTasks(ctx, tx)
	if err != nil {
		return stopPlan{}, err
	}
	for _, r := range rows {
		if r.ModuleID == args.module && r.TaskID == args.task && r.Reason == args.reason {
			plan.already[r.ModuleVersion] = r.StoppedAt
		}
	}
	held := heldOf(set, args.module)
	known := knownOf(held, tried, formatv0.TaskID(args.task))
	if err := plan.settleVersions(set, held, known, onSheet); err != nil {
		return stopPlan{}, err
	}
	plan.noteWithdrawn(set)
	left := slices.DeleteFunc(known, func(version string) bool { return slices.Contains(plan.versions, version) })
	for _, version := range plan.cutOf(set, left) {
		plan.notes = append(plan.notes, fmt.Sprintf("version %s has the task too and is not named: the work on it there still counts", version))
	}
	if plan.work, err = store.WorkOnTask(ctx, tx, args.module, args.task, plan.cutOf(set, plan.versions)); err != nil {
		return stopPlan{}, err
	}
	task := formatv0.TaskID(args.task)
	for lesson, digests := range lessonsWith(held, task) {
		if plan.runs[lesson], err = store.CountOpenRuns(ctx, tx, args.module+"/lesson/"+string(lesson), digests); err != nil {
			return stopPlan{}, err
		}
	}
	if pkg, ok := set.Current(formatv0.ModuleID(args.module)); ok {
		plan.emptied = emptiedBy(pkg, task, set.Withdrawn.With(rows))
	}
	return plan, nil
}

// noteWithdrawn notes the versions at which the index of set withdraws the task
// already.
func (p *stopPlan) noteWithdrawn(set *packages.Set) {
	for _, s := range withdrawnAlone(set, nil) {
		if s.ModuleID == p.module && s.TaskID == p.task {
			p.notes = append(p.notes, fmt.Sprintf("the index of modules %s withdraws the task already, at %s, for %s", set.Release, s.ModuleVersion, s.Reason))
		}
	}
}

// heldOf is the packages of the module that the image holds, by the version.
func heldOf(set *packages.Set, id string) map[string]*modulepackage.Package {
	held := map[string]*modulepackage.Package{}
	for version, entry := range set.Index.Modules[formatv0.ModuleID(id)] {
		if pkg, ok := set.Packages[entry.PackageDigest]; ok {
			held[string(version)] = pkg
		}
	}
	return held
}

// knownOf is the versions that held the task: those of held, by their packages,
// and those tried, by the attempts on them, for the work done on a version that
// left the image counts still.
func knownOf(held map[string]*modulepackage.Package, tried []string, task formatv0.TaskID) []string {
	known := slices.Clone(tried)
	for version, pkg := range held {
		if _, ok := pkg.View.Tasks[task]; ok {
			known = append(known, version)
		}
	}
	return inOrder(known)
}

// settleVersions settles the versions the stop names, every one of known with
// none given, and notes what the operator is to know of them. A module the
// index does not name, a task that neither held nor an attempt knows, and a
// version of held with no such task are refused; onSheet, attempts of the task
// on the sheet, tell of no version, so one is to be given; a version the index does not name is
// taken, for a release of modules this api does not pin yet may have it.
func (p *stopPlan) settleVersions(set *packages.Set, held map[string]*modulepackage.Package, known []string, onSheet bool) error {
	id := formatv0.ModuleID(p.module)
	if !set.Names(id) {
		return fmt.Errorf("%w: the index of modules %s names no module %s", errRefused, set.Release, id)
	}
	switch {
	case len(known) == 0 && !onSheet:
		return fmt.Errorf("%w: no version of %s in the image has a task %s, and no attempt is of one", errRefused, id, p.task)
	case len(known) == 0 && len(p.versions) == 0:
		return fmt.Errorf("%w: only attempts on the sheet are of the task %s of %s: name a version that had it by -version", errRefused, p.task, id)
	case len(p.versions) == 0:
		p.versions = known
	}
	p.versions = inOrder(p.versions)
	for _, version := range p.versions {
		_, named := set.Index.Modules[id][formatv0.ModuleVersion(version)]
		switch {
		case !named:
			p.notes = append(p.notes, fmt.Sprintf("warning: the index of modules %s names no version %s", set.Release, version))
		case held[version] != nil && !slices.Contains(known, version):
			return fmt.Errorf("%w: version %s of %s has no task %s", errRefused, version, id, p.task)
		case held[version] == nil && slices.Contains(known, version):
			p.notes = append(p.notes, fmt.Sprintf("version %s is no longer in the image, and there are attempts of the task on it", version))
		case held[version] == nil:
			p.notes = append(p.notes, fmt.Sprintf("warning: version %s is no longer in the image, and no attempt says that it had the task", version))
		}
	}
	return nil
}

// cutOf is those of versions whose attempts of the task still count and would
// not, were they stopped for the reason: none but for a wrong key, and neither
// one stopped so already nor one the index withdraws for it, whole or the task.
func (p *stopPlan) cutOf(set *packages.Set, versions []string) []string {
	cut := []string{}
	if !p.cuts() {
		return cut
	}
	for _, version := range versions {
		withdrawn := set.Index.Modules[formatv0.ModuleID(p.module)][formatv0.ModuleVersion(version)].Withdrawn
		_, stopped := p.already[version]
		stopped = stopped || withdrawnFor(set, p.module, version, p.task) == p.reason
		if !stopped && (withdrawn == nil || *withdrawn != formatv0.WithdrawalReasonWrongKey) {
			cut = append(cut, version)
		}
	}
	return cut
}

// withdrawnFor is the reason the index of set withdraws the task of the module
// for at the version, empty when it does not.
func withdrawnFor(set *packages.Set, id, version, task string) string {
	entry := set.Index.Modules[formatv0.ModuleID(id)][formatv0.ModuleVersion(version)]
	return string(entry.WithdrawnTasks[formatv0.TaskID(task)])
}

// withdrawnAlone is what the index of set withdraws of tasks and no stop of rows
// is for, by the module, the task and the version, the oldest first.
func withdrawnAlone(set *packages.Set, rows []store.StoppedTask) []store.StoppedTask {
	type stop struct{ module, version, task, reason string }
	stopped := map[stop]bool{}
	for _, r := range rows {
		stopped[stop{r.ModuleID, r.ModuleVersion, r.TaskID, r.Reason}] = true
	}
	var out []store.StoppedTask
	for id, versions := range set.Index.Modules {
		for version, entry := range versions {
			for task, reason := range entry.WithdrawnTasks {
				s := stop{string(id), string(version), string(task), string(reason)}
				if !stopped[s] {
					out = append(out, store.StoppedTask{ModuleID: s.module, ModuleVersion: s.version, TaskID: s.task, Reason: s.reason})
				}
			}
		}
	}
	slices.SortFunc(out, func(a, b store.StoppedTask) int {
		return cmp.Or(cmp.Compare(a.ModuleID, b.ModuleID), cmp.Compare(a.TaskID, b.TaskID),
			slices.Compare(numbersOf(a.ModuleVersion), numbersOf(b.ModuleVersion)))
	})
	return out
}

// lessonsWith is each lesson of the packages held, by its local ID, that has a
// segment of the task, with the digests of the packages where it has.
func lessonsWith(held map[string]*modulepackage.Package, task formatv0.TaskID) map[formatv0.LessonID][]string {
	out := map[formatv0.LessonID][]string{}
	for _, pkg := range held {
		for id, lesson := range pkg.View.Lessons {
			if slices.ContainsFunc(lesson.Segments, func(seg formatv0.Segment) bool { return seg.Task != nil && *seg.Task == task }) {
				out[id] = append(out[id], string(pkg.Digest))
			}
		}
	}
	return out
}

// emptiedBy is the skills of pkg that a verdict assesses and that the task
// trains as primary, each with the age categories that have no other task of it
// that is not stopped. Tasks AI checks count among the others: the command does
// not know what the deployment admits.
func emptiedBy(pkg *modulepackage.Package, task formatv0.TaskID, stopped stops.Set) map[formatv0.SkillID][]formatv0.AgeCategory {
	out := map[formatv0.SkillID][]formatv0.AgeCategory{}
	of, ok := pkg.View.Tasks[task]
	if !ok || pkg.View.SkillGraph == nil {
		return out
	}
	for _, skill := range module.PrimarySkills(of) {
		if pkg.View.SkillGraph.Skills[skill].Assessability != formatv0.SkillAssessabilityVerdict {
			continue
		}
		for _, category := range pkg.View.Manifest.Audience.AgeCategories {
			if packages.Suits(pkg, of, category) && !othersOf(pkg, task, skill, category, stopped) {
				out[skill] = append(out[skill], category)
			}
		}
	}
	return out
}

// othersOf says whether pkg has a task of the skill for a learner of category
// beside task, one that is not stopped.
func othersOf(pkg *modulepackage.Package, task formatv0.TaskID, skill formatv0.SkillID, category formatv0.AgeCategory, stopped stops.Set) bool {
	for id, other := range pkg.View.Tasks {
		if id != task && packages.Suits(pkg, other, category) && !stopped.Has(string(pkg.View.Manifest.ID), string(id)) &&
			slices.Contains(module.PrimarySkills(other), skill) {
			return true
		}
	}
	return false
}

// print writes the plan to w, a line for each thing the stop changes.
func (p stopPlan) print(w io.Writer) {
	fmt.Fprintf(w, "task %s of %s, for %s, at %s\n", p.task, p.module, p.reason, strings.Join(p.versions, ", "))
	for _, note := range p.notes {
		fmt.Fprintln(w, note)
	}
	for _, version := range inOrder(slices.Collect(maps.Keys(p.already))) {
		if slices.Contains(p.versions, version) {
			fmt.Fprintf(w, "stopped already at %s, on %s\n", version, day(p.already[version]))
		}
	}
	fmt.Fprintf(w, "open attempts to close with no verdict: %d, %d of them on the sheet, of %d profiles\n",
		p.work.Open, p.work.OnSheet, p.work.OpenProfiles)
	if p.cuts() {
		fmt.Fprintf(w, "closed attempts that will count no more: %d, with %d pieces of evidence, of %d profiles\n",
			p.work.Closed, p.work.Evidence, p.work.ClosedProfiles)
	} else {
		fmt.Fprintln(w, "closed attempts stay as they are")
	}
	for _, lesson := range slices.Sorted(maps.Keys(p.runs)) {
		fmt.Fprintf(w, "lesson %s goes on past the task: %d open runs\n", lesson, p.runs[lesson])
	}
	for _, skill := range slices.Sorted(maps.Keys(p.emptied)) {
		var categories []string
		for _, category := range p.emptied[skill] {
			categories = append(categories, string(category))
		}
		fmt.Fprintf(w, "skill %s has no other task for %s: it counts as passed, and the skills after it open\n", skill, strings.Join(categories, ", "))
	}
}

// day is the date of at in UTC.
func day(at time.Time) string { return at.UTC().Format(time.DateOnly) }

// inOrder is versions, X.Y.Z, each once, the oldest first.
func inOrder(versions []string) []string {
	return slices.Compact(slices.SortedFunc(slices.Values(versions), func(a, b string) int {
		return slices.Compare(numbersOf(a), numbersOf(b))
	}))
}

// numbersOf is the numbers of a version, X.Y.Z, by which versions are ordered.
func numbersOf(version string) []int {
	var out []int
	for part := range strings.SplitSeq(version, ".") {
		n, _ := strconv.Atoi(part)
		out = append(out, n)
	}
	return out
}
