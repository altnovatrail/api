// Package rpc is api's server of the contract novatrail.api.v1, on Connect v2:
// the methods of the contract, its codecs, and the interceptors every request
// goes through — its line of the log, its time limit and the checks, which run
// before any handler. A method with no handler answers unimplemented.
package rpc

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	"connectrpc.com/connect/v2/connectproto"
	"github.com/altnovatrail/spec/contracts/novatrail/api/v1/apiv1connect"

	"github.com/altnovatrail/api/internal/authn"
	"github.com/altnovatrail/api/internal/config"
	"github.com/altnovatrail/api/internal/deletion"
	"github.com/altnovatrail/api/internal/logging"
)

// Deps is what the server runs on.
type Deps struct {
	// Signin is the sign-in service.
	Signin authn.Port
	// DB is the pool of the database api.
	DB DB
	// Rights is api's rights in OpenFGA.
	Rights Rights
	// Log is the service's log.
	Log *slog.Logger
	// RequestTimeout is the longest a request may run.
	RequestTimeout time.Duration
	// PaperRequestTimeout is the longest a request of paperMethods may run.
	PaperRequestTimeout time.Duration
	// GrownUpRequestTimeout is the longest a request of grown-up mode may run.
	GrownUpRequestTimeout time.Duration
}

// Handlers are the methods of the contract that api serves. A service left
// unset answers unimplemented; the tests set the one they need.
type Handlers struct {
	Account  apiv1connect.AccountServiceHandler
	Attempt  apiv1connect.AttemptServiceHandler
	Learning apiv1connect.LearningServiceHandler
	Module   apiv1connect.ModuleServiceHandler
	Package  apiv1connect.PackageServiceHandler
	Progress apiv1connect.ProgressServiceHandler
	Legal    apiv1connect.LegalServiceHandler
	Work     apiv1connect.WorkServiceHandler
	Paper    apiv1connect.PaperServiceHandler
	// Debug is the debug mode, set on a run whose tutor has its own adapters with
	// the key of Anthropic; unset, each method answers unimplemented.
	Debug apiv1connect.DebugServiceHandler
}

// NewServer is the server of the contract, with every method registered and
// every interceptor in its order: the log's line outermost, so that it sees
// every refusal, then the time limit, then the checks.
func NewServer(d Deps, h Handlers) *connect.Server {
	gone := deletion.New(d.DB, d.Rights, d.Signin)
	c := &checks{signin: d.Signin, db: d.DB, rights: d.Rights, userGone: gone.Account, now: time.Now}
	server := connect.NewServer(logged(d.Log), limited(d.RequestTimeout, d.PaperRequestTimeout, d.GrownUpRequestTimeout), c.intercept)
	register(server, h)
	return server
}

func register(server *connect.Server, h Handlers) {
	apiv1connect.RegisterAccountServiceHandler(server, or[apiv1connect.AccountServiceHandler](h.Account, apiv1connect.UnimplementedAccountServiceHandler{}))
	apiv1connect.RegisterAttemptServiceHandler(server, or[apiv1connect.AttemptServiceHandler](h.Attempt, apiv1connect.UnimplementedAttemptServiceHandler{}))
	apiv1connect.RegisterLearningServiceHandler(server, or[apiv1connect.LearningServiceHandler](h.Learning, apiv1connect.UnimplementedLearningServiceHandler{}))
	apiv1connect.RegisterModuleServiceHandler(server, or[apiv1connect.ModuleServiceHandler](h.Module, apiv1connect.UnimplementedModuleServiceHandler{}))
	apiv1connect.RegisterPackageServiceHandler(server, or[apiv1connect.PackageServiceHandler](h.Package, apiv1connect.UnimplementedPackageServiceHandler{}))
	apiv1connect.RegisterProgressServiceHandler(server, or[apiv1connect.ProgressServiceHandler](h.Progress, apiv1connect.UnimplementedProgressServiceHandler{}))
	apiv1connect.RegisterLegalServiceHandler(server, or[apiv1connect.LegalServiceHandler](h.Legal, apiv1connect.UnimplementedLegalServiceHandler{}))
	apiv1connect.RegisterWorkServiceHandler(server, or[apiv1connect.WorkServiceHandler](h.Work, apiv1connect.UnimplementedWorkServiceHandler{}))
	apiv1connect.RegisterPaperServiceHandler(server, or[apiv1connect.PaperServiceHandler](h.Paper, apiv1connect.UnimplementedPaperServiceHandler{}))
	apiv1connect.RegisterDebugServiceHandler(server, or[apiv1connect.DebugServiceHandler](h.Debug, apiv1connect.UnimplementedDebugServiceHandler{}))
}

