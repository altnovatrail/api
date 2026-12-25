package logging

import (
	"log/slog"
	"regexp"
	"time"
)

// The table of the log: every event a line may be, and every field it may
// carry. A line's message is its event's name. A field is a key with a rule
// for its value, and an event names the fields it may carry; whatever a line
// carries beyond that is dropped before it is written (see guard).
//
// The table is what holds the log to events, codes, times and versions, and no
// direct identifier, IP address, work, reading or hint text. So a field holds a
// number, a flag, a duration, a word from a closed set, a build's identity in
// its own shape, or a kind this package made itself (see ErrorKind) — never
// free text. A new event, or a new field, comes with the code that writes it,
// as a row here, and the test of the table holds every row to its rules.

// The events of the service's own lines.
const (
	// EventStartup is the line that says a revision has started, which build it
	// runs, and what it declared for admission to AI. The delivery finds a
	// revision's release by it.
	EventStartup = "startup"
	// EventStopping is the line that says a stop was asked for.
	EventStopping = "stopping"
	// EventStopped is the line that says the server has drained.
	EventStopped = "stopped"
	// EventShutdown is the last line of a process that stopped as asked.
	EventShutdown = "shutdown"
	// EventFailure is a failure nobody asked for, at a moment of the closed set
	// the field moment names, and in the daily job, at which of its steps.
	EventFailure = "failure"
	// EventPanic is a panic a handler raised and the server recovered.
	EventPanic = "panic"
	// EventMigrated is the line that says the migrations of a database ran: how many
	// it applied, the version the schema is at, and, for the rights', whether it
	// made the store and wrote the model.
	EventMigrated = "migrated"
	// EventRequest is the line of a request of the protocol: its method, its
	// code, the cause of a refusal, the class of a refused token, how long it
	// ran and, when it failed, the kind of the failure — never its body,
	// headers, address or an ID. The path of a Connect GET holds the message,
	// so the method is written, not the path.
	EventRequest = "request"
	// EventSwept is the line of a step of the daily job or of the job after a
	// rollout: which step, how many it did and failed, and whether it went to
	// its end — counts alone, never an ID of what it did them to.
	EventSwept = "swept"
	// EventPackagesLaid is the line of api packages that laid the packages of
	// the pinned release of modules into a folder: the release, and how many
	// packages and files of their device parts it laid.
	EventPackagesLaid = "packages_laid"
	// EventPackageFile is the line of a request for a file of a device part,
	// which is no method of Connect: its HTTP status, how long it ran and, when
	// it failed, the kind of the failure — never its path, which names the
	// package and the file.
	EventPackageFile = "package_file"
	// EventAdmission is the line of api check that says what it found the
	// deployment to declare for admission to AI: the version of the table,
	// whether a file of facts was given, and the least stage and whether it was
	// named, so that the operator sees what is missing — never a provider, a
	// fact or a path.
	EventAdmission = "admission"
	// EventAIUsage is the line of what one model of a call of AI took, beside
	// the line of the request that made the call: the method, the provider and
	// the model, its tokens — those of the cache apart —, how the call ended
	// and how long it took, and the model's own time, retries and first text —
	// never the work, what was read or what failed in its words.
	EventAIUsage = "ai_usage"
	// EventQuotaExhausted is the line of a call of platform AI that the quota
	// did not hold, so that it made no call, beside the line of its request:
	// the method and the cap it met — never an ID, a sum or an offset. The unit
	// economics count them by the day.
	EventQuotaExhausted = "quota_exhausted"
	// EventPlatformLimit is the line of a refusal of the provider by its limit
	// on the platform's key, which closed platform AI to all until the operator
	// opens it again: the method alone. It is the operator's signal.
	EventPlatformLimit = "platform_limit"
	// EventPlatformAIOpened is the line of api reopen, which opened platform AI
	// again: whether it was closed.
	EventPlatformAIOpened = "platform_ai_opened"
	// EventTaskReported is the line of an adult's report of a task itself, beside
	// the line of the request that brought it: the module, its version, the task
	// and the reason — never what the person wrote or an ID of theirs. It is the
	// operator's signal, and the deployment mails them by it.
	EventTaskReported = "task_reported"
)

