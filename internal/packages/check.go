package packages

import (
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/altnovatrail/module-kit/moduleindex"
	"github.com/altnovatrail/spec/types/formatv0"
)

// The reasons Check refuses a modules.json, beside ErrIndex, and the one of
// Withdrawals.
var (
	// ErrOlderRelease is a release older than the one main pins: a withdrawal is
	// marked only in the indexes of the releases after it.
	ErrOlderRelease = errors.New("packages: the release is older than the one main pins")
	// ErrLostVersion is a module that has a current version on main and would have
	// none, other than by a withdrawal.
	ErrLostVersion = errors.New("packages: a module would lose its current version")
	// ErrNewestIndex is a file of the newest release of modules that is no module
	// index.
	ErrNewestIndex = errors.New("packages: the newest release gives no module index")
)

// Current is the version of a module that a new attempt gets by an index: the
// newest in api's window that the index does not mark withdrawn, by module-kit,
// or none.
type Current struct {
	ID      formatv0.ModuleID
	Version formatv0.ModuleVersion
	// OK is false when the module has no current version.
	OK bool
}

// Check is the check of CI of a modules.json, cfg, whose signature the job has
// checked by release-verify: index must be the bytes of its index; and against
// main's — mainCfg and mainIndex, or nil when main pins none — its release must
// not be older, and no module that has a current version on main may lose it
// other than by a withdrawal. It gives the current version of each module of
// either index, so that the author sees what the learners get.
func Check(cfg Config, index []byte, mainCfg *Config, mainIndex []byte) ([]Current, error) {
	idx, err := checkIndex(index, cfg.Index)
	if err != nil {
		return nil, err
	}
	ids := maps.Clone(idx.Modules)
	if mainCfg != nil {
		if olderRelease(cfg.Release, mainCfg.Release) {
			return nil, fmt.Errorf("%w: %s, and main pins %s", ErrOlderRelease, cfg.Release, mainCfg.Release)
		}
		mainIdx, err := checkIndex(mainIndex, mainCfg.Index)
		if err != nil {
			return nil, fmt.Errorf("main's: %w", err)
		}
		for id, versions := range mainIdx.Modules {
			ids[id] = versions
			was, ok := moduleindex.Newest(mainIdx, id)
			if !ok {
				continue
			}
			if _, ok := moduleindex.Newest(idx, id); ok {
				continue
			}
			if entry, there := idx.Modules[id][was]; !there || entry.Withdrawn == nil {
				return nil, fmt.Errorf("%w: %s has %s on main and none here", ErrLostVersion, id, was)
			}
		}
	}
	var currents []Current
	for _, id := range slices.Sorted(maps.Keys(ids)) {
		v, ok := moduleindex.Newest(idx, id)
		currents = append(currents, Current{ID: id, Version: v, OK: ok})
	}
	return currents, nil
}

// Withdrawal is a version that the pinned release gives and the newest release
// withdraws: until modules.json pins a release that marks it, it stays given,
// and new attempts take it when it is the current version.
type Withdrawal struct {
	ID      formatv0.ModuleID
	Version formatv0.ModuleVersion
	Reason  formatv0.WithdrawalReason
	// Current is true when the version is the current version by the pinned index.
	Current bool
}

// TaskWithdrawal is a task that the newest release withdraws at a version, and
// the pinned release does not: until modules.json pins a release that marks it,
// api gives the task, unless the operator stopped it, and for a wrong key counts
// what the work on it at the version gave.
type TaskWithdrawal struct {
	ID      formatv0.ModuleID
	Version formatv0.ModuleVersion
	Task    formatv0.TaskID
	Reason  formatv0.TaskWithdrawalReason
}

// Withdrawals is the check of the scheduled job Withdrawals: index must be the
// bytes of the index cfg pins, and latest the index of the newest release of
// modules, whose signature the job has checked by release-verify. It gives each
// version that the pinned index gives — in api's window, and not withdrawn —
// and that latest withdraws, and each task that latest withdraws and the pinned
// index does not, by module ID, by version and by task, each in the order of
// its bytes. The tasks are of every version of a module both indexes name: a
// task is given at none once any version names it, one of a later release too,
// and a version out of the window has evidence still. An index does not say which
// versions hold a task, so one that no version given holds is named as well.
// Only the newest index knows of every withdrawal so far, and module-kit joins
// them to the pinned index (moduleindex.WithLatest): an index that does not keep
// every entry of the pinned one, as one of an older release, gives an error that
// is moduleindex.ErrLatest.
func Withdrawals(cfg Config, index, latest []byte) ([]Withdrawal, []TaskWithdrawal, error) {
	pinned, err := checkIndex(index, cfg.Index)
	if err != nil {
		return nil, nil, err
	}
	newest, err := moduleindex.Read(latest)
	if err != nil {
		return nil, nil, fmt.Errorf("%w: %w", ErrNewestIndex, err)
	}
	joined, err := moduleindex.WithLatest(pinned, newest)
	if err != nil {
		return nil, nil, fmt.Errorf("packages: %w", err)
	}
	var withdrawals []Withdrawal
	for _, id := range slices.Sorted(maps.Keys(pinned.Modules)) {
		current, _ := moduleindex.Newest(pinned, id)
		versions := pinned.Modules[id]
		for _, v := range slices.Sorted(maps.Keys(versions)) {
			entry := versions[v]
			later := joined.Modules[id][v]
			if !readable(entry) || entry.Withdrawn != nil || later.Withdrawn == nil {
				continue
			}
			withdrawals = append(withdrawals, Withdrawal{ID: id, Version: v, Reason: *later.Withdrawn, Current: v == current})
		}
	}
	return withdrawals, taskWithdrawals(pinned, newest), nil
}

// taskWithdrawals is each task that newest withdraws and pinned does not, of the
// modules both name.
func taskWithdrawals(pinned, newest formatv0.ModuleIndex) []TaskWithdrawal {
	var tasks []TaskWithdrawal
	for _, id := range slices.Sorted(maps.Keys(pinned.Modules)) {
		versions := newest.Modules[id]
		for _, v := range slices.Sorted(maps.Keys(versions)) {
			withdrawn := versions[v].WithdrawnTasks
			for _, task := range slices.Sorted(maps.Keys(withdrawn)) {
				if _, known := pinned.Modules[id][v].WithdrawnTasks[task]; !known {
					tasks = append(tasks, TaskWithdrawal{ID: id, Version: v, Task: task, Reason: withdrawn[task]})
				}
			}
		}
	}
	return tasks
}
