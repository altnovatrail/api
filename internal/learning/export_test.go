package learning

import (
	"context"
	"time"

	"github.com/altnovatrail/engine"
	learnermodel "github.com/altnovatrail/learner-model"
	"github.com/altnovatrail/module-kit/modulepackage"
	"github.com/altnovatrail/spec/types/formatv0"
	"github.com/altnovatrail/tutor"
	"github.com/jackc/pgx/v5"

	"github.com/altnovatrail/api/internal/admission"
	"github.com/altnovatrail/api/internal/rpc"
	"github.com/altnovatrail/api/internal/stops"
)

// WithChosen sees each input the engine chooses on and what it chose, for a
// test that replays a choice.
func WithChosen(see func(engine.Input, engine.Choice)) Option {
	return func(s *Service) { s.chosen = see }
}

// WithModuleKit is the version of module-kit a Service says it is built with,
// for a test of a build that recorded none.
func WithModuleKit(version string) Option { return func(s *Service) { s.moduleKit = version } }

// WithReader is what reads the work of a handwriting sheet, in place of tutor:
// a test's own readers, for want of a provider.
func WithReader(read func(ctx context.Context, r tutor.SheetReading) tutor.SheetRead) Option {
	return func(s *Service) { s.reader = readerFunc(read) }
}

type readerFunc func(ctx context.Context, r tutor.SheetReading) tutor.SheetRead

func (f readerFunc) ReadSheet(ctx context.Context, r tutor.SheetReading, _ formatv0.Task, _ string) tutor.SheetRead {
	return f(ctx, r)
}

// WithAdmits is whether a kind of call that reads the work is admitted, in place
// of the gate, for every learner and route: a test's own.
func WithAdmits(admits func(call tutor.Call) bool) Option {
	return func(s *Service) { s.admits = admitsFunc(admits) }
}

type admitsFunc func(call tutor.Call) bool

func (f admitsFunc) Reads(call tutor.Call, _ formatv0.AgeCategory, _ string) bool { return f(call) }

// WithWords is what words the tutor's words, in place of tutor: a test's own,
// admitted for every learner and route, so that no test calls a provider. The
// real gate admits the words at the author's stage, so a test on it must not
// ask for them.
func WithWords(tell func(ctx context.Context, w tutor.WordsRequest) tutor.WordsAnswer) Option {
	return func(s *Service) { s.teller = tellerFunc(tell) }
}

// tellerFunc is a function as a wordsTeller that admits every request.
type tellerFunc func(ctx context.Context, w tutor.WordsRequest) tutor.WordsAnswer

func (f tellerFunc) Words(bool, formatv0.AgeCategory, string) bool { return true }

func (f tellerFunc) TellWords(ctx context.Context, w tutor.WordsRequest, _ string) tutor.WordsAnswer {
	return f(ctx, w)
}

// WithHintAlone is WithWords where the words with the work are admitted for no
// one: the hint without it alone.
func WithHintAlone(tell func(ctx context.Context, w tutor.WordsRequest) tutor.WordsAnswer) Option {
	return func(s *Service) { s.teller = hintAlone{tellerFunc(tell)} }
}

type hintAlone struct{ tellerFunc }

func (hintAlone) Words(withWork bool, _ formatv0.AgeCategory, _ string) bool { return !withWork }

// WithPaperWords is what words "explain differently" on a task from paper, in
// place of tutor: a test's own, admitted for every learner and route.
func WithPaperWords(tell func(ctx context.Context, w tutor.PaperWordsRequest) tutor.WordsAnswer) Option {
	return func(s *Service) { s.paperWords = paperTellerFunc(tell) }
}

// paperTellerFunc is a function as a paperTeller that admits every request.
type paperTellerFunc func(ctx context.Context, w tutor.PaperWordsRequest) tutor.WordsAnswer

func (f paperTellerFunc) PaperWords(formatv0.AgeCategory, string) bool { return true }

