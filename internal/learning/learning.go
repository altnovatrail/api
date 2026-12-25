// Package learning runs attempts of tasks: their beginning, the open attempt,
// the submission of the work and its verdict by module-kit, on the options
// tapped and on what tutor read, the hint ladder with the tutor's words and
// their fallback texts, grown-up mode, lesson runs with their segments, and the
// tasks from the learner's paper, found on the photo of a page. It answers the
// methods of LearningService, AttemptService and PaperService, and keeps the
// stored works of WorkService too, whose kind is the attempt's task's.
//
// Every request is a learning request on a profile, whose right the checks hold
// before it, and a profile whose consent is not confirmed is refused. An
// attempt is read by the pair of its profile and its ID, its row held for the
// request: one of another profile, or none, is "not found".
package learning

import (
	"context"
	"errors"
	"sync"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/altnovatrail/engine"
	"github.com/altnovatrail/module-kit/modulepackage"
	v1 "github.com/altnovatrail/spec/contracts/novatrail/api/v1"
	"github.com/altnovatrail/spec/contracts/novatrail/api/v1/apiv1connect"
	"github.com/altnovatrail/spec/types/formatv0"
	"github.com/altnovatrail/tutor"
	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/proto"

	"github.com/altnovatrail/api/internal/admission"
	"github.com/altnovatrail/api/internal/config"
	"github.com/altnovatrail/api/internal/debug"
	"github.com/altnovatrail/api/internal/legal"
	"github.com/altnovatrail/api/internal/model"
	"github.com/altnovatrail/api/internal/packages"
	"github.com/altnovatrail/api/internal/rpc"
	"github.com/altnovatrail/api/internal/stops"
	"github.com/altnovatrail/api/internal/store"
	"github.com/altnovatrail/api/internal/version"
)

// The services the package answers, as the contract names them.
var (
	_ apiv1connect.LearningServiceHandler = (*LearningService)(nil)
	_ apiv1connect.AttemptServiceHandler  = (*AttemptService)(nil)
	_ apiv1connect.WorkServiceHandler     = (*WorkService)(nil)
	_ apiv1connect.PaperServiceHandler    = (*PaperService)(nil)
)

// Service runs the attempts of the profiles on the packages the image holds.
type Service struct {
	set *packages.Set
	// reader reads the work of a handwriting sheet, teller words the tutor's
	// words, and praiser the words after a correct answer: the gate's tutor.
	reader  sheetReader
	teller  wordsTeller
	praiser correctTeller
	// admits says whether a kind of call that reads the work is admitted: the
	// gate's tutor.
	admits admitter
	// finder finds the tasks on the photo of a page from paper: the gate's tutor.
	finder taskFinder
	// paper reads the statement of a task from paper, solves it and reads the work
	// on it: the gate's tutor.
	paper paperChecker
	// paperWords words the tutor's words of a task from paper: the gate's tutor.
	paperWords paperTeller
	// drawer draws the tutor's act of grown-up mode, on a task from paper or of a
	// module: the gate's tutor.
	drawer sheetDrawer
	// letters writes the portrait's letter: the gate's tutor.
	letters letterWriter
	// reading is the mode tutor reads handwriting by, the gate's, which says how
	// many observations a reading gives.
	reading tutor.Reading
	// stubbed says the tutor is the dev mode's stub, which sends nothing to a
	// provider: its words after a correct answer go whatever the day.
	stubbed bool
	// unlimitedChecks lifts the limit of the checks of an own key from the calls on
	// one, for the dev mode's stub, which sends no key to a provider.
	unlimitedChecks bool
	// offDeployment says api runs off a deployment, where alone a tariff of the
	// dev projects has its caps: unset, platform AI is closed to it (quota.CapsOf).
	offDeployment bool
	// texts is the legal texts api serves, whose privacy policy in force on the
	// day of a request says whether the words after a correct answer go to a
	// provider.
	texts *legal.Texts
	// price is what tutor expects a call to cost, which the quota reserves: the
	// gate's.
	price func(call tutor.Call, route tutor.Route) tutor.CallPrice
	// goingFor is the longest a request may run, past which the record of its key
	// going is of a request that fell.
	goingFor time.Duration
	// paperGoingFor is goingFor of FindTasks, ReadStatement and SubmitWork, which
	// run for the time limit of paper.
	paperGoingFor time.Duration
	// grownUpGoingFor is goingFor of AskGrownUp, which runs for the time limit
	// of grown-up mode.
	grownUpGoingFor time.Duration
	db              rpc.DB
	now             func() time.Time
	moduleKit       string
	// model is the learner model, which a close owes the evidence of the attempt.
	model *model.Model
	// stops is the tasks stopped, which are given to nobody: those the request read
	// (onStops), as its model has them; until then, those the index withdraws.
	stops stops.Set
	// engine is the version of engine, which every choice keeps.
	engine string
	// debug is the debug mode, nil without it: the models of a task from paper,
	// and the record of every call of a model of an account with its right.
	debug *debug.Store
	// chosen sees each input the engine chooses on and what it chose, nil but in
	// a test.
	chosen func(engine.Input, engine.Choice)
	// optioned holds, of each task read by tapped, whether its every attempt
	// shows answer options.
	optioned *sync.Map
}

