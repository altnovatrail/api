package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/altnovatrail/spec/types/formatv0"
	"github.com/jackc/pgx/v5"

	"github.com/altnovatrail/api/internal/logging"
	"github.com/altnovatrail/api/internal/stops"
	"github.com/altnovatrail/api/internal/store"
	"github.com/altnovatrail/api/internal/sweep"
)

// tasksUsage is what api tasks says of itself.
const tasksUsage = `Usage: api tasks list
       api tasks stop -module=<id> -task=<id> -reason=<reason> [-version=X.Y.Z]... [-confirm]

list counts the adults' reports of the tasks of modules, by the task and the
reason, and names the stopped tasks and whether the pinned index of modules
holds each stop, then the tasks that index withdraws and no stop names, which
are given to nobody either. It gives no text of a report and no ID of a person.

stop takes a task from every learner at every version of its module, from the
next request. Without -confirm it changes nothing, and counts what it would.

  -module   the ID of the module, such as novatrail/olympiad-tasks-1
  -task     the ID of the task in the module, a template's for all its instances
  -reason   wrong_key, whose answers count no more; answer_leak or
            unsuitable_content, whose answers stay as they are
  -version  a version the task was wrong at, once for each; with none, every
            version that held the task
  -confirm  stop it: no command takes a stop back

Run again, the same stop closes the open attempts that a run cut short left.
`

// stopArgs is the command line of api tasks stop.
type stopArgs struct {
	module   string
	task     string
	reason   string
	versions []string
	confirm  bool
}

// cuts says whether the reason takes away what the attempts of the task gave.
func (a stopArgs) cuts() bool {
	return a.reason == string(formatv0.TaskWithdrawalReasonWrongKey)
}

// The forms of the format: of a module's ID, of a task's local ID and of a
// version.
var (
	moduleForm  = regexp.MustCompile(`^[a-z][a-z0-9]*(-[a-z0-9]+)*/[a-z][a-z0-9]*(-[a-z0-9]+)*$`)
	taskForm    = regexp.MustCompile(`^[a-z][a-z0-9]*(-[a-z0-9]+)*$`)
	versionForm = regexp.MustCompile(`^(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})$`)
)

// operateTasks is the operator's hand on the tasks of modules: it lists what is
// reported and what is stopped, or stops a task. A deployment runs it as a job
// of the image, whose output its log keeps, so nothing it prints tells of a
// person.
func operateTasks(ctx context.Context, args, environ []string, stdout, stderr io.Writer) error {
	stop, err := tasksArgs(args, stderr)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, defaultFor)
	defer cancel()
	// The log goes to stderr, so that stdout holds what the operator reads alone.
	o, err := openAfter(ctx, environ, stderr, logging.MomentTasks)
	if err != nil {
		return err
	}
	defer o.close()
	if stop == nil {
		return listTasks(ctx, o, stdout)
	}
	return stopTask(ctx, o, *stop, stdout)
}

// tasksArgs reads the command line: the stop it asks for, or nil for the list.
func tasksArgs(args []string, stderr io.Writer) (*stopArgs, error) {
	refused := func(why string) (*stopArgs, error) {
		fmt.Fprintf(stderr, "api tasks: %s\n\n%s", why, tasksUsage)
		return nil, errUsage
	}
	action := ""
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		action, args = args[0], args[1:]
	}
	set := flag.NewFlagSet("api tasks", flag.ContinueOnError)
	set.SetOutput(stderr)
	set.Usage = func() { fmt.Fprint(stderr, tasksUsage) }
	var stop stopArgs
	if action == "stop" {
		set.StringVar(&stop.module, "module", "", "")
		set.StringVar(&stop.task, "task", "", "")
		set.StringVar(&stop.reason, "reason", "", "")
		set.BoolVar(&stop.confirm, "confirm", false, "")
		set.Func("version", "", func(version string) error {
			if !versionForm.MatchString(version) {
				return errors.New("a version is X.Y.Z")
			}
			stop.versions = append(stop.versions, version)
			return nil
		})
	}
	switch err := set.Parse(args); {
	case errors.Is(err, flag.ErrHelp):
		return nil, err
	case err != nil:
		return nil, fmt.Errorf("%w: %w", errUsage, err)
	}
	switch {
	case action != "list" && action != "stop":
		return refused("give list or stop")
	case set.NArg() > 0:
		return refused(fmt.Sprintf("%s takes no argument %q", action, set.Arg(0)))
	case action == "list":
		return nil, nil
	case !moduleForm.MatchString(stop.module):
		return refused(fmt.Sprintf("-module is the ID of a module, not %q", stop.module))
	case !taskForm.MatchString(stop.task):
		return refused(fmt.Sprintf("-task is the ID of a task in its module, not %q", stop.task))
	case !slices.Contains(stops.Reasons, stop.reason):
		return refused(fmt.Sprintf("-reason is %s, not %q", strings.Join(stops.Reasons, ", "), stop.reason))
	}
	return &stop, nil
}