// unregisteredEvent replaces the message of a line whose event the table does
// not know. The message itself is not written: it might be anything.
const unregisteredEvent = "unregistered_event"

// The fields.
const (
	FieldVersion       = "version"
	FieldCommit        = "commit"
	FieldDate          = "date"
	FieldPort          = "port"
	FieldDeployed      = "deployed"
	FieldStarted       = "started"
	FieldCutShort      = "cut_short"
	FieldMoment        = "moment"
	FieldErrorKind     = "error_kind"
	FieldPanicKind     = "panic_kind"
	FieldApplied       = "applied"
	FieldSchemaVersion = "schema_version"
	FieldDatabase      = "database"
	FieldStoreCreated  = "store_created"
	FieldModelWritten  = "model_written"
	FieldMethod        = "method"
	FieldCode          = "code"
	FieldCause         = "cause"
	FieldTokenClass    = "token_class"
	FieldDurationMS    = "duration_ms"
	FieldStep          = "step"
	FieldDone          = "done"
	FieldFailed        = "failed"
	FieldFinished      = "finished"
	// FieldModulesRelease is the release of modules that modules.json pins.
	FieldModulesRelease = "modules_release"
	FieldPackages       = "packages"
	FieldFiles          = "files"
	// FieldStatus is the HTTP status of an answer.
	FieldStatus = "status"
	// FieldAdmissionTable is the version of the admission table, MAJOR.MINOR.
	FieldAdmissionTable = "admission_table"
	// FieldFactsFile says whether the deployment named a file of facts.
	FieldFactsFile = "facts_file"
	// FieldRung is the least stage of the rule of admission of models.
	FieldRung = "rung"
	// FieldRungSet says whether the deployment named the stage, rather than
	// taking full by default.
	FieldRungSet = "rung_set"
	// FieldPlatformKeys is how many providers the platform holds a key of.
	FieldPlatformKeys = "platform_keys"
	// FieldTutorStub says whether tutor's calls go to the stub of the dev mode,
	// which calls no provider.
	FieldTutorStub = "tutor_stub"
	// FieldDebugModels says whether API_DEBUG_MODELS gives every account of a
	// local run the right of the debug mode.
	FieldDebugModels = "debug_models"
	// FieldReadingMode is the mode tutor reads handwriting by, pair or single.
	FieldReadingMode = "reading_mode"
	// FieldLegalDir says whether the deployment names a folder of its own legal
	// texts, rather than serving those of spec's tag.
	FieldLegalDir = "legal_dir"
	// FieldOutcomeCause is the cause of the outcome of an answer that was no
	// refusal: a call of AI that gave no reading.
	FieldOutcomeCause = "outcome_cause"
	// FieldProvider is a provider of AI, by its code in the admission table.
	FieldProvider = "provider"
	// FieldModel is a model of a provider, by the ID the provider answered with.
	FieldModel = "model"
	// FieldInputTokens is the input of a call of a model without the cache, as
	// tutor counts it; FieldCacheWriteTokens, what it wrote to the provider's
	// cache, for every time the cache keeps a write, and FieldCacheReadTokens,
	// what it read from it: the three add up to the call's input.
	FieldInputTokens      = "input_tokens"
	FieldCacheWriteTokens = "cache_write_tokens"
	FieldCacheReadTokens  = "cache_read_tokens"
	FieldOutputTokens     = "output_tokens"
	FieldThinkingTokens   = "thinking_tokens"
	// FieldAIOutcome is how a call of AI ended, in a word of AIOutcomes.
	FieldAIOutcome = "ai_outcome"
	// FieldWordsCheck is the check that turned the tutor's words down, so that
	// the learner read the fallback text: a word of WordsChecks.
	FieldWordsCheck = "words_check"
	// FieldKeyCheck is how the check of an own key ended, in a word of
	// KeyChecks — never the key or its provider.
	FieldKeyCheck = "key_check"
	// FieldCostMicroUSD is what a call of a model cost by tutor's prices, in
	// whole micro-dollars: at its worst when its tokens are not its whole bill.
	FieldCostMicroUSD = "cost_micro_usd"
	// FieldBilled says the tokens of a call of a model are its whole bill.
	FieldBilled = "billed"
	// FieldModelMS is how long a call of one model took at tutor, its SDK's
	// retries counted in (Usage.Latency): of a pair, which reader held the
	// call, beside the call's own duration_ms.
	FieldModelMS = "model_ms"
	// FieldRetries is how many times the SDK sent a call of a model again.
	FieldRetries = "retries"
	// FieldFirstTokenMS is when the first text of a model's answer came, from
	// the attempt that answered: 0 where none came.
	FieldFirstTokenMS = "first_token_ms"
	// FieldQuotaCap is the cap of the quota a call met: a word of QuotaCaps.
	FieldQuotaCap = "quota_cap"
	// FieldWasClosed says platform AI was closed when the operator opened it.
	FieldWasClosed = "was_closed"
	// FieldModule is a module by its ID, FieldModuleVersion its version, and
	// FieldTask a task of it by its local ID.
	FieldModule        = "module"
	FieldModuleVersion = "module_version"
	FieldTask          = "task"
	// FieldReason is what a report says is wrong, in a word of ReportReasons.
	FieldReason = "reason"

	// fieldDropped is how many fields guard dropped from the line. guard
	// writes it itself, on every event; a caller cannot.
	fieldDropped = "dropped_fields"
)