// or is the handler set, or the one that answers unimplemented.
func or[H any](set, unimplemented H) H {
	if any(set) == nil {
		return unimplemented
	}
	return set
}

// Mount puts the server's methods on mux, with the contract's codecs: binary
// protobuf, and JSON for debugging, written with the protobuf names. The JSON
// codec of Connect discards unknown fields already. A message larger than
// MaxMessage is refused resource_exhausted before it is decoded.
func Mount(mux *http.ServeMux, server *connect.Server) {
	json := connectproto.NewJSONCodec()
	json.MarshalOptions.UseProtoNames = true
	connecthttp.Mount(mux, server, connecthttp.WithCodecs(connectproto.NewBinaryCodec(), json),
		connecthttp.WithReadMaxBytes(MaxMessage))
}

// MaxMessage is the largest message of a request the server reads, in bytes:
// 11 MiB, as the contract names it. The largest messages of the contract are
// those of a task from paper, whose images are at most 4 MiB each; a stored
// work is at most 4 MiB, and the crop of a handwriting sheet, at most 1568 px a
// side in grey of 8 bits, is under 2.5 MB even if PNG compressed nothing.
const MaxMessage = 11 << 20

// paperMethods are the methods whose calls of a task from paper ask up to three
// models in turn, and so run for the time limit of paper: the finding of the
// tasks, the reading of a statement, the submission of a work, a task of a
// module's among them, the opening words, which check the work as it stands, and
// a question to the tutor, which checks it too while the attempt keeps no Check.
var paperMethods = map[string]bool{
	apiv1connect.PaperServiceFindTasksProcedure:         true,
	apiv1connect.AttemptServiceReadStatementProcedure:   true,
	apiv1connect.AttemptServiceSubmitWorkProcedure:      true,
	apiv1connect.AttemptServiceGetOpeningWordsProcedure: true,
	apiv1connect.AttemptServiceAskTutorProcedure:        true,
}

// limited cuts a request short at its time limit, that of paper for
// paperMethods and grown-up mode's for AskGrownUp, whose drawing has a budget
// of its own; a shorter Connect-Timeout-Ms of the client's still holds. No
// limit given is the default one, never none, and never one that has run out
// before the request began.
func limited(timeout, paper, grownUp time.Duration) connect.ServerInterceptor {
	if timeout <= 0 {
		timeout = config.DefaultRequestTimeout
	}
	if paper <= 0 {
		paper = config.DefaultPaperRequestTimeout
	}
	if grownUp <= 0 {
		grownUp = config.DefaultGrownUpRequestTimeout
	}
	return func(next connect.ServerFunc) connect.ServerFunc {
		return func(ctx context.Context, spec connect.Spec, stream connect.ServerStream) error {
			limit := timeout
			switch {
			case spec.Procedure == apiv1connect.AttemptServiceAskGrownUpProcedure:
				limit = grownUp
			case paperMethods[spec.Procedure]:
				limit = paper
			}
			ctx, cancel := context.WithTimeout(ctx, limit)
			defer cancel()
			return next(ctx, spec, stream)
		}
	}
}

// note is what a request's line of the log is told by the code that refused it.
type note struct {
	// log is the log itself, for a line that does not wait for the request's end.
	log     *slog.Logger
	cause   string
	class   authn.Class
	failure error
	// outcome is the cause of the outcome of an answer that was no refusal: a call
	// of AI that gave no reading.
	outcome string
	// wordsCheck is the check that turned the tutor's words down.
	wordsCheck string
	// keyCheck is how the check of an own key ended.
	keyCheck string
	// quotaSpent is the cap a call of platform AI met, which made no call.
	quotaSpent string
	// platformLimit says the request closed platform AI for its provider's limit.
	platformLimit bool
	// calls are the calls of AI the request made.
	calls []AICall
	// progress is the failure of the note of a later model of its call, which
	// failed nothing else.
	progress error
}

type noteKey struct{}

// noteOf is the request's note; outside a request, one nobody reads.
func noteOf(ctx context.Context) *note {
	if n, ok := ctx.Value(noteKey{}).(*note); ok {
		return n
	}
	return &note{}
}

// left says whether err, a request's answer, is the end of a request its caller
// cancelled — a page closed or reloaded, a connection lost — and no failure: the
// request is cancelled and that is what its answer comes of, since a dependency
// may fail on a request that is then cancelled. ctx is the one outside the time
// limit, whose end is a deadline.
func left(ctx context.Context, err error) bool {
	return errors.Is(ctx.Err(), context.Canceled) && errors.Is(err, context.Canceled)
}