// Option sets what a Service runs on: for the tests, and the dev mode's stub.
type Option func(*Service)

// WithClock is the clock a Service tells the time of its actions by.
func WithClock(now func() time.Time) Option { return func(s *Service) { s.now = now } }

// WithRequestTimeout is the longest a request may run, as the server bounds it.
func WithRequestTimeout(d time.Duration) Option { return func(s *Service) { s.goingFor = d } }

// WithPaperRequestTimeout is the longest FindTasks, ReadStatement and
// SubmitWork may run, as the server bounds them.
func WithPaperRequestTimeout(d time.Duration) Option {
	return func(s *Service) { s.paperGoingFor = d }
}

// WithGrownUpRequestTimeout is the longest AskGrownUp may run, as the server
// bounds it.
func WithGrownUpRequestTimeout(d time.Duration) Option {
	return func(s *Service) { s.grownUpGoingFor = d }
}

// OffDeployment says api runs off a deployment, as serve does on the dev
// projects: a tariff of the dev projects alone has its caps there alone
// (quota.CapsOf).
func OffDeployment() Option { return func(s *Service) { s.offDeployment = true } }

// WithDebug is the debug mode, whose choice of models serves the calls of a
// task from paper of an account with its right and whose store keeps what every
// call of a model of the account returned and cost, wherever it was made.
func WithDebug(d *debug.Store) Option { return func(s *Service) { s.debug = d } }

// WithTutor is what reads the sheets, words the tutor's words, those after a
// correct answer too, finds the tasks on the photo of a page, checks a task
// from paper, words its tutor's words, draws its act of grown-up mode and
// writes the portrait's letter, and says which kinds of reading are admitted,
// in place of the gate's tutor: the dev mode's stub, which calls no provider.
func WithTutor(t interface {
	sheetReader
	wordsTeller
	correctTeller
	admitter
	taskFinder
	paperChecker
	paperTeller
	sheetDrawer
	letterWriter
}) Option {
	return func(s *Service) {
		s.reader, s.teller, s.praiser, s.admits, s.finder, s.paper, s.paperWords, s.drawer, s.letters, s.stubbed =
			t, t, t, t, t, t, t, t, t, true
	}
}

// WithoutKeyCheckLimit lifts the limit of the checks of an own key from the calls
// on one, for the dev mode's stub of tutor, as account.WithoutKeyCheckLimit does.
func WithoutKeyCheckLimit() Option { return func(s *Service) { s.unlimitedChecks = true } }

// WithTexts is the legal texts api serves, those of the tag by default
// (legal.Spec): a self-hosted copy's folder.
func WithTexts(texts *legal.Texts) Option { return func(s *Service) { s.texts = texts } }

// sheetReader reads the work of a handwriting sheet, as tutor does. task is the
// instance, its key with it, which the dev mode's stub alone reads, to read a
// right value: tutor is given the open view of r alone. own is the value of the
// request's own key, empty on platform AI, whose ending the stub alone reads,
// to refuse as a provider would: tutor takes the key from the route, which it
// alone opens.
type sheetReader interface {
	ReadSheet(ctx context.Context, r tutor.SheetReading, task formatv0.Task, own string) tutor.SheetRead
}

