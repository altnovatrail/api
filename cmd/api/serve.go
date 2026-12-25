package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"time"

	"github.com/altnovatrail/spec/types/formatv0"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/altnovatrail/api/internal/account"
	"github.com/altnovatrail/api/internal/admission"
	"github.com/altnovatrail/api/internal/authn"
	"github.com/altnovatrail/api/internal/authz"
	"github.com/altnovatrail/api/internal/catalog"
	"github.com/altnovatrail/api/internal/config"
	"github.com/altnovatrail/api/internal/debug"
	"github.com/altnovatrail/api/internal/export"
	"github.com/altnovatrail/api/internal/learning"
	"github.com/altnovatrail/api/internal/legal"
	"github.com/altnovatrail/api/internal/logging"
	"github.com/altnovatrail/api/internal/model"
	"github.com/altnovatrail/api/internal/packages"
	"github.com/altnovatrail/api/internal/rpc"
	"github.com/altnovatrail/api/internal/server"
	"github.com/altnovatrail/api/internal/store"
	"github.com/altnovatrail/api/internal/tutorstub"
	"github.com/altnovatrail/api/internal/version"
)

// serve starts the service, serves until ctx is cancelled and stops it again.
// The log goes to stdout, where Cloud Run reads it.
func serve(ctx context.Context, args, environ []string, stdout, stderr io.Writer) error {
	if err := flags("serve", args, stderr); err != nil {
		return err
	}

	// The configuration is read before anything else exists, so a service that
	// is configured wrongly says so and exits instead of half-starting. Its
	// refusal names the variable and never a secret's value.
	cfg, err := config.LoadFrom(environ)
	if err != nil {
		return err
	}
	opens, err := config.ServeFrom(environ, cfg)
	if err != nil {
		return err
	}
	// What the deployment declares for admission to AI is configuration too: a
	// file of facts that cannot be read, or that names what the table of this
	// release does not, is refused as the variables are.
	gate, declared, err := admission.Load(opens.Admission)
	if err != nil {
		return err
	}
	log := logging.New(stdout, cfg.LogLevel)

	// The packages of modules are read before anything is opened: a folder of
	// another release, or a package that is not what its chain names, is a failed
	// start, not a request that finds it.
	set, err := readPackages(opens.PackagesDir, opens.PackagesLocal)
	if err != nil {
		return startupFailed(ctx, log, err)
	}
	// The deployment's list of modules narrows what the set offers, and an ID the
	// pinned index does not hold is a failed start.
	if err := set.List(moduleIDs(opens.Catalog)); err != nil {
		return startupFailed(ctx, log, listRefused(config.VarCatalogModules, err))
	}
	// So is one of the list of a new profile's modules.
	newProfile := moduleIDs(opens.NewProfile)
	if err := packages.NotInIndex(set.Index, newProfile); err != nil {
		return startupFailed(ctx, log, listRefused(config.VarNewProfileModules, err))
	}
	// Their open views are built once, here.
	cat, err := catalog.New(set)
	if err != nil {
		return startupFailed(ctx, log, err)
	}
	// The legal texts are read before anything is opened too: a copy's folder that
	// breaks the rules of the part is a failed start.
	texts, err := legalTexts(opens.Agreements)
	if err != nil {
		return startupFailed(ctx, log, err)
	}
	// The export writes the evidence and the state by the model of the packages.
	m, err := model.New(set, version.LearnerModel())
	if err != nil {
		return startupFailed(ctx, log, err)
	}
	exporter, err := export.New(set, m)
	if err != nil {
		return startupFailed(ctx, log, err)
	}
	// Attempts keep the version of module-kit, which the build records, and ask
	// the gate before a task that AI checks. In the dev mode the stub of tutor
	// reads and words in place of tutor, which admits and prices still. The
	// privacy policy of the texts served says from which day the words after a
	// correct answer go to a provider. On the stub no key reaches a provider, and
	// the checks of a key have no limit.
	options := []learning.Option{learning.WithRequestTimeout(cfg.RequestTimeout), learning.WithPaperRequestTimeout(cfg.PaperRequestTimeout),
		learning.WithGrownUpRequestTimeout(cfg.GrownUpRequestTimeout), learning.WithTexts(texts)}
	accounts := []account.Option{account.WithTexts(texts), account.WithExport(exporter),
		account.WithOwnKeys(gate), account.WithNewProfileModules(set, newProfile)}
	if declared.Stub {
		options = append(options, learning.WithTutor(tutorstub.New(gate)), learning.WithoutKeyCheckLimit())
		accounts = append(accounts, account.WithoutKeyCheckLimit())
	}
	// The debug mode chooses the models of a task from paper and keeps what each
	// call returned, in this process alone, for an account with its right, or for
	// every account of a local run with the flag.
	var debugs *debug.Store
	if declared.Debug {
		debugs = debug.New(declared.DebugEvery)
		options = append(options, learning.WithDebug(debugs))
	}
	// The tariff of dev-check has its caps off a deployment alone: deployed, an
	// account that got it all the same opens no spending of the platform's.
	if !cfg.Deployed() {
		options = append(options, learning.OffDeployment())
		accounts = append(accounts, account.OffDeployment())
	}
	attempts, err := learning.New(set, gate, options...)
	if err != nil {
		return startupFailed(ctx, log, err)
	}

	// What the requests run on is opened first: a database that does not answer
	// is a failed start, not a failed first request.
	deps, handlers, closeDeps, err := open(ctx, opens, cat, attempts, accounts...)
	if err != nil {
		var fields []any
		if failed := (*openFailed)(nil); errors.As(err, &failed) {
			fields = failed.fields()
		}
		return startupFailed(ctx, log, err, fields...)
	}
	handlers.Legal = legal.NewService(texts)
	if debugs != nil {
		handlers.Debug = debug.NewService(debugs, gate.Admitted)
	}
	// Closed in the part of the way out kept for it: a request the drain cut short
	// may still hold a connection, and the pool's Close waits for it, past the
	// platform's grace if nothing bounded it.
	defer closeWithin(cfg.CloseTimeout(), closeDeps)
	deps.Log, deps.RequestTimeout, deps.PaperRequestTimeout, deps.GrownUpRequestTimeout = log, cfg.RequestTimeout, cfg.PaperRequestTimeout,
		cfg.GrownUpRequestTimeout
	routes := server.Routes(log, opens.AppOrigin, func(mux *http.ServeMux) {
		rpc.Mount(mux, rpc.NewServer(deps, handlers))
		mux.Handle(catalog.FilesPattern, cat.Files(log))
	})

	// The port is taken before the service says it has started, so that a port
	// already in use is the failed start it is, and the startup line never
	// names a port the process does not hold.
	srv := server.New(cfg, log, routes)
	if err := srv.Listen(ctx); err != nil {
		return startupFailed(ctx, log, err)
	}
	// Taking a port waits for nothing, so a stop asked for meanwhile is seen
	// here: the process says it stopped before it started, not that it started.
	if ctx.Err() != nil {
		log.Info(logging.EventShutdown, logging.FieldStarted, false)
		return nil
	}
	port, err := boundPort(srv.Addr())
	if err != nil {
		return startupFailed(ctx, log, err)
	}

	// The delivery finds the release a revision runs by this line, and the
	// operator what it declared for admission.
	log.Info(logging.EventStartup,
		logging.FieldVersion, version.Version,
		logging.FieldCommit, version.Commit,
		logging.FieldDate, version.Date,
		logging.FieldPort, port,
		logging.FieldDeployed, cfg.Deployed(),
		logging.FieldModulesRelease, set.Release,
		logging.FieldPackages, len(set.Packages),
		// What is missing for admission, the operator reads here: no file of facts,
		// no stage named.
		logging.FieldAdmissionTable, declared.TableVersion,
		logging.FieldFactsFile, declared.FactsFile,
		logging.FieldRung, declared.Rung,
		logging.FieldRungSet, declared.RungSet,
		logging.FieldLegalDir, opens.Agreements.LegalDir != "",
		logging.FieldPlatformKeys, declared.PlatformKeys,
		logging.FieldTutorStub, declared.Stub,
		logging.FieldReadingMode, declared.Reading,
		logging.FieldDebugModels, declared.DebugEvery,
	)

	if err := srv.Run(ctx); err != nil {
		return logged(log, momentOf(err), err)
	}
	log.Info(logging.EventShutdown, logging.FieldStarted, true)
	return nil
}