func (f paperTellerFunc) TellPaperWords(ctx context.Context, w tutor.PaperWordsRequest, _ string) tutor.WordsAnswer {
	return f(ctx, w)
}

// Candidates is the full IDs of the tasks of pkg the engine's pool holds for a
// learner of category on the route of ownKey — the own key of that provider, or
// platform AI —, and how many of its lessons it gets: those this code begins.
func (s *Service) Candidates(pkg *modulepackage.Package, category formatv0.AgeCategory, ownKey string) (pool []string, lessons int, err error) {
	m, _, err := s.candidates(pkg, learnermodel.Graph{}, category, ownKey, true)
	for _, c := range m.Pool {
		pool = append(pool, c.Task.ID)
	}
	return pool, len(m.Lessons), err
}

// WithPrice is what a call is expected to cost, in place of tutor's prices: a
// test's own, so that its reserves are known.
func WithPrice(price func(call tutor.Call, route tutor.Route) tutor.CallPrice) Option {
	return func(s *Service) { s.price = price }
}

// WithCorrect is what words the tutor's words after a correct answer, in place
// of tutor: a test's own, admitted for every learner and route, so that no test
// calls a provider. It is no stub: the day of the privacy policy holds for it,
// as for a provider.
func WithCorrect(tell func(ctx context.Context, c tutor.CorrectRequest) tutor.CorrectAnswer) Option {
	return func(s *Service) { s.praiser = praiserFunc(tell) }
}

// praiserFunc is a function as a correctTeller that admits every request.
type praiserFunc func(ctx context.Context, c tutor.CorrectRequest) tutor.CorrectAnswer

func (f praiserFunc) CorrectWords(formatv0.AgeCategory, string) bool { return true }

func (f praiserFunc) TellCorrectWords(ctx context.Context, c tutor.CorrectRequest, _ string) tutor.CorrectAnswer {
	return f(ctx, c)
}

// GateTutor is the gate's adapter of the ports of tutor, which a Service runs
// on with no stub: it drops the own key's value that the stub alone reads.
func GateTutor(g *admission.Gate) interface {
	sheetReader
	wordsTeller
	correctTeller
	admitter
} {
	return gateTutor{g}
}

// WithPaperCheck is what checks the work on a task from paper, in place of
// tutor's Check: a test's own, beside the reading of "Recognise" of the options
// before it. own is the value of the request's own key.
func WithPaperCheck(check func(ctx context.Context, c tutor.PaperCheck, own string) tutor.PaperChecked) Option {
	return func(s *Service) { s.paper = checkFunc{paperChecker: s.paper, check: check} }
}

type checkFunc struct {
	paperChecker
	check func(ctx context.Context, c tutor.PaperCheck, own string) tutor.PaperChecked
}

func (f checkFunc) CheckPaper(ctx context.Context, c tutor.PaperCheck, own string) tutor.PaperChecked {
	return f.check(ctx, c, own)
}

// WithFinding is what finds the tasks on a page from paper, in place of
// tutor: a test's own. Whether the finding is admitted the admitter still says.
func WithFinding(find func(ctx context.Context, f tutor.TaskFinding) tutor.TasksFound) Option {
	return func(s *Service) { s.finder = finderFunc(find) }
}

type finderFunc func(ctx context.Context, f tutor.TaskFinding) tutor.TasksFound

func (f finderFunc) FindTasks(ctx context.Context, g tutor.TaskFinding, _ string) tutor.TasksFound {
	return f(ctx, g)
}

// WithDrawing is what draws the tutor's act of grown-up mode, in place of
// tutor: a test's own, for want of a provider. Whether the drawing is admitted
// the admitter still says.
func WithDrawing(draw func(ctx context.Context, g tutor.GrownUpRequest) tutor.GrownUpAnswer) Option {
	return func(s *Service) { s.drawer = drawerFunc(draw) }
}