// The moments of a failure: the value set of FieldMoment.
const (
	MomentStartup   = "startup"
	MomentServe     = "serve"
	MomentShutdown  = "shutdown"
	MomentMigrate   = "migrate"
	MomentInvite    = "invite"
	MomentCountries = "countries"
	MomentSweep     = "sweep"
	MomentPackages  = "packages"
	MomentAfter     = "after"
	MomentReports   = "reports"
	MomentTariff    = "tariff"
	MomentReopen    = "reopen"
	MomentDebug     = "debug_access"
	MomentTasks     = "tasks"
	// MomentProgress is the note of a later model of a Check going, a warning:
	// the Check goes on.
	MomentProgress = "check_progress"
)

// The steps of the daily job, of the job after a rollout and of the pass after
// the stop of a task: the value set of FieldStep.
const (
	StepMarks               = "marks"
	StepIdleAccounts        = "idle_accounts"
	StepIdleProfiles        = "idle_profiles"
	StepDeactivatedAccounts = "deactivated_accounts"
	StepDeactivatedProfiles = "deactivated_profiles"
	StepGoneModules         = "gone_modules"
	StepGoneAttempts        = "gone_attempts"
	StepGoneRuns            = "gone_runs"
	StepStoppedAttempts     = "stopped_attempts"
	StepAbandonedAttempts   = "abandoned_attempts"
	StepEvidence            = "evidence"
	StepAbandonedRuns       = "abandoned_runs"
	StepUsers               = "users"
	StepTuples              = "tuples"
	StepConsentRecords      = "consent_records"
	StepProblemReports      = "problem_reports"
	StepGoalEnds            = "goal_ends"
	StepQuota               = "quota"
	StepKeys                = "keys"
	StepChangelog           = "changelog"
)

// Steps is every step of the daily job, in the order it takes them.
var Steps = []string{StepMarks, StepIdleAccounts, StepIdleProfiles, StepDeactivatedAccounts, StepDeactivatedProfiles, StepGoneAttempts, StepGoneRuns, StepStoppedAttempts, StepAbandonedAttempts, StepEvidence, StepAbandonedRuns, StepUsers, StepTuples, StepConsentRecords, StepProblemReports, StepGoalEnds, StepQuota, StepKeys, StepChangelog}

// AfterSteps is every step of the job after a rollout, in the order it takes
// them: the deletion of the rows of the modules that left, which only the new
// image, once it takes all traffic, may judge — a daily pass on an image older
// than a rollout would take a module new since for one that left —, and the
// steps of the daily job that close what the image no longer gives and what is
// open on the stopped tasks.
var AfterSteps = []string{StepGoneModules, StepGoneAttempts, StepGoneRuns, StepStoppedAttempts}

// StopSteps is every step of the pass that follows the operator's stop of a
// task.
var StopSteps = []string{StepStoppedAttempts}

// The databases api migrates: the value set of FieldDatabase.
const (
	DatabaseAPI     = "api"
	DatabaseOpenFGA = "openfga"
)