// admitter says whether tutor's call of the kind that reads the work is
// admitted for a learner of category, by the
// own key of ownKeyProvider when it names one, as the gate says through tutor's
// choice.
type admitter interface {
	Reads(call tutor.Call, category formatv0.AgeCategory, ownKeyProvider string) bool
}

// gateTutor admits, reads and words by the gate's tutor, which never sees the
// instance and takes the own key from the route alone: it drops both.
type gateTutor struct{ *admission.Gate }

func (g gateTutor) ReadSheet(ctx context.Context, r tutor.SheetReading, _ formatv0.Task, _ string) tutor.SheetRead {
	return g.Gate.ReadSheet(ctx, r)
}

func (g gateTutor) FindTasks(ctx context.Context, f tutor.TaskFinding, _ string) tutor.TasksFound {
	return g.Gate.FindTasks(ctx, f)
}

func (g gateTutor) TellWords(ctx context.Context, w tutor.WordsRequest, _ string) tutor.WordsAnswer {
	return g.Gate.TellWords(ctx, w)
}

func (g gateTutor) TellCorrectWords(ctx context.Context, c tutor.CorrectRequest, _ string) tutor.CorrectAnswer {
	return g.Gate.TellCorrectWords(ctx, c)
}

func (g gateTutor) WriteLetter(ctx context.Context, r tutor.LetterRequest, _ string) tutor.LetterAnswer {
	return g.Gate.WriteLetter(ctx, r)
}

// New is the Service of the packages of set, which asks gate before a task that
// AI checks; its handlers run on the database they are given. A binary that
// recorded no version of module-kit is refused, before anything is opened:
// every attempt keeps it. So is no gate, and a binary that recorded no version
// of learner-model, which the mark of the learner model's cache names, or of
// engine, which every choice keeps.
func New(set *packages.Set, gate *admission.Gate, opts ...Option) (*Service, error) {
	s := &Service{set: set, optioned: &sync.Map{}, reader: gateTutor{gate}, teller: gateTutor{gate}, praiser: gateTutor{gate},
		admits: gateTutor{gate},
		finder: gateTutor{gate}, paper: gateTutor{gate}, paperWords: gateTutor{gate}, drawer: gateTutor{gate}, letters: gateTutor{gate}, texts: legal.Spec(), now: time.Now, moduleKit: version.ModuleKit(),
		engine: version.Engine(), goingFor: config.DefaultRequestTimeout,
		paperGoingFor: config.DefaultPaperRequestTimeout, grownUpGoingFor: config.DefaultGrownUpRequestTimeout}
	for _, opt := range opts {
		opt(s)
	}
	if gate == nil {
		return nil, errors.New("learning: no gate of admission")
	}
	s.reading = gate.Reading()
	if s.price == nil {
		s.price = gate.Price
	}
	if s.moduleKit == "" {
		return nil, errors.New("learning: the build recorded no version of module-kit")
	}
	if s.engine == "" {
		return nil, errors.New("learning: the build recorded no version of engine")
	}
	m, err := model.New(set, version.LearnerModel())
	if err != nil {
		return nil, err
	}
	s.model, s.stops = m, set.Withdrawn.With(nil)
	return s, nil
}

// LearningService is the way from a module to a task: here, the beginning of an
// attempt and the open attempt.
type LearningService struct {
	apiv1connect.UnimplementedLearningServiceHandler
	s handled
}

// Learning is the LearningService of s, on db.
func (s *Service) Learning(db rpc.DB) *LearningService { return &LearningService{s: handled{s.on(db)}} }

// AttemptService is the requests on an attempt: the submission of the work,
// the hint ladder and grown-up mode. SubmitEssay and Done, which the contract
// keeps as no longer used, and BeginStep and ShowSolution, which no screen asks
// any more, answer unimplemented: the checks before the handler know none of
// them.
type AttemptService struct {
	apiv1connect.UnimplementedAttemptServiceHandler
	s handled
}

