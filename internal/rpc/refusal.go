package rpc

import (
	"context"
	"time"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connectproto"
	v1 "github.com/altnovatrail/spec/contracts/novatrail/api/v1"

	"github.com/altnovatrail/api/internal/authn"
	"github.com/altnovatrail/api/internal/logging"
)

// Refuse is a refusal of the contract: an error of Connect with its code and
// the Refusal of its cause as its detail. data, when given, fills the Refusal's
// data. The message is the cause's name, which holds nothing of the request.
// The cause goes to the request's line of the log.
func Refuse(ctx context.Context, code connect.Code, cause v1.Cause, data ...func(*v1.Refusal)) error {
	refusal := &v1.Refusal{Cause: cause}
	for _, fill := range data {
		fill(refusal)
	}
	noteOf(ctx).cause = cause.String()
	err := connect.NewError(code, cause.String())
	// A Refusal of the contract always marshals: the error is ignored.
	detail, _ := connectproto.NewErrorDetail(refusal)
	return err.WithDetail(detail)
}

// AccountGone is the account marked "deleting" or deleted: the checks give it,
// and so does a handler that finds the account gone after them.
func AccountGone(ctx context.Context) error {
	return Refuse(ctx, connect.CodeUnauthenticated, v1.Cause_CAUSE_ACCOUNT_GONE)
}

// Deactivated is a request on an account, or a profile, the owner deactivated,
// that is none of those left open to it: the checks give it, and so does a
// handler that finds the deactivation in its own transaction.
func Deactivated(ctx context.Context) error {
	return Refuse(ctx, connect.CodeFailedPrecondition, v1.Cause_CAUSE_DEACTIVATED)
}

// The other refusals of the checks.
func noAccess(ctx context.Context) error {
	return Refuse(ctx, connect.CodePermissionDenied, v1.Cause_CAUSE_NO_ACCESS)
}

func noProfile(ctx context.Context) error {
	return Refuse(ctx, connect.CodeNotFound, v1.Cause_CAUSE_NO_PROFILE)
}

func freshSignInNeeded(ctx context.Context) error {
	return Refuse(ctx, connect.CodeUnauthenticated, v1.Cause_CAUSE_FRESH_SIGN_IN_NEEDED, func(r *v1.Refusal) {
		r.Data = &v1.Refusal_MaxAuthAgeSeconds{MaxAuthAgeSeconds: int32(authn.FreshFor / time.Second)}
	})
}

// signInAgain is a token that will not do, with no cause: the SDK on the device
// refreshes it, or signs out by itself.
func signInAgain() error { return connect.NewError(connect.CodeUnauthenticated, "") }

// NoteFailure names, in the request's line of the log, a failure that its
// answer does not show: a deletion done in the database whose rest the job
// finishes. The line is an error, with the failure's kind.
func NoteFailure(ctx context.Context, err error) { noteOf(ctx).failure = err }

// Failed is a check or a handler that did not finish — the sign-in service, the
// database, the rights. The client sees the code alone; the log names the
// failure by its kind.
func Failed(ctx context.Context, err error) error {
	noteOf(ctx).failure = err
	return connect.NewError(connect.CodeUnavailable, "").WithCause(err)
}

// NoteOutcome names, in the request's line of the log, the cause of the outcome
// of an answer that is no refusal: a call of AI that gave no reading.
func NoteOutcome(ctx context.Context, cause v1.Cause) { noteOf(ctx).outcome = cause.String() }

// NoteWordsCheck names, in the request's line of the log, the check that turned
// the tutor's words down, in a word of logging.WordsChecks: the learner read
// the fallback text, and the line says why, without the words.
func NoteWordsCheck(ctx context.Context, check string) { noteOf(ctx).wordsCheck = check }

// NoteKeyCheck names, in the request's line of the log, how the check of an own
// key ended, in a word of logging.KeyChecks: never the key or its provider.
func NoteKeyCheck(ctx context.Context, check string) { noteOf(ctx).keyCheck = check }

// AICall is a call of AI as the log writes it: how it ended, in one word of
// logging.AIOutcomes, how long it took, and what each model of it took — no
// content, no key, no identifier.
type AICall struct {
	Outcome  string
	Duration time.Duration
	Usage    []AIUsage
}

// AIUsage is what one call of a model took: its provider and model, its tokens
// — the input without the cache, written to the cache and read from it, which
// add up to its input, the output and the thinking — and what they cost, and
// how long it took at tutor, how many times its SDK sent it again and when its
// first text came.
type AIUsage struct {
	Provider, Model                                string
	InputTokens, CacheWriteTokens, CacheReadTokens int64
	OutputTokens, ThinkingTokens                   int64
	// CostMicroUSD is what it cost by tutor's prices, at its worst when Billed is
	// false: its tokens are not its whole bill.
	CostMicroUSD int64
	Billed       bool
	// Took is the model's own time, its retries counted in; FirstToken, 0 where
	// no text came.
	Took, FirstToken time.Duration
	Retries          int
}

// NoteAICall adds a call of AI to the request's log: a line of each model's
// usage beside the request's line, or one line of how it ended when no model
// answered.
func NoteAICall(ctx context.Context, c AICall) {
	n := noteOf(ctx)
	n.calls = append(n.calls, c)
}

// NoteQuotaSpent names, in the request's log, a call of platform AI that the
// quota did not hold, by the cap it met, in a word of quota.Spent: a line of
// its own beside the request's, with the method and no ID, which the unit
// economics count by the day.
func NoteQuotaSpent(ctx context.Context, spent string) { noteOf(ctx).quotaSpent = spent }

// NotePlatformLimit names, in the request's log, the refusal of the provider by
// its limit on the platform's key that closed platform AI to all: a line of its
// own, with the method and no ID, which is the operator's signal.
func NotePlatformLimit(ctx context.Context) { noteOf(ctx).platformLimit = true }

// TaskReport is an adult's report of a task as the log writes it: the task and
// the reason, a word of logging.ReportReasons — no text, no identifier of a
// person.
type TaskReport struct {
	Module  string
	Version string
	Task    string
	Reason  string
}

// LogTaskReport writes, in the log of the request, a report of a task that the
// request wrote: a line of its own, at once, which is the operator's signal. It
// is called before the report is committed: a process that fell after the commit
// keeps the report, whose repeat under its key writes no line, so a line too
// many is taken over one never written.
func LogTaskReport(ctx context.Context, r TaskReport) {
	if log := noteOf(ctx).log; log != nil {
		log.WarnContext(ctx, logging.EventTaskReported, logging.FieldModule, r.Module, logging.FieldModuleVersion, r.Version,
			logging.FieldTask, r.Task, logging.FieldReason, r.Reason)
	}
}