// events is every event and the fields it may carry.
var events = map[string][]string{
	EventStartup: {FieldVersion, FieldCommit, FieldDate, FieldPort, FieldDeployed, FieldModulesRelease, FieldPackages,
		FieldAdmissionTable, FieldFactsFile, FieldRung, FieldRungSet, FieldPlatformKeys, FieldTutorStub, FieldReadingMode, FieldDebugModels, FieldLegalDir},
	EventStopping: {},
	EventStopped:  {FieldCutShort},
	EventShutdown: {FieldStarted},
	EventFailure:  {FieldMoment, FieldErrorKind, FieldDatabase, FieldStep},
	EventPanic:    {FieldPanicKind},
	EventMigrated: {FieldDatabase, FieldApplied, FieldSchemaVersion, FieldStoreCreated, FieldModelWritten},
	EventRequest: {FieldMethod, FieldCode, FieldCause, FieldTokenClass, FieldDurationMS, FieldErrorKind, FieldOutcomeCause,
		FieldWordsCheck, FieldKeyCheck},
	EventSwept:        {FieldStep, FieldDone, FieldFailed, FieldFinished},
	EventPackagesLaid: {FieldModulesRelease, FieldPackages, FieldFiles},
	EventPackageFile:  {FieldStatus, FieldDurationMS, FieldErrorKind},
	EventAdmission:    {FieldAdmissionTable, FieldFactsFile, FieldRung, FieldRungSet, FieldPlatformKeys, FieldTutorStub, FieldReadingMode, FieldDebugModels, FieldLegalDir},
	EventAIUsage: {FieldMethod, FieldProvider, FieldModel, FieldInputTokens, FieldCacheWriteTokens, FieldCacheReadTokens,
		FieldOutputTokens, FieldThinkingTokens, FieldAIOutcome, FieldDurationMS, FieldCostMicroUSD, FieldBilled, FieldModelMS, FieldRetries, FieldFirstTokenMS},
	EventQuotaExhausted:   {FieldMethod, FieldQuotaCap},
	EventPlatformLimit:    {FieldMethod},
	EventPlatformAIOpened: {FieldWasClosed},
	EventTaskReported:     {FieldModule, FieldModuleVersion, FieldTask, FieldReason},
}

// rule is what a field's value must be: of a kind, and a string also of a
// closed set or of a shape.
type rule struct {
	kind slog.Kind
	// values is the closed set a string must be one of.
	values []string
	// shape is what a string must look like, when it is no word of a set but
	// a value of the build, such as its version.
	shape func(string) bool
}

