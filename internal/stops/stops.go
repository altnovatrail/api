// Package stops is the tasks of modules that are given to nobody, as a request
// reads them: those the operator stopped between two releases of modules, the
// rows of the table, and those the module index of the image withdraws. Either
// stops a task at every version of its module, and one stopped for a wrong key
// gives the learner model no evidence at the versions the stop names. The table
// is read anew at every request, and never kept: a stop holds from the next one.
// The index is that of the packages the image holds, and never the network's.
package stops

import (
	"cmp"
	"context"
	"maps"
	"slices"

	"github.com/altnovatrail/module-kit/moduleindex"
	"github.com/altnovatrail/spec/types/formatv0"

	"github.com/altnovatrail/api/internal/store"
)

// Reasons are the reasons a task is stopped for, in the words of the module
// index's withdrawals of tasks: those the table takes.
var Reasons = []string{
	string(formatv0.TaskWithdrawalReasonWrongKey),
	string(formatv0.TaskWithdrawalReasonAnswerLeak),
	string(formatv0.TaskWithdrawalReasonUnsuitableContent),
}

// Set is the tasks stopped at a moment, by either list; a task of both is one.
// The zero Set has none.
type Set struct {
	number int64
	rows   list
	index  list
}

// Withdrawn is the tasks a module index withdraws, which every Set of the image
// holds. The zero Withdrawn has none.
type Withdrawn struct{ index list }

// list is the tasks that one source stops, and at which versions for a wrong
// key.
type list struct {
	tasks    map[task]bool
	wrongKey map[versioned]bool
}

func newList() list { return list{tasks: map[task]bool{}, wrongKey: map[versioned]bool{}} }

// task is a task of a module by its local ID, a template by its own.
type task struct{ module, id string }

// versioned is a task at a version of its module.
type versioned struct {
	task
	version string
}

// In is the tasks index withdraws, of every version it names: one that left the
// window or was withdrawn whole has evidence and attempts still.
func In(index formatv0.ModuleIndex) Withdrawn {
	w := Withdrawn{newList()}
	for id, versions := range index.Modules {
		for of := range moduleindex.WithdrawnTasks(index, id) {
			w.index.tasks[task{string(id), string(of)}] = true
		}
		for version, entry := range versions {
			for of, reason := range entry.WithdrawnTasks {
				if reason == formatv0.TaskWithdrawalReasonWrongKey {
					w.index.wrongKey[versioned{task{string(id), string(of)}, string(version)}] = true
				}
			}
		}
	}
	return w
}

// Load reads the tasks stopped now: those of the table, and w.
func (w Withdrawn) Load(ctx context.Context, db store.Querier) (Set, error) {
	rows, err := store.StoppedTasks(ctx, db)
	if err != nil {
		return Set{}, err
	}
	return w.With(rows), nil
}

// With is the Set of the stops rows and w: of the rows numbered up to the one a
// record keeps, and of the index of the release it names, the tasks stopped when
// it was made.
func (w Withdrawn) With(rows []store.StoppedTask) Set {
	s := Set{rows: newList(), index: w.index}
	for _, r := range rows {
		s.number = max(s.number, r.Number)
		of := task{module: r.ModuleID, id: r.TaskID}
		s.rows.tasks[of] = true
		if r.Reason == string(formatv0.TaskWithdrawalReasonWrongKey) {
			s.rows.wrongKey[versioned{of, r.ModuleVersion}] = true
		}
	}
	return s
}

// Number is the number of the last stop of the table, 0 with none: a cache
// computed on the Set and a choice made on it keep it, beside the release of
// modules, which tells the index's.
func (s Set) Number() int64 { return s.number }

// Has says whether the task of the module, by its local ID, is stopped, at
// whatever version: one mended takes an ID of its own.
func (s Set) Has(module, id string) bool {
	of := task{module, id}
	return s.rows.tasks[of] || s.index.tasks[of]
}

// Tasks is the module and the local ID of every task stopped, each once and at
// the same place of the two lists: what a job closes the open attempts of.
func (s Set) Tasks() (modules, ids []string) {
	all := slices.AppendSeq(slices.Collect(maps.Keys(s.rows.tasks)), maps.Keys(s.index.tasks))
	slices.SortFunc(all, byModule)
	for _, of := range slices.Compact(all) {
		modules, ids = append(modules, of.module), append(ids, of.id)
	}
	return modules, ids
}

// WrongKey says whether the task of the module was stopped at the version for a
// wrong key, so that the verdicts of its attempts there are wrong.
func (s Set) WrongKey(module, version, id string) bool {
	of := versioned{task{module, id}, version}
	return s.rows.wrongKey[of] || s.index.wrongKey[of]
}

// byModule is the order of the tasks a and b: by the module, then by the task.
func byModule(a, b task) int {
	return cmp.Or(cmp.Compare(a.module, b.module), cmp.Compare(a.id, b.id))
}