type drawerFunc func(ctx context.Context, g tutor.GrownUpRequest) tutor.GrownUpAnswer

func (f drawerFunc) GrownUp(ctx context.Context, g tutor.GrownUpRequest, _ string) tutor.GrownUpAnswer {
	return f(ctx, g)
}

// WindowStart is the start of the window of the indicators at now by zone.
var WindowStart = windowStart

// WithLetters is what writes the portrait's letter, in place of tutor: a
// test's own, admitted as admits says, so that no test calls a provider.
func WithLetters(admits func(category formatv0.AgeCategory, ownKeyProvider string) bool,
	write func(ctx context.Context, r tutor.LetterRequest) tutor.LetterAnswer) Option {
	return func(s *Service) { s.letters = letterFuncs{admits: admits, write: write} }
}

// letterFuncs is two functions as a letterWriter.
type letterFuncs struct {
	admits func(category formatv0.AgeCategory, ownKeyProvider string) bool
	write  func(ctx context.Context, r tutor.LetterRequest) tutor.LetterAnswer
}

func (f letterFuncs) Letter(category formatv0.AgeCategory, ownKeyProvider string) bool {
	return f.admits(category, ownKeyProvider)
}

func (f letterFuncs) WriteLetter(ctx context.Context, r tutor.LetterRequest, _ string) tutor.LetterAnswer {
	return f.write(ctx, r)
}

// ReadModel is the learner model of the profile read at the moment on the
// modules, as a read of the map reads it now, and, with before, as the map
// reads it at the start of the window: the log replayed up to the moment, on
// the database db.
func (s *Service) ReadModel(ctx context.Context, db rpc.DB, profileID string, at time.Time, modules []string, before bool) (learnermodel.Readout, error) {
	var out learnermodel.Readout
	err := pgx.BeginTxFunc(ctx, db, snapshot, func(tx pgx.Tx) error {
		looked, log, err := s.model.LookAndLog(ctx, tx, profileID)
		if err != nil {
			return err
		}
		if before {
			out, err = s.model.Before(log, at, modules)
		} else {
			out, err = s.model.Read(looked, at, modules)
		}
		return err
	})
	return out, err
}

// GoalLevel is the ability level of area over the modules of the engine of the
// profile of category, and its tasks, as the check of a goal's end counts them
// now, on db.
func (s *Service) GoalLevel(ctx context.Context, db rpc.DB, profileID string, category formatv0.AgeCategory, area string) (level int32, tasks int, err error) {
	s = s.on(db)
	err = pgx.BeginTxFunc(ctx, s.db, snapshot, func(tx pgx.Tx) error {
		looked, err := s.model.Look(ctx, tx, profileID)
		if err != nil {
			return err
		}
		now := s.clock()
		in, pkgs, err := s.goalInput(ctx, tx, profileID, category, area, looked, now)
		if err != nil {
			return err
		}
		level, tasks, err = s.areaLevel(ctx, tx, profileID, pkgs, in.Readout, looked, area, now)
		return err
	})
	return level, tasks, err
}

// InputOn is what the engine reads of the profile of a learner of category in a
// choice at the moment across the modules, with no goal and no own key, once the
// tasks of set are stopped: a replay of a choice from its records, on db.
func (s *Service) InputOn(ctx context.Context, db rpc.DB, set stops.Set, profileID string, category formatv0.AgeCategory, at time.Time) (engine.Input, error) {
	s = s.on(db)
	s.model = s.model.With(set)
	var in engine.Input
	err := pgx.BeginTxFunc(ctx, s.db, snapshot, func(tx pgx.Tx) error {
		looked, err := s.model.Look(ctx, tx, profileID)
		if err != nil {
			return err
		}
		pkgs, err := s.engineModules(ctx, tx, profileID, category)
		if err != nil {
			return err
		}
		in, _, _, err = s.engineInput(ctx, tx, profileID, category, "", true, pkgs, looked, at)
		return err
	})
	return in, err
}