// momentOf is the moment a failure of the running server happened at: in the
// shutdown that was asked for, or while it served.
func momentOf(err error) string {
	if errors.Is(err, server.ErrShutdown) {
		return logging.MomentShutdown
	}
	return logging.MomentServe
}

// boundPort is the port of the address the server holds.
func boundPort(addr string) (int, error) {
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		return 0, fmt.Errorf("serve: the bound address: %w", err)
	}
	return strconv.Atoi(port)
}

// logged writes a failure to the log at the moment it happened, by its kind
// alone, with what else the table lets the line say — the database of a failed
// migration — and marks it as written.
func logged(log *slog.Logger, moment string, err error, fields ...any) error {
	log.Error(logging.EventFailure, append([]any{logging.FieldMoment, moment, logging.FieldErrorKind, logging.ErrorKind(err)}, fields...)...)
	return fmt.Errorf("%w: %s: %w", errLogged, moment, err)
}

// startupFailed is what serve returns when the service could not start. A
// start cut short by the stop that was asked for is that stop, not a failure:
// a platform may take an instance away while it is still starting. fields are
// what else the line says: the database that did not open.
func startupFailed(ctx context.Context, log *slog.Logger, err error, fields ...any) error {
	if ctx.Err() != nil && errors.Is(err, context.Canceled) {
		log.Info(logging.EventShutdown, logging.FieldStarted, false)
		return nil
	}
	return logged(log, logging.MomentStartup, err, fields...)
}

