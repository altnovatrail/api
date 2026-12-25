// Package stops is the tasks of modules stopped between two releases of
// modules, as a request reads them: a task stopped is given to nobody at any
// version of its module, and one stopped for a wrong key gives the learner
// model no evidence at the versions the stop names. The list is read anew at
// every request, and never kept: a stop holds from the next one.
package stops

import (
	"cmp"
	"context"
	"maps"
	"slices"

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

// Set is the tasks stopped at a moment. The zero Set has none.
type Set struct {
	number   int64
	tasks    map[task]bool
	wrongKey map[versioned]bool
}

// task is a task of a module by its local ID, a template by its own.
type task struct{ module, id string }

// versioned is a task at a version of its module.
type versioned struct {
	task
	version string
}

// Load reads the tasks stopped now.
func Load(ctx context.Context, db store.Querier) (Set, error) {
	rows, err := store.StoppedTasks(ctx, db)
	if err != nil {
		return Set{}, err
	}
	return Of(rows), nil
}

// Of is the Set of the stops rows: of those numbered up to the one a record
// keeps, the tasks stopped when it was made.
func Of(rows []store.StoppedTask) Set {
	s := Set{tasks: map[task]bool{}, wrongKey: map[versioned]bool{}}
	for _, r := range rows {
		s.number = max(s.number, r.Number)
		of := task{module: r.ModuleID, id: r.TaskID}
		s.tasks[of] = true
		if r.Reason == string(formatv0.TaskWithdrawalReasonWrongKey) {
			s.wrongKey[versioned{of, r.ModuleVersion}] = true
		}
	}
	return s
}

// Number is the number of the last stop, 0 with none: a cache computed on the
// Set and a choice made on it keep it.
func (s Set) Number() int64 { return s.number }

// Has says whether the task of the module, by its local ID, is stopped, at
// whatever version: one mended takes an ID of its own.
func (s Set) Has(module, id string) bool { return s.tasks[task{module, id}] }

// Tasks is the module and the local ID of every task stopped, each once and at
// the same place of the two lists: what a job closes the open attempts of.
func (s Set) Tasks() (modules, ids []string) {
	for _, of := range slices.SortedFunc(maps.Keys(s.tasks), func(a, b task) int {
		return cmp.Or(cmp.Compare(a.module, b.module), cmp.Compare(a.id, b.id))
	}) {
		modules, ids = append(modules, of.module), append(ids, of.id)
	}
	return modules, ids
}

// WrongKey says whether the task of the module was stopped at the version for a
// wrong key, so that the verdicts of its attempts there are wrong.
func (s Set) WrongKey(module, version, id string) bool {
	return s.wrongKey[versioned{task{module, id}, version}]
}