// listTasks prints the reports of tasks, counted, the stopped tasks, and those
// the index alone withdraws.
func listTasks(ctx context.Context, o *opened, w io.Writer) error {
	reports, err := store.ReportsOfTasks(ctx, o.pool, store.ReviewWithin)
	if err != nil {
		return databaseFailed(o.log, err)
	}
	stopped, err := store.StoppedTasks(ctx, o.pool)
	if err != nil {
		return databaseFailed(o.log, err)
	}
	fmt.Fprintf(w, "tasks reported, by the reason: %d\n", len(reports))
	for _, r := range reports {
		review := "all reviewed"
		if r.Waiting > 0 {
			review = fmt.Sprintf("%d to review by %s", r.Waiting, day(r.ReviewBy))
		}
		fmt.Fprintf(w, "%s %s, task %s: %s, reports: %d, %s, the first on %s, the last on %s\n", r.ModuleID, r.ModuleVersion, r.TaskID,
			r.Kind, r.Count, review, day(r.First), day(r.Last))
	}
	fmt.Fprintf(w, "tasks stopped, by the version and the reason: %d\n", len(stopped))
	for _, s := range stopped {
		holds := "no"
		if withdrawnFor(o.set, s.ModuleID, s.ModuleVersion, s.TaskID) == s.Reason {
			holds = "yes"
		}
		fmt.Fprintf(w, "%s %s, task %s: %s, stopped on %s, in the index of modules %s: %s\n", s.ModuleID, s.ModuleVersion, s.TaskID,
			s.Reason, day(s.StoppedAt), o.set.Release, holds)
	}
	alone := withdrawnAlone(o.set, stopped)
	fmt.Fprintf(w, "tasks withdrawn by the index of modules %s alone: %d\n", o.set.Release, len(alone))
	for _, s := range alone {
		fmt.Fprintf(w, "%s %s, task %s: %s\n", s.ModuleID, s.ModuleVersion, s.TaskID, s.Reason)
	}
	return nil
}

// stopTask prints what the stop changes, and with -confirm makes it: the rows in
// one transaction, then a pass that closes the open attempts. The stop holds
// from its commit, whatever the pass does; the same command run again adds no
// row and finishes the pass.
func stopTask(ctx context.Context, o *opened, args stopArgs, w io.Writer) error {
	var plan stopPlan
	snapshot := pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}
	err := pgx.BeginTxFunc(ctx, o.pool, snapshot, func(tx pgx.Tx) (err error) {
		plan, err = planStop(ctx, tx, o.set, args)
		return err
	})
	switch {
	case errors.Is(err, errRefused):
		return err
	case err != nil:
		return databaseFailed(o.log, err)
	}
	plan.print(w)
	if !args.confirm {
		fmt.Fprintln(w, "nothing is changed: -confirm stops the task, and no command takes a stop back")
		return nil
	}

	rows := make([]store.StoppedTask, len(plan.versions))
	for i, version := range plan.versions {
		rows[i] = store.StoppedTask{ModuleID: args.module, ModuleVersion: version, TaskID: args.task, Reason: args.reason}
	}
	var added []store.StoppedTask
	if err := pgx.BeginFunc(ctx, o.pool, func(tx pgx.Tx) (err error) {
		added, err = store.StopTasks(ctx, tx, rows)
		return err
	}); err != nil {
		return databaseFailed(o.log, err)
	}
	if len(added) > 0 {
		fmt.Fprintln(w, "the task is stopped, and is given to nobody from the next request")
	} else {
		fmt.Fprintln(w, "the task was stopped already")
	}
	report := sweep.Stopped(o.pool, o.set, o.model, o.log).Run(ctx, time.Now())
	for _, step := range report {
		fmt.Fprintf(w, "open attempts of stopped tasks closed: %d, failed: %d\n", step.Done, step.Failed)
	}
	if !report.Clean() {
		fmt.Fprintln(w, "the stop holds, but not every open attempt is closed: run the same command again")
		return fmt.Errorf("%w: the pass was not clean", errLogged)
	}
	return nil
}

// databaseFailed logs err, a failure of the database api under the command.
func databaseFailed(log *slog.Logger, err error) error {
	return logged(log, logging.MomentTasks, err, logging.FieldDatabase, logging.DatabaseAPI)
}
