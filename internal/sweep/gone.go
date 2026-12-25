package sweep

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/altnovatrail/api/internal/logging"
	"github.com/altnovatrail/api/internal/model"
	"github.com/altnovatrail/api/internal/packages"
	"github.com/altnovatrail/api/internal/store"
)

// The reasons the job closes with, in the schema's words: unchecked, an attempt
// and a lesson run on a package the image no longer gives; taskStopped, an
// attempt whose task is stopped, and its lesson run goes on.
const (
	unchecked   = store.RunUnchecked
	taskStopped = "task_stopped"
)

// AfterJob runs the passes of the job after a rollout.
type AfterJob struct {
	job
}

// After is the job after a rollout on db: it deletes every row of a profile
// that names a module the index of set no longer names — a module that left
// modules — and rebuilds the profile's learner model; then it closes "unchecked" the open
// attempts and lesson runs on the packages the image of set no longer gives —
// withdrawn, or out of the window — and on those of the modules solved on the
// sheet, whose tasks the engine no longer begins, writes the evidence the
// closed attempts owe, and closes what is open on the stopped tasks. It needs
// neither the rights nor the sign-in service.
func After(db DB, set *packages.Set, m *model.Model, log *slog.Logger) *AfterJob {
	gone := slices.Compact(slices.Sorted(slices.Values(slices.Concat(set.NotGiven(), set.SheetDigests()))))
	return &AfterJob{job{db: db, model: m, withdrawn: set.Withdrawn, gone: gone, kept: keptOf(set), log: log, moment: logging.MomentAfter}}
}

// Run runs one pass of the job after a rollout at now, until ctx ends, as the
// daily job runs its own: the steps of logging.AfterSteps, a line for each.
func (a *AfterJob) Run(ctx context.Context, now time.Time) Report {
	return a.pass(ctx, now, logging.AfterSteps, map[string]stepFunc{
		logging.StepGoneModules:     a.goneModules,
		logging.StepGoneAttempts:    a.goneAttempts,
		logging.StepGoneRuns:        a.goneRuns,
		logging.StepStoppedAttempts: a.stoppedAttempts,
	})
}

// StopJob runs the pass that follows the operator's stop of a task.
type StopJob struct {
	job
}

// Stopped is the pass after a stop on db, with the packages of set: it closes
// the open attempts of every stopped task, so that a pass cut short is finished
// by the next, whichever task it follows.
func Stopped(db DB, set *packages.Set, m *model.Model, log *slog.Logger) *StopJob {
	return &StopJob{job{db: db, model: m, withdrawn: set.Withdrawn, gone: set.NotGiven(), log: log, moment: logging.MomentTasks}}
}

// Run runs one pass at now, until ctx ends: the steps of logging.StopSteps.
func (s *StopJob) Run(ctx context.Context, now time.Time) Report {
	return s.pass(ctx, now, logging.StopSteps, map[string]stepFunc{
		logging.StepStoppedAttempts: s.stoppedAttempts,
	})
}

// keptOf is the IDs of the modules the index of set names.
func keptOf(set *packages.Set) []string {
	ids := set.Modules()
	kept := make([]string, len(ids))
	for i, id := range ids {
		kept[i] = string(id)
	}
	return kept
}

// goneModules deletes, a profile and a module at a time, every row of the
// profile that names a module the index no longer names, in a transaction
// under its account, and settles the profile's learner model from the evidence
// left, its caches reset. One whose account was marked or went, or whose rows a
// request took meanwhile, counts as nothing done.
func (j *job) goneModules(ctx context.Context, now time.Time, step *Step) {
	step.Finished = pages(ctx, j, step,
		func(after string) ([]store.GoneOn, error) {
			return store.GoneModules(ctx, j.db, j.kept, after, batch)
		},
		store.GoneOn.Key,
		func(g store.GoneOn) (bool, error) {
			return j.closeGone(ctx, store.OpenOn{ProfileID: g.ProfileID, AccountID: g.AccountID}, func(tx pgx.Tx) (bool, error) {
				named, err := store.ForgetModule(ctx, tx, g.ProfileID, g.ModuleID)
				if err != nil || !named {
					return false, err
				}
				_, err = j.settleModel(ctx, tx, g.ProfileID, now)
				return err == nil, err
			})
		})
}

// goneAttempts closes "unchecked" the open attempts on the packages the image
// no longer gives, one at a time, each in a transaction of its own that holds
// the rows as a request holds them — the account FOR KEY SHARE, the attempt's
// run, then the attempt — so that the job and a request on the same attempt
// wait for each other rather than lock each other out. A trigger deletes the
// words of its hints and ends its run, and the evidence the profile owes is
// written in the same transaction, as a close by a request writes it: the
// attempt on a package out of the window gets none, its package being no longer
// in the image. One that a request closed meanwhile, or whose account or
// profile went, counts as nothing done.
func (j *job) goneAttempts(ctx context.Context, now time.Time, step *Step) {
	step.Finished = len(j.gone) == 0 || pages(ctx, j, step,
		func(after string) ([]store.OpenOn, error) {
			return store.OpenAttemptsOn(ctx, j.db, j.gone, after, batch)
		},
		func(o store.OpenOn) string { return o.ID },
		func(o store.OpenOn) (bool, error) {
			return j.closeGone(ctx, o, func(tx pgx.Tx) (bool, error) {
				return j.closeWithRun(ctx, tx, o, unchecked, now)
			})
		})
}