// Attempts is the AttemptService of s, on db.
func (s *Service) Attempts(db rpc.DB) *AttemptService { return &AttemptService{s: handled{s.on(db)}} }

func (s *Service) on(db rpc.DB) *Service {
	c := *s
	c.db = db
	return &c
}

// handled is the Service as the handlers of a service hold it, which a request
// takes by load alone, so that none that gives a task, acts on an attempt or
// reads the learner model goes on without the tasks stopped.
type handled struct{ service *Service }

// load is the Service for one request: its learner model is on the tasks
// stopped now, which the request reads here once, so that the state it settles,
// the choice it makes and what the choice records are of one list.
func (h handled) load(ctx context.Context) (*Service, error) {
	set, err := h.service.set.Withdrawn.Load(ctx, h.service.db)
	if err != nil {
		return nil, refused(ctx, err)
	}
	return h.service.onStops(set), nil
}

// onStops is s on the tasks stopped of set: it gives none of them, and reads the
// learner model by them.
func (s *Service) onStops(set stops.Set) *Service {
	c := *s
	c.stops, c.model = set, s.model.With(set)
	return &c
}

// phases is rpc.Phases of a request of this package, whose Finish gets the
// Service on the tasks stopped by then.
type phases[S any, Res proto.Message] struct {
	Prepare func(tx pgx.Tx, accountID string) (S, store.KeyTarget, error)
	Call    func(ctx context.Context, state S) S
	Finish  func(s *Service, tx pgx.Tx, state S) (Res, store.KeyTarget, error)
}

// across runs a request that calls AI, as rpc.Across does, and is the only way
// of one here: the call goes on for seconds, so that the second transaction
// reads the tasks stopped again, first. A task stopped meanwhile closes its
// attempt with nothing of the call written, and what the transaction settles and
// chooses is of the list it read. A stop committed after that reading comes
// after the answer, as one of the next moment would.
func across[S any, Res proto.Message](ctx context.Context, s *Service, key rpc.Key, req rpc.Keyed, p phases[S, Res]) (Res, error) {
	return rpc.Across(ctx, s.db, key, req, rpc.Phases[S, Res]{
		Prepare: p.Prepare,
		Call:    p.Call,
		Finish: func(tx pgx.Tx, state S) (Res, store.KeyTarget, error) {
			set, err := s.set.Withdrawn.Load(ctx, tx)
			if err != nil {
				var none Res
				return none, store.KeyTarget{}, err
			}
			return p.Finish(s.onStops(set), tx, state)
		},
	})
}

// bare is the Service for a request that neither acts on an attempt nor reads
// the learner model, which no stop of a task changes.
func (h handled) bare() *Service { return h.service }

// clock is the time of an action, to the microsecond, as the database keeps
// it: an answer recorded and a refusal read later name one instant.
func (s *Service) clock() time.Time { return s.now().UTC().Truncate(time.Microsecond) }

// learner is the age category of the profile, whose consent is confirmed
// (rpc.Learner).
func (s *Service) learner(ctx context.Context, profileID string) (formatv0.AgeCategory, error) {
	category, err := rpc.Learner(ctx, s.db, profileID)
	return formatv0.AgeCategory(category), err
}

// held is an open attempt as a request acts on it: its row, held, its package,
// and the task it got — an instance, when the task is a template —, in the
// module's base, as api keeps what it reads of it; and the same in the text
// language the request finds (speaking): the package's view and the task, which
// the learner reads and the tutor's words speak.
type held struct {
	row    store.Attempt
	pkg    *modulepackage.Package
	task   formatv0.Task
	spoken packages.Spoken
	in     formatv0.Task
}

// closedError is an attempt closed, by its reason, with its row as the check
// of a request read it, when it was closed before.
type closedError struct {
	reason string
	row    store.Attempt
}

func (e *closedError) Error() string { return "learning: the attempt is closed " + e.reason }

// errPackageUnknown is an attempt on a package whose digest the index of the
// image does not know: a deployment is going on.
var errPackageUnknown = errors.New("learning: the index of the image does not know the package")