// fields is every field and its rule.
var fields = map[string]rule{
	FieldVersion:          {kind: slog.KindString, shape: matches(versionShape)},
	FieldCommit:           {kind: slog.KindString, shape: matches(commitShape)},
	FieldDate:             {kind: slog.KindString, shape: isBuildDate},
	FieldPort:             {kind: slog.KindInt64},
	FieldDeployed:         {kind: slog.KindBool},
	FieldStarted:          {kind: slog.KindBool},
	FieldCutShort:         {kind: slog.KindBool},
	FieldMoment:           {kind: slog.KindString, values: []string{MomentStartup, MomentServe, MomentShutdown, MomentMigrate, MomentInvite, MomentCountries, MomentSweep, MomentPackages, MomentAfter, MomentReports, MomentTariff, MomentReopen, MomentDebug, MomentTasks, MomentProgress}},
	FieldErrorKind:        {kind: slog.KindLogValuer},
	FieldPanicKind:        {kind: slog.KindLogValuer},
	FieldApplied:          {kind: slog.KindInt64},
	FieldSchemaVersion:    {kind: slog.KindInt64},
	FieldDatabase:         {kind: slog.KindString, values: []string{DatabaseAPI, DatabaseOpenFGA}},
	FieldStoreCreated:     {kind: slog.KindBool},
	FieldModelWritten:     {kind: slog.KindBool},
	FieldMethod:           {kind: slog.KindString, shape: matches(methodShape)},
	FieldCode:             {kind: slog.KindString, values: Codes},
	FieldCause:            {kind: slog.KindString, shape: matches(causeShape)},
	FieldTokenClass:       {kind: slog.KindString, values: TokenClasses},
	FieldDurationMS:       {kind: slog.KindInt64},
	FieldStep:             {kind: slog.KindString, values: append([]string{StepGoneModules}, Steps...)},
	FieldDone:             {kind: slog.KindInt64},
	FieldFailed:           {kind: slog.KindInt64},
	FieldFinished:         {kind: slog.KindBool},
	FieldModulesRelease:   {kind: slog.KindString, shape: matches(releaseShape)},
	FieldPackages:         {kind: slog.KindInt64},
	FieldFiles:            {kind: slog.KindInt64},
	FieldStatus:           {kind: slog.KindInt64},
	FieldAdmissionTable:   {kind: slog.KindString, shape: matches(tableShape)},
	FieldFactsFile:        {kind: slog.KindBool},
	FieldRung:             {kind: slog.KindString, values: Rungs},
	FieldRungSet:          {kind: slog.KindBool},
	FieldPlatformKeys:     {kind: slog.KindInt64},
	FieldTutorStub:        {kind: slog.KindBool},
	FieldDebugModels:      {kind: slog.KindBool},
	FieldReadingMode:      {kind: slog.KindString, values: ReadingModes},
	FieldLegalDir:         {kind: slog.KindBool},
	FieldOutcomeCause:     {kind: slog.KindString, shape: matches(causeShape)},
	FieldProvider:         {kind: slog.KindString, values: Providers},
	FieldModel:            {kind: slog.KindString, shape: matches(modelShape)},
	FieldInputTokens:      {kind: slog.KindInt64},
	FieldCacheWriteTokens: {kind: slog.KindInt64},
	FieldCacheReadTokens:  {kind: slog.KindInt64},
	FieldOutputTokens:     {kind: slog.KindInt64},
	FieldThinkingTokens:   {kind: slog.KindInt64},
	FieldAIOutcome:        {kind: slog.KindString, values: AIOutcomes},
	FieldWordsCheck:       {kind: slog.KindString, values: WordsChecks},
	FieldKeyCheck:         {kind: slog.KindString, values: KeyChecks},
	FieldCostMicroUSD:     {kind: slog.KindInt64},
	FieldBilled:           {kind: slog.KindBool},
	FieldModelMS:          {kind: slog.KindInt64},
	FieldRetries:          {kind: slog.KindInt64},
	FieldFirstTokenMS:     {kind: slog.KindInt64},
	FieldQuotaCap:         {kind: slog.KindString, values: QuotaCaps},
	FieldWasClosed:        {kind: slog.KindBool},
	FieldModule:           {kind: slog.KindString, shape: matches(moduleShape)},
	FieldModuleVersion:    {kind: slog.KindString, shape: matches(moduleVersionShape)},
	FieldTask:             {kind: slog.KindString, shape: matches(taskShape)},
	FieldReason:           {kind: slog.KindString, values: ReportReasons},
}

// The shapes of the build's identity, as the justfile's build stamps it: a
// version is "dev", a tag of semver — a prerelease too, v0.2.0-rc.1 — with how
// far past it the build is (git describe), or a commit when no tag is behind
// it; the last two may be dirty.
var (
	versionShape = regexp.MustCompile(`^(dev|v\d+\.\d+\.\d+(-[0-9A-Za-z]+(\.[0-9A-Za-z]+)*)?(-\d+-g[0-9a-f]{7,40})?(-dirty)?|[0-9a-f]{7,40}(-dirty)?)$`)
	commitShape  = regexp.MustCompile(`^(unknown|[0-9a-f]{7,40})$`)
	// releaseShape is a tag of a release of modules, as modules.json pins it:
	// the form internal/packages holds it to, with no leading zeros.
	releaseShape = regexp.MustCompile(`^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$`)
	// tableShape is the version of the admission table, MAJOR.MINOR.
	tableShape = regexp.MustCompile(`^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$`)
)

func matches(shape *regexp.Regexp) func(string) bool { return shape.MatchString }

// isBuildDate accepts what the build stamps, a time in RFC 3339, or "unknown".
func isBuildDate(value string) bool {
	if value == "unknown" {
		return true
	}
	_, err := time.Parse(time.RFC3339, value)
	return err == nil
}

