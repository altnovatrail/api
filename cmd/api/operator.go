package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/altnovatrail/api/internal/config"
	"github.com/altnovatrail/api/internal/logging"
	"github.com/altnovatrail/api/internal/store"
)

// reportsUsage is what api reports says of itself.
const reportsUsage = `Usage: api reports list | review <id>

The problem reports of adults on the replies of the tutor, the portrait's letter
and the tasks of modules, which the operator reviews within 3 days: list those
not reviewed, with what each says, or mark one reviewed, which keeps it a year
more.

` + escalationPath

// escalationPath is what the operator does with a report that cannot wait for
// its review; the list names it beside the reports it gives.
const escalationPath = `What does not wait for the review:
- a child's life is at risk: tell the emergency services of the child's country
  at once, with what they need to avert it;
- a report shows sexual abuse material of a child, or the trafficking or the
  enticement of a child, as 18 U.S.C. 2258A names them: report it to the
  CyberTipline of NCMEC, https://report.cybertip.org, as soon as you know of it.
`

// reviewReports is the operator's reading of the problem reports: it lists
// those not reviewed, with what each says, and on stderr what does not wait for
// a review, or marks one reviewed.
func reviewReports(ctx context.Context, args, environ []string, stdout, stderr io.Writer) error {
	action, id, err := operatorArgs("reports", reportsUsage, args, stderr, func(rest []string) (string, string, error) {
		switch {
		case len(rest) == 1 && rest[0] == "list":
			return "list", "", nil
		case len(rest) != 2 || rest[0] != "review":
			return "", "", errors.New("give list or review <id>")
		case !store.CanonicalID(rest[1]):
			return "", "", fmt.Errorf("%q is no ID of a report", rest[1])
		}
		return rest[0], rest[1], nil
	})
	if err != nil {
		return err
	}
	pool, log, err := operatorPool(ctx, environ, stderr, logging.MomentReports)
	if err != nil {
		return err
	}
	defer pool.Close()
	if action == "list" {
		reports, err := store.ReportsToReview(ctx, pool, store.ReviewWithin)
		if err != nil {
			return logged(log, logging.MomentReports, err, logging.FieldDatabase, logging.DatabaseAPI)
		}
		for _, r := range reports {
			rung := ""
			if r.Rung != nil {
				rung = fmt.Sprintf(" %d", *r.Rung)
			}
			about := fmt.Sprintf("words: %q", r.Words)
			if r.Reply == store.ReplyTask {
				about = fmt.Sprintf("task: %s of %s %s", r.Task.TaskID, r.Task.ModuleID, r.Task.ModuleVersion)
			}
			fmt.Fprintf(stdout, "%s\tcame %s, review by %s\t%s%s\t%s\n\t%s\n\ttext: %q\n", r.ID,
				r.CreatedAt.UTC().Format(time.RFC3339), r.ReviewBy.UTC().Format(time.RFC3339), r.Reply, rung, r.Kind,
				about, r.Text)
		}
		if len(reports) > 0 {
			fmt.Fprint(stderr, escalationPath)
		}
		return nil
	}
	switch err := store.ReviewReport(ctx, pool, id); {
	case errors.Is(err, store.ErrNotFound):
		fmt.Fprintf(stdout, "no report %s waits to be reviewed\n", id)
		return errLogged
	case err != nil:
		return logged(log, logging.MomentReports, err, logging.FieldDatabase, logging.DatabaseAPI)
	}
	fmt.Fprintf(stdout, "%s reviewed\n", id)
	return nil
}

// operatorArgs reads the action and its argument of an operator's command by
// read, and refuses what may not be done before the database is asked.
func operatorArgs(name, usage string, args []string, stderr io.Writer,
	read func(rest []string) (string, string, error)) (string, string, error) {
	set := flag.NewFlagSet("api "+name, flag.ContinueOnError)
	set.SetOutput(stderr)
	set.Usage = func() { fmt.Fprint(stderr, usage) }
	switch err := set.Parse(args); {
	case errors.Is(err, flag.ErrHelp):
		return "", "", err
	case err != nil:
		return "", "", fmt.Errorf("%w: %w", errUsage, err)
	}
	action, arg, err := read(set.Args())
	if err != nil {
		fmt.Fprintf(stderr, "api %s: %v\n\n%s", name, err, usage)
		return "", "", errUsage
	}
	return action, arg, nil
}

// operatorPool opens the database api by the pooler, as a command of the
// operator does, with its log on stderr.
func operatorPool(ctx context.Context, environ []string, stderr io.Writer, moment string) (*pgxpool.Pool, *slog.Logger, error) {
	// The refusal of the configuration names the variable and never the string.
	cfg, err := config.OperatorFrom(environ)
	if err != nil {
		return nil, nil, err
	}
	log := logging.New(stderr, cfg.LogLevel)
	pool, err := store.Open(ctx, cfg.DatabaseURL.Reveal())
	if err != nil {
		return nil, nil, logged(log, moment, err, logging.FieldDatabase, logging.DatabaseAPI)
	}
	return pool, log, nil
}