// readPackages reads the folder of the packages of the release modules.json
// pins, or, local, of the release whose pin the folder holds.
func readPackages(dir string, local bool) (*packages.Set, error) {
	if local {
		return packages.ReadLocal(dir)
	}
	modules, err := modulesConfig()
	if err != nil {
		return nil, err
	}
	return packages.Read(dir, modules)
}

// moduleIDs is a deployment's list of modules as the format types its IDs,
// nil for no list.
func moduleIDs(list []string) []formatv0.ModuleID {
	if list == nil {
		return nil
	}
	ids := make([]formatv0.ModuleID, 0, len(list))
	for _, id := range list {
		ids = append(ids, formatv0.ModuleID(id))
	}
	return ids
}

// listRefused is the refusal of the list of modules the variable name holds, as
// the configuration's refusals name theirs.
func listRefused(name string, err error) error {
	return fmt.Errorf("%w: %s: %w", config.ErrInvalid, name, err)
}

// newSignin builds the port to the sign-in service; a test of serve puts a fake
// of its own here, for want of a Firebase project.
var newSignin = func(ctx context.Context, o authn.Options) (authn.Port, error) { return authn.New(ctx, o) }

// openFailed is what did not open, with the database it is of; none for the
// sign-in service.
type openFailed struct {
	database string
	err      error
}

func (o *openFailed) Error() string { return "serve: open " + o.database + ": " + o.err.Error() }

func (o *openFailed) Unwrap() error { return o.err }

// fields is what the line of the failure says beside its kind: the database.
func (o *openFailed) fields() []any {
	if o.database == "" {
		return nil
	}
	return []any{logging.FieldDatabase, o.database}
}

// ports is what the requests and the daily job run on: the database api, the
// rights and the sign-in service.
type ports struct {
	pool   *pgxpool.Pool
	rights *authz.Rights
	signin authn.Port
}

// close closes the databases; the sign-in service holds nothing to close.
func (p ports) close() {
	p.rights.Close()
	p.pool.Close()
}

// openPorts opens the ports: the database api through the pooler, checked by a
// ping so that a wrong string fails the start and not the first request; the
// rights, which find their store and model or refuse; and the port to the
// sign-in service. What opened before a failure is closed.
func openPorts(ctx context.Context, database, openfga config.Secret, projectID string, credentials config.Secret) (ports, error) {
	pool, err := store.Open(ctx, database.Reveal())
	if err == nil {
		if err = pool.Ping(ctx); err != nil {
			pool.Close()
		}
	}
	if err != nil {
		return ports{}, &openFailed{database: logging.DatabaseAPI, err: err}
	}
	rights, err := authz.Open(ctx, openfga.Reveal())
	if err != nil {
		pool.Close()
		return ports{}, &openFailed{database: logging.DatabaseOpenFGA, err: err}
	}
	signin, err := newSignin(ctx, authn.Options{ProjectID: projectID, Credentials: []byte(credentials.Reveal())})
	if err != nil {
		rights.Close()
		pool.Close()
		return ports{}, &openFailed{err: err}
	}
	return ports{pool: pool, rights: rights, signin: signin}, nil
}

// open opens what the requests run on, with the handlers on it and on the
// catalog of the packages; close closes it.
func open(ctx context.Context, opens *config.Serve, cat *catalog.Catalog, attempts *learning.Service,
	options ...account.Option) (rpc.Deps, rpc.Handlers, func(), error) {
	p, err := openPorts(ctx, opens.DatabaseURL, opens.OpenFGADatabaseURL, opens.FirebaseProjectID, opens.FirebaseCredentials)
	if err != nil {
		return rpc.Deps{}, rpc.Handlers{}, nil, err
	}
	// The handlers write the tuples of the profiles they make.
	handlers := rpc.Handlers{
		Account:  account.New(p.pool, p.rights, p.signin, append([]account.Option{account.WithGoals(attempts.Goals(p.pool))}, options...)...),
		Module:   cat.Modules(p.pool),
		Package:  cat.Packages(p.pool),
		Learning: attempts.Learning(p.pool),
		Attempt:  attempts.Attempts(p.pool),
		Progress: attempts.Progress(p.pool, p.rights),
		Work:     attempts.Works(p.pool, p.rights),
		Paper:    attempts.Paper(p.pool),
	}
	return rpc.Deps{Signin: p.signin, DB: p.pool, Rights: p.rights}, handlers, p.close, nil
}

// closeWithin runs closeAll, and waits for it no longer than timeout: a process on
// its way out leaves what is still closing to the exit.
func closeWithin(timeout time.Duration, closeAll func()) {
	done := make(chan struct{})
	go func() {
		defer close(done)
		closeAll()
	}()
	select {
	case <-done:
	case <-time.After(timeout):
	}
}