// The values of a request's line. A method is one of the contract's,
// /novatrail.api.v1.<Service>/<Method>, and a cause one of its enum Cause; both
// are names of the contract, never a value of a request. rpc's tests hold these
// sets to the contract, to Connect's codes and to authn's classes.
var (
	methodShape = regexp.MustCompile(`^/novatrail\.api\.v1\.[A-Z][A-Za-z]*Service/[A-Z][A-Za-z]*$`)
	causeShape  = regexp.MustCompile(`^CAUSE_[A-Z_]+$`)
)

// Codes is the value set of FieldCode: Connect's codes in Connect's words, and
// ok for a request that was not refused.
var Codes = []string{
	"ok", "canceled", "unknown", "invalid_argument", "deadline_exceeded", "not_found",
	"already_exists", "permission_denied", "resource_exhausted", "failed_precondition",
	"aborted", "out_of_range", "unimplemented", "internal", "unavailable", "data_loss",
	"unauthenticated",
}

// TokenClasses is the value set of FieldTokenClass: the classes of a refused
// token, in authn's words.
var TokenClasses = []string{"expired", "invalid", "revoked", "no_user", "disabled", "failed"}

// Rungs is the value set of FieldRung: the stages of tutor's rule of admission
// of models, in tutor's codes. admission's tests hold the set to config's.
var Rungs = []string{"author", "full"}

// ReadingModes is the value set of FieldReadingMode: the modes of tutor's
// reading of handwriting, in its codes. admission's tests hold the set to
// config's and tutor's.
var ReadingModes = []string{"pair", "single"}

// Providers is the value set of FieldProvider: the providers of the admission
// table, by their codes. admission's tests hold the set to the table.
var Providers = []string{"anthropic", "google", "openai"}

// AIOutcomes is the value set of FieldAIOutcome: how a call of tutor ended, in
// tutor's kinds.
var AIOutcomes = []string{"answered", "failed", "limit_reached", "not_admitted", "key_refused"}

// The checks of the tutor's words that may turn them down, the value set of
// FieldWordsCheck: the question is empty; the leak check of module-kit found a
// key or a leak phrase of the task in it; or its form is no hint's, by tutor's
// words.
const (
	WordsCheckEmpty = "empty"
	WordsCheckLeak  = "leak"
	WordsCheckForm  = "form"
)

// WordsChecks is the value set of FieldWordsCheck.
var WordsChecks = []string{WordsCheckEmpty, WordsCheckLeak, WordsCheckForm}

// The ends of the check of an own key, the value set of FieldKeyCheck: the
// contract's OwnKeyCheck in its own words, and "unanswered" for a provider that
// gave no answer, OWN_KEY_CHECK_UNSPECIFIED with CAUSE_AI_FAILURE.
const (
	KeyCheckAccepted       = "accepted"
	KeyCheckInvalid        = "invalid"
	KeyCheckNoPermission   = "no_permission"
	KeyCheckProviderClosed = "provider_closed"
	KeyCheckUnanswered     = "unanswered"
)

// KeyChecks is the value set of FieldKeyCheck.
var KeyChecks = []string{KeyCheckAccepted, KeyCheckInvalid, KeyCheckNoPermission, KeyCheckProviderClosed, KeyCheckUnanswered}

// QuotaCaps is the value set of FieldQuotaCap: the cap of the profile, of the
// account, or a tariff with no caps, in the words of quota.Spent. quota's tests
// hold the set to its words.
var QuotaCaps = []string{"profile", "account", "tariff"}

// ReportReasons is the value set of FieldReason: the kinds of a problem report,
// as the database keeps them. learning's tests hold the set to the contract's.
var ReportReasons = []string{"wrong", "unclear", "not_for_age", "harmful", "personal", "other", "wrong_verdict"}

// The shapes of a task of a module, by the module format: a module's ID,
// <publisher>/<name>, its version, X.Y.Z, and the local ID of a task.
var (
	moduleShape        = regexp.MustCompile(`^[a-z][a-z0-9]*(-[a-z0-9]+)*/[a-z][a-z0-9]*(-[a-z0-9]+)*$`)
	moduleVersionShape = regexp.MustCompile(`^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$`)
	taskShape          = regexp.MustCompile(`^[a-z][a-z0-9]*(-[a-z0-9]+)*$`)
)

// modelShape is a model's ID as a provider answers with it: lowercase letters,
// digits, dots, dashes and underscores, as "claude-opus-5-5" — no free text.
var modelShape = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)