// lapsed is why the open attempt row cannot go on at now, as the check of a
// request and the beginning of another attempt close it: "unchecked" on a
// package the image does not give, whose lesson run ends with it; "task_stopped"
// on a task stopped since; "abandoned" past 7 days with no action, as the daily
// job closes it; empty when it can go on.
func (s *Service) lapsed(row store.Attempt, now time.Time) string {
	switch {
	case s.set.Status(formatv0.Digest(row.PackageDigest)) == packages.NotGiven:
		return closeUnchecked
	case s.stops.Has(row.ModuleID, row.TaskID):
		return closeStopped
	case now.After(row.LastActionAt.Add(store.AbandonedAfter)):
		return closeAbandoned
	}
	return ""
}

// hold is the profile's open attempt, held in tx. Before anything acts on it,
// it is checked as every request checks it: one the profile does not have is
// store.ErrNotFound; one closed, a closedError; one of a task from paper,
// store.ErrPaper, with its row held, which holdAny goes on with; one on a
// package the index does not know, errPackageUnknown, with nothing written; and
// one that lapsed is closed by this check, and the refusal "closed" keeps the
// close (rpc.Keep). Its task comes in the text language the request names
// (textAsked) too.
func (s *Service) hold(ctx context.Context, tx pgx.Tx, profileID, attemptID string, now time.Time) (held, error) {
	if !store.CanonicalID(attemptID) {
		return held{}, store.ErrNotFound
	}
	// The run first, as the requests on the run hold it: a close here may end it.
	if err := store.HoldAttemptRun(ctx, tx, profileID, attemptID); err != nil {
		return held{}, err
	}
	row, err := store.HoldAttempt(ctx, tx, profileID, attemptID)
	if err != nil {
		return held{}, err
	}
	if row.CloseReason != nil {
		return held{}, &closedError{reason: *row.CloseReason, row: row}
	}
	if row.Paper {
		return held{row: row}, store.ErrPaper
	}
	digest := formatv0.Digest(row.PackageDigest)
	if s.set.Status(digest) == packages.Unknown {
		return held{}, errPackageUnknown
	}
	if reason := s.lapsed(row, now); reason != "" {
		if err := s.close(ctx, tx, profileID, attemptID, reason, now); err != nil {
			return held{}, err
		}
		return held{}, rpc.Keep(refused(ctx, &closedError{reason: reason}))
	}
	pkg := s.set.Packages[digest]
	task, err := instanceAgain(pkg.View, formatv0.TaskID(row.TaskID), row.Instance)
	if err != nil {
		return held{}, err
	}
	return held{row: row, pkg: pkg, task: task}.speaking(ctx)
}

// close closes the profile's attempt with reason at now, and writes the
// evidence its closed attempts owe — this one's among them — in the same
// transaction.
func (s *Service) close(ctx context.Context, tx pgx.Tx, profileID, attemptID, reason string, now time.Time) error {
	if err := store.CloseAttempt(ctx, tx, profileID, attemptID, reason, now); err != nil {
		return err
	}
	return s.settle(ctx, tx, profileID, now)
}

// settle writes the evidence the profile's closed attempts owe, in tx, and
// checks the end of the goal for the tutor once it wrote any.
func (s *Service) settle(ctx context.Context, tx pgx.Tx, profileID string, now time.Time) error {
	settled, err := s.model.Settle(ctx, tx, profileID, now)
	if err != nil || settled.Written == 0 {
		return err
	}
	return s.endGoal(ctx, tx, profileID, &settled, now)
}

// act runs fn on the profile's open attempt, held, under the caller's account,
// as write does.
func (s *Service) act(ctx context.Context, profileID, attemptID string, fn func(tx pgx.Tx, h held, now time.Time) error) error {
	return s.write(ctx, func(tx pgx.Tx, now time.Time) error {
		h, err := s.hold(ctx, tx, profileID, attemptID, now)
		if err != nil {
			return err
		}
		return fn(tx, h, now)
	})
}