// stoppedAttempts closes "task_stopped" the open attempts of the stopped tasks,
// of a module and of a module's on the sheet, at whatever version, as
// goneAttempts closes its own: with no verdict and no evidence, and the lesson
// run stays open. It goes before the step that closes the abandoned ones, whose
// wrong answers give evidence. The stops are read once: what is open on one that
// comes during the step, the pass of its own command closes.
func (j *job) stoppedAttempts(ctx context.Context, now time.Time, step *Step) {
	set, err := j.withdrawn.Load(ctx, j.db)
	if err != nil {
		j.failed(ctx, step, err)
		return
	}
	modules, tasks := set.Tasks()
	step.Finished = len(tasks) == 0 || pages(ctx, j, step,
		func(after string) ([]store.OpenOn, error) {
			return store.OpenAttemptsOf(ctx, j.db, modules, tasks, after, batch)
		},
		func(o store.OpenOn) string { return o.ID },
		func(o store.OpenOn) (bool, error) {
			return j.closeGone(ctx, o, func(tx pgx.Tx) (bool, error) {
				return j.closeWithRun(ctx, tx, o, taskStopped, now)
			})
		})
}

// goneRuns ends "unchecked" the open lesson runs on the packages the image no
// longer gives, as goneAttempts closes attempts: the run held first, then its
// open attempt, if goneAttempts did not get to it, closed with it; a run whose
// attempt was closed otherwise meanwhile ends by itself. No engine's choice is
// made: the end is given to nobody, as that of a run OpenLesson ends for
// another choice.
func (j *job) goneRuns(ctx context.Context, now time.Time, step *Step) {
	step.Finished = len(j.gone) == 0 || pages(ctx, j, step,
		func(after string) ([]store.OpenOn, error) {
			return store.OpenRunsOn(ctx, j.db, j.gone, after, batch)
		},
		func(o store.OpenOn) string { return o.ID },
		func(o store.OpenOn) (bool, error) {
			return j.closeGone(ctx, o, func(tx pgx.Tx) (bool, error) {
				run, err := store.HoldLessonRun(ctx, tx, o.ProfileID, o.ID)
				if err != nil || run.EndReason != nil {
					return false, err
				}
				attempt, open, err := store.RunAttempt(ctx, tx, o.ProfileID, o.ID)
				if err != nil {
					return false, err
				}
				if open {
					// The trigger ends the run with its attempt.
					if closed, err := j.closeAttempt(ctx, tx, o.ProfileID, attempt.ID, unchecked, now); err != nil || closed {
						return closed, err
					}
				}
				return true, store.EndLessonRun(ctx, tx, o.ProfileID, o.ID, unchecked, now)
			})
		})
}

// closeWithRun holds the run of the attempt o, if it is of one, then closes the
// attempt as closeAttempt does: the two rows in the order a request takes them.
func (j *job) closeWithRun(ctx context.Context, tx pgx.Tx, o store.OpenOn, reason string, now time.Time) (bool, error) {
	if err := store.HoldAttemptRun(ctx, tx, o.ProfileID, o.ID); err != nil {
		return false, err
	}
	return j.closeAttempt(ctx, tx, o.ProfileID, o.ID, reason, now)
}

// closeAttempt holds the profile's attempt and, if it is still open, closes it
// with reason at now — "unchecked" on a package the image no longer gives,
// whatever the reason, as the check of a request does — and writes the evidence
// the profile owes, in tx; it says whether it closed it. The daily job closes
// abandoned attempts with no hold of their run, so an attempt seen open is held
// and read again before its close.
func (j *job) closeAttempt(ctx context.Context, tx pgx.Tx, profileID, attemptID, reason string, now time.Time) (bool, error) {
	row, err := store.HoldAttempt(ctx, tx, profileID, attemptID)
	if err != nil || row.CloseReason != nil {
		return false, err
	}
	if slices.Contains(j.gone, row.PackageDigest) {
		reason = unchecked
	}
	if err := store.CloseAttempt(ctx, tx, profileID, attemptID, reason, now); err != nil {
		return false, err
	}
	_, err = j.settleModel(ctx, tx, profileID, now)
	return err == nil, err
}

// settleModel writes the evidence the profile owes and its learner model, on the
// tasks stopped now, read in tx: a stop that came during the pass holds from
// the next profile.
func (j *job) settleModel(ctx context.Context, tx pgx.Tx, profileID string, now time.Time) (model.Settled, error) {
	set, err := j.withdrawn.Load(ctx, tx)
	if err != nil {
		return model.Settled{}, err
	}
	return j.model.With(set).Settle(ctx, tx, profileID, now)
}

// closeGone runs fn under the account of o and says whether it closed what it
// was given: an account marked or gone, a profile or a row gone since o was
// chosen, is nothing done and no failure.
func (j *job) closeGone(ctx context.Context, o store.OpenOn, fn func(tx pgx.Tx) (bool, error)) (bool, error) {
	closed := false
	err := store.WriteUnderAccount(ctx, j.db, o.AccountID, func(tx pgx.Tx) error {
		var err error
		closed, err = fn(tx)
		return err
	})
	switch {
	case errors.Is(err, store.ErrAccountDeleting), errors.Is(err, store.ErrNoAccount),
		errors.Is(err, store.ErrNoProfile), errors.Is(err, store.ErrNotFound):
		return false, nil
	case err != nil:
		return false, err
	}
	return closed, nil
}