// logged writes the request's line: its method, code, cause, token class, time
// and the kind of its failure — nothing of the request itself. A request its
// caller cancelled is "canceled", whatever code it was answered with, and no
// error.
func logged(log *slog.Logger) connect.ServerInterceptor {
	return func(next connect.ServerFunc) connect.ServerFunc {
		return func(ctx context.Context, spec connect.Spec, stream connect.ServerStream) error {
			n := &note{log: log}
			start := time.Now()
			// A handler's panic is answered by the server's recovery; its line says
			// which method it was, and it goes on up.
			defer func() {
				if fault := recover(); fault != nil {
					log.ErrorContext(ctx, logging.EventRequest, logging.FieldMethod, spec.Procedure,
						logging.FieldCode, connect.CodeInternal.String(),
						logging.FieldDurationMS, time.Since(start).Milliseconds())
					panic(fault)
				}
			}()
			err := next(context.WithValue(ctx, noteKey{}, n), spec, stream)
			code := "ok"
			if err != nil {
				code = connect.CodeOf(err).String()
			}
			gone := left(ctx, err)
			if gone {
				code = connect.CodeCanceled.String()
			}
			attrs := []any{
				logging.FieldMethod, spec.Procedure,
				logging.FieldCode, code,
				logging.FieldDurationMS, time.Since(start).Milliseconds(),
			}
			if n.cause != "" {
				attrs = append(attrs, logging.FieldCause, n.cause)
			}
			if n.class != 0 {
				attrs = append(attrs, logging.FieldTokenClass, n.class.String())
			}
			if n.outcome != "" {
				attrs = append(attrs, logging.FieldOutcomeCause, n.outcome)
			}
			if n.wordsCheck != "" {
				attrs = append(attrs, logging.FieldWordsCheck, n.wordsCheck)
			}
			if n.keyCheck != "" {
				attrs = append(attrs, logging.FieldKeyCheck, n.keyCheck)
			}
			if n.platformLimit {
				log.WarnContext(ctx, logging.EventPlatformLimit, logging.FieldMethod, spec.Procedure)
			}
			if n.quotaSpent != "" {
				log.InfoContext(ctx, logging.EventQuotaExhausted, logging.FieldMethod, spec.Procedure, logging.FieldQuotaCap, n.quotaSpent)
			}
			if n.progress != nil {
				log.WarnContext(ctx, logging.EventFailure, logging.FieldMoment, logging.MomentProgress,
					logging.FieldErrorKind, logging.ErrorKind(n.progress))
			}
			for _, c := range n.calls {
				if len(c.Usage) == 0 {
					// A call that no model answered still says how it ended.
					log.InfoContext(ctx, logging.EventAIUsage, logging.FieldMethod, spec.Procedure,
						logging.FieldAIOutcome, c.Outcome, logging.FieldDurationMS, c.Duration.Milliseconds())
				}
				for _, u := range c.Usage {
					log.InfoContext(ctx, logging.EventAIUsage, logging.FieldMethod, spec.Procedure,
						logging.FieldProvider, u.Provider, logging.FieldModel, u.Model,
						logging.FieldInputTokens, u.InputTokens, logging.FieldCacheWriteTokens, u.CacheWriteTokens,
						logging.FieldCacheReadTokens, u.CacheReadTokens, logging.FieldOutputTokens, u.OutputTokens,
						logging.FieldThinkingTokens, u.ThinkingTokens, logging.FieldAIOutcome, c.Outcome,
						logging.FieldDurationMS, c.Duration.Milliseconds(), logging.FieldCostMicroUSD, u.CostMicroUSD, logging.FieldBilled, u.Billed,
						logging.FieldModelMS, u.Took.Milliseconds(), logging.FieldRetries, u.Retries, logging.FieldFirstTokenMS, u.FirstToken.Milliseconds())
				}
			}
			level := slog.LevelInfo
			switch {
			case gone:
				attrs = append(attrs, logging.FieldErrorKind, logging.ErrorKind(err))
			case n.failure != nil:
				attrs = append(attrs, logging.FieldErrorKind, logging.ErrorKind(n.failure))
				level = slog.LevelError
			case code == connect.CodeInternal.String() || code == connect.CodeUnknown.String():
				attrs = append(attrs, logging.FieldErrorKind, logging.ErrorKind(err))
				level = slog.LevelError
			}
			log.Log(ctx, level, logging.EventRequest, attrs...)
			return err
		}
	}
}