// write runs fn, a request with no key, under the caller's account, which a
// deletion marks, at one time. What a refusal of rpc.Keep keeps — a close or an
// end by the check of the request — commits, and the request is refused after
// it, as rpc.Once does for a request with a key.
func (s *Service) write(ctx context.Context, fn func(tx pgx.Tx, now time.Time) error) error {
	caller, _ := rpc.CallerFrom(ctx)
	now := s.clock()
	var keptRefusal error
	err := store.WriteUnderAccount(ctx, s.db, caller.AccountID, func(tx pgx.Tx) error {
		err := fn(tx, now)
		if refusal, ok := rpc.Kept(err); ok {
			keptRefusal = refusal
			return nil
		}
		return err
	})
	if err == nil {
		err = keptRefusal
	}
	if err != nil {
		return refused(ctx, err)
	}
	return nil
}

// The close reasons of an attempt, as the schema writes them.
const (
	closeCorrect   = "correct"
	closeLeft      = "left"
	closeUnchecked = "unchecked"
	closeAbandoned = "abandoned"
	closeUsedUp    = "answers_used_up"
	closeStopped   = "task_stopped"
)

// closeReasons is each close reason of the schema in the contract's words.
var closeReasons = map[string]v1.CloseReason{
	closeCorrect:   v1.CloseReason_CLOSE_REASON_CORRECT,
	closeShown:     v1.CloseReason_CLOSE_REASON_SOLUTION_SHOWN,
	closeLeft:      v1.CloseReason_CLOSE_REASON_LEFT,
	closeAbandoned: v1.CloseReason_CLOSE_REASON_ABANDONED,
	closeUnchecked: v1.CloseReason_CLOSE_REASON_UNCHECKED,
	"not_suitable": v1.CloseReason_CLOSE_REASON_NOT_SUITABLE,
	closeStopped:   v1.CloseReason_CLOSE_REASON_TASK_STOPPED,
	closeUsedUp:    v1.CloseReason_CLOSE_REASON_ANSWERS_USED_UP,
}

// refused answers what a request met: a refusal of the contract as it is, the
// attempt, the run or the choice not found, the run ended with its end, the
// attempt closed with its reason, the package unknown, a request an attempt of a
// task from paper does not take, the profile or the account gone meanwhile, or a
// failure.
func refused(ctx context.Context, err error) error {
	var refusal *connect.Error
	var closed *closedError
	var ended *runEndedError
	switch {
	case errors.As(err, &refusal):
		return err
	case errors.As(err, &ended):
		return rpc.Refuse(ctx, connect.CodeFailedPrecondition, v1.Cause_CAUSE_RUN_ENDED, func(r *v1.Refusal) {
			r.Data = &v1.Refusal_RunEnd{RunEnd: runEnd(ended.reason, ended.choice)}
		})
	case errors.As(err, &closed):
		return rpc.Refuse(ctx, connect.CodeFailedPrecondition, v1.Cause_CAUSE_ATTEMPT_CLOSED, func(r *v1.Refusal) {
			r.Data = &v1.Refusal_CloseReason{CloseReason: closeReasons[closed.reason]}
		})
	case errors.Is(err, store.ErrNotFound):
		return rpc.Refuse(ctx, connect.CodeNotFound, v1.Cause_CAUSE_NOT_FOUND)
	case errors.Is(err, errPackageUnknown):
		return rpc.Refuse(ctx, connect.CodeUnavailable, v1.Cause_CAUSE_PACKAGE_UNKNOWN)
	case errors.Is(err, store.ErrPaper):
		// A task from paper has no open view and no stored work.
		return connect.NewError(connect.CodeInvalidArgument, "an attempt of a task from paper")
	case errors.Is(err, store.ErrChoiceBegun):
		return rpc.Refuse(ctx, connect.CodeAlreadyExists, v1.Cause_CAUSE_ALREADY_EXISTS)
	case errors.Is(err, store.ErrNoProfile):
		return rpc.Refuse(ctx, connect.CodeNotFound, v1.Cause_CAUSE_NO_PROFILE)
	case errors.Is(err, store.ErrAccountDeleting), errors.Is(err, store.ErrNoAccount):
		return rpc.AccountGone(ctx)
	}
	return rpc.Failed(ctx, err)
}
