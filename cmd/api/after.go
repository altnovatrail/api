package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/altnovatrail/api/internal/config"
	"github.com/altnovatrail/api/internal/logging"
	"github.com/altnovatrail/api/internal/model"
	"github.com/altnovatrail/api/internal/packages"
	"github.com/altnovatrail/api/internal/store"
	"github.com/altnovatrail/api/internal/sweep"
	"github.com/altnovatrail/api/internal/version"
)

// afterPass runs one pass of the job after a rollout: it closes "unchecked" the
// open attempts and lesson runs on the packages this image no longer gives —
// withdrawn, or out of the window —, writes the evidence the attempts it
// closes owe and closes what is open on the stopped tasks, then exits. The
// rollout runs it as a Cloud Run job of the new image once its revision takes
// all traffic. It opens the database api alone, by the pooler, and reads the
// packages as serve does. The log goes to stdout, a line for each step with its
// counts; the process exits 1 unless the pass was clean, and what it left the
// next request on it, or the daily job, closes.
func afterPass(ctx context.Context, args, environ []string, stdout, stderr io.Writer) error {
	within, err := passFlags("after", args, stderr)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, within)
	defer cancel()
	o, err := openAfter(ctx, environ, stdout, logging.MomentAfter)
	if err != nil {
		return err
	}
	defer o.close()

	if report := sweep.After(o.pool, o.set, o.model, o.log).Run(ctx, time.Now()); !report.Clean() {
		// Each step's line has said what it did and failed.
		return fmt.Errorf("%w: the pass was not clean", errLogged)
	}
	return nil
}

// opened is what a pass on the database api alone runs with.
type opened struct {
	set   *packages.Set
	model *model.Model
	pool  *pgxpool.Pool
	log   *slog.Logger
	close func()
}

// openAfter reads the configuration of the job after a rollout from environ and
// opens what it names, for that job and for the operator's stop of a task, which
// closes attempts as it does; its log goes to w, and a failure is one of moment.
func openAfter(ctx context.Context, environ []string, w io.Writer, moment string) (*opened, error) {
	// The refusal of the configuration names the variable and never the string.
	// The level of the log and the time to close are read as serve reads them.
	cfg, err := config.LoadFrom(environ)
	if err != nil {
		return nil, err
	}
	opens, err := config.AfterFrom(environ)
	if err != nil {
		return nil, err
	}
	log := logging.New(w, cfg.LogLevel)
	pkgs, err := readPackages(opens.PackagesDir, opens.PackagesLocal)
	if err != nil {
		return nil, logged(log, moment, err)
	}
	m, err := model.New(pkgs, version.LearnerModel())
	if err != nil {
		return nil, logged(log, moment, err)
	}
	pool, err := store.Open(ctx, opens.DatabaseURL.Reveal())
	if err == nil {
		if err = pool.Ping(ctx); err != nil {
			pool.Close()
		}
	}
	if err != nil {
		return nil, logged(log, moment, err, logging.FieldDatabase, logging.DatabaseAPI)
	}
	// A pass cut short may leave a connection in use, which the pool's Close
	// would wait for: the close is bounded as sweep's is.
	return &opened{set: pkgs, model: m, pool: pool, log: log, close: func() { closeWithin(cfg.CloseTimeout(), pool.Close) }}, nil
}
