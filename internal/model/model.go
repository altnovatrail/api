// Package model is the learner model of api: it builds the evidence of a closed
// attempt, appends it to the profile's journal, keeps the cache of the skill
// state that learner-model folds of the journal, and reads the state for the
// skill map. The journal is the truth, and the cache is learner-model's state
// under a mark: the version of learner-model, the release of modules, the
// window of the format's versions and the last stop of a task it was computed on.
//
// Evidence is owed, rather than written by each close: Settle, under the lock
// of the profile's row of the cache, writes the evidence of every closed
// attempt of the profile that owes it, in the order they closed — those a
// request closed, and those the daily job, a trigger or the image before closed
// too.
package model

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	learnermodel "github.com/altnovatrail/learner-model"
	"github.com/altnovatrail/module-kit/module"
	"github.com/altnovatrail/spec/types/formatv0"
	"github.com/jackc/pgx/v5"

	"github.com/altnovatrail/api/internal/packages"
	"github.com/altnovatrail/api/internal/stops"
	"github.com/altnovatrail/api/internal/store"
)

// Model is the learner model on the packages the image holds, and on the tasks
// stopped: until With gives those of a moment, the ones the index withdraws.
type Model struct {
	set  *packages.Set
	mark store.Mark
	// digests is the packages the image holds, of which evidence can be built.
	digests []string
	// wrongKey is the packages the index withdrew for a wrong key, whose
	// evidence the state leaves out; in the window or not.
	wrongKey map[string]bool
	// stopped is the tasks stopped, of which one stopped for a wrong key gives the
	// state no evidence of the versions the stop names.
	stopped stops.Set
	// graphs is the graph of the current version of each module that has one:
	// the index's, for every learner.
	graphs map[formatv0.ModuleID]learnermodel.Graph
}

// New is the model of the packages of set, by the version of learner-model the
// binary is built with. A binary that recorded none is refused, since the mark
// of the cache names it, and so is a current version whose graph learner-model
// refuses: no state could be computed of it.
func New(set *packages.Set, learnerModel string) (*Model, error) {
	if learnerModel == "" {
		return nil, errors.New("model: the build recorded no version of learner-model")
	}
	m := &Model{
		set:      set,
		stopped:  set.Withdrawn.With(nil),
		mark:     store.Mark{LearnerModel: learnerModel, Release: set.Release, Window: module.FormatVersion},
		wrongKey: map[string]bool{},
		graphs:   map[formatv0.ModuleID]learnermodel.Graph{},
	}
	for digest := range set.Packages {
		m.digests = append(m.digests, string(digest))
	}
	slices.Sort(m.digests)
	for id, versions := range set.Index.Modules {
		for _, v := range versions {
			if v.Withdrawn != nil && *v.Withdrawn == formatv0.WithdrawalReasonWrongKey {
				m.wrongKey[string(v.PackageDigest)] = true
			}
		}
		pkg, ok := set.Current(id)
		if !ok {
			continue
		}
		g, err := graphOf(pkg)
		if err != nil {
			return nil, err
		}
		m.graphs[id] = g
	}
	return m, nil
}

// With is the model on the tasks stopped of set, whose last number its mark
// names: what a request, or a job at a profile, reads the model by, so that a
// stop recomputes each cache at its next reading. A task that the index
// withdraws recomputes it by the release of modules, which the mark names too. A
// model with no stop writes over no cache that one moved on.
func (m *Model) With(set stops.Set) *Model {
	c := *m
	c.stopped, c.mark.Stops = set, set.Number()
	return &c
}

// cut says whether the verdicts of an attempt on the package of digest, of the
// task of the module at the version, are by a wrong key, so that nothing it
// gave counts: the index withdrew the version for one, or the task was stopped
// at the version for one.
func (m *Model) cut(digest, module, version, task string) bool {
	return m.wrongKey[digest] || m.stopped.WrongKey(module, version, task)
}

// StoppedForKey says whether the task of the module was stopped at the version
// for a wrong key, so that no attempt of it there counts.
func (m *Model) StoppedForKey(module, version, task string) bool {
	return m.stopped.WrongKey(module, version, task)
}

// ClosedAttempts is the profile's closed attempts, as store.ClosedAttempts gives
// them, each marked Cut when its verdicts are by a wrong key.
func (m *Model) ClosedAttempts(ctx context.Context, db store.Lister, profileID, module string) ([]store.ClosedAttempt, error) {
	closed, err := store.ClosedAttempts(ctx, db, profileID, module)
	if err != nil {
		return nil, err
	}
	for i, a := range closed {
		closed[i].Cut = m.cut(a.PackageDigest, a.ModuleID, a.ModuleVersion, a.TaskID)
	}
	return closed, nil
}

// Settled is a profile's state once its owed evidence is in its journal: the
// state, the graphs it was computed on, the learner's grade, which reading it
// needs, the number of the last evidence of the journal, which an engine's
// choice keeps, and how many pieces of evidence the settling wrote. newerCache
// tells that the cache is of the image after this one, which this one does not
// write.
type Settled struct {
	State      learnermodel.State
	Graphs     learnermodel.Graphs
	Grade      learnermodel.Grade
	LastSeq    int64
	Written    int
	newerCache bool
	// owed is, of a look, the evidence each owed attempt would have once written,
	// by the attempt's ID.
	owed map[string][]byte
}

// Closed gives a copy of the closed attempts with the evidence a look folded
// into the state and wrote nowhere, where the journal has none yet, so that
// what reads their evidence reads what the settling would give; of a settling
// they are as they are.
func (s Settled) Closed(closed []store.ClosedAttempt) []store.ClosedAttempt {
	out := slices.Clone(closed)
	for i, a := range out {
		if data, ok := s.owed[a.ID]; ok && a.Evidence == nil {
			out[i].Evidence = data
		}
	}
	return out
}

// Settle writes, in tx, the evidence the profile's closed attempts owe, and
// gives its state. It holds the profile's row of the cache, which numbers the
// evidence one piece after another, and takes the cache by its mark:
//   - the mark this image works on: the tail of the journal the cache has not
//     taken yet is appended first, in order;
//   - an older one, or none, or a cache that does not decode: the state is
//     recomputed of the whole journal;
//   - a newer one — the image after this one, during a deployment, wrote it —:
//     the state is recomputed for the answer, and the cache is not written.
//
// Then each owed attempt's evidence is appended to the state and to the
// journal, with the start band the fold took. The evidence of a package
// withdrawn for a wrong key, or of a task stopped for one, goes to the journal
// and not to the state, as the recomputing leaves it out, so that appending
// gives what recomputing does. An
// adult's correction of a module's level is folded whatever its package: a
// wrong key makes no level the adult set wrong. A goal for the tutor set is no
// evidence of a skill and is left out, as learner-model moves nothing by it.
//
// What cannot be read or built stops nothing: a piece of the journal that does
// not decode, or that the fold refuses, is left out of the state, as both ways
// of folding leave it out; an owed attempt whose evidence cannot be built, or
// that the fold refuses, stays owed and is not written, so that a fixed release
// builds it. One such attempt would otherwise refuse every close and every read
// of its profile.
func (m *Model) Settle(ctx context.Context, tx pgx.Tx, profileID string, at time.Time) (Settled, error) {
	held, err := store.HoldSkillState(ctx, tx, profileID)
	if err != nil {
		return Settled{}, err
	}
	out, err := m.settle(ctx, tx, profileID, held, func(o store.Owed, data []byte) (int64, error) {
		return store.AppendEvidence(ctx, tx, profileID, o, data, at)
	})
	if err != nil {
		return Settled{}, err
	}
	out.newerCache = newer(held.Mark, m.mark)
	return out, m.writeCache(ctx, tx, profileID, out)
}

// Look gives the profile's state as Settle would, read in tx and written
// nowhere: the cache as it is, with no row made or held, the tail of the
// journal, and the evidence each owed attempt would append, folded into the
// state in memory alone and given to its attempt by Closed. The owed attempts
// stay owed and the cache stays as it was; LastSeq is the journal's last, and
// Written is none. A request that may write nothing reads the model so, in a
// read-only snapshot, which neither holds the cache's row nor waits for it.
func (m *Model) Look(ctx context.Context, tx pgx.Tx, profileID string) (Settled, error) {
	looked, _, err := m.look(ctx, tx, profileID, false)
	return looked, err
}

// LookAndLog gives what Look gives and what Log gives, of one reading of the
// journal: the journal whole, of which the look folds the tail the cache has
// not taken. A request that reads the state now and replays the log too reads
// the journal so, once.
func (m *Model) LookAndLog(ctx context.Context, tx pgx.Tx, profileID string) (Settled, Log, error) {
	return m.look(ctx, tx, profileID, true)
}

// look is Look, and with whole LookAndLog.
func (m *Model) look(ctx context.Context, tx pgx.Tx, profileID string, whole bool) (Settled, Log, error) {
	cached, err := store.SkillStateOf(ctx, tx, profileID)
	if err != nil {
		return Settled{}, Log{}, err
	}
	in, err := m.inputs(ctx, tx, profileID)
	if err != nil {
		return Settled{}, Log{}, err
	}
	state, after := m.cached(cached)
	from := after
	if whole {
		from = 0
	}
	journal, err := store.Journal(ctx, tx, profileID, from)
	if err != nil {
		return Settled{}, Log{}, err
	}
	tail := journal
	for len(tail) > 0 && tail[0].Seq <= after {
		tail = tail[1:]
	}
	looked, err := m.fold(ctx, in, state, after, tail, nil)
	if err != nil || !whole {
		return looked, Log{}, err
	}
	return looked, m.logOf(ctx, in, journal), nil
}

// inputs is what the fold of a profile's journal reads beside it: the
// learner's grade, the attempts that owe their evidence, in the order they
// closed, and the modules of the journal and of those attempts.
type inputs struct {
	grade   learnermodel.Grade
	owed    []store.Owed
	modules []string
}

// inputs reads the inputs of the profile's fold in tx.
func (m *Model) inputs(ctx context.Context, tx pgx.Tx, profileID string) (inputs, error) {
	grade, err := gradeOf(ctx, tx, profileID)
	if err != nil {
		return inputs{}, err
	}
	owed, err := store.OwedAttempts(ctx, tx, profileID, m.digests)
	if err != nil {
		return inputs{}, err
	}
	modules, err := store.JournalModules(ctx, tx, profileID)
	if err != nil {
		return inputs{}, err
	}
	for _, o := range owed {
		modules = append(modules, o.ModuleID)
	}
	return inputs{grade: grade, owed: owed, modules: modules}, nil
}

// cached is the state the cache gives the fold and the number of the last
// evidence it holds: of a cache under another mark than the image's, or one
// that does not decode, the empty state and none.
func (m *Model) cached(c store.SkillState) (learnermodel.State, int64) {
	if c.Mark == m.mark {
		if state, err := learnermodel.DecodeState(c.State); err == nil {
			return state, c.LastSeq
		}
	}
	return learnermodel.State{Kind: learnermodel.StateKind}, 0
}

// settle is the fold Settle and Look share, from the cache cached:
// appendEvidence, when given, writes the evidence of an owed attempt to the journal and gives its
// number; with none, the evidence goes to the state alone.
func (m *Model) settle(ctx context.Context, tx pgx.Tx, profileID string, cached store.SkillState, appendEvidence func(store.Owed, []byte) (int64, error)) (Settled, error) {
	in, err := m.inputs(ctx, tx, profileID)
	if err != nil {
		return Settled{}, err
	}
	state, after := m.cached(cached)
	journal, err := store.Journal(ctx, tx, profileID, after)
	if err != nil {
		return Settled{}, err
	}
	return m.fold(ctx, in, state, after, journal, appendEvidence)
}

// fold folds the tail of the journal after the number after into state, then
// the evidence each owed attempt owes, as settle describes.
func (m *Model) fold(ctx context.Context, in inputs, state learnermodel.State, after int64, tail []store.Entry, appendEvidence func(store.Owed, []byte) (int64, error)) (Settled, error) {
	grade, owed := in.grade, in.owed
	out := Settled{Graphs: m.Graphs(in.modules), Grade: grade, State: state}
	lastSeq := after
	for _, entry := range tail {
		lastSeq = entry.Seq
		if e, ok := m.folded(entry); ok {
			out.State = step(out.State, e, out.Graphs)
		}
	}

	for _, o := range owed {
		e, err := evidence(ctx, m.set.Packages[formatv0.Digest(o.PackageDigest)], o, grade)
		if err != nil {
			continue
		}
		if !m.cut(o.PackageDigest, o.ModuleID, o.ModuleVersion, o.TaskID) {
			next, taken, err := learnermodel.Append(out.State, e, out.Graphs)
			if err != nil {
				continue
			}
			out.State, e = next, taken
		}
		data, err := learnermodel.EncodeEvidence(e)
		if err != nil {
			continue
		}
		if appendEvidence == nil {
			if out.owed == nil {
				out.owed = map[string][]byte{}
			}
			out.owed[o.ID] = data
			continue
		}
		if lastSeq, err = appendEvidence(o, data); err != nil {
			return Settled{}, err
		}
		out.Written++
	}
	out.LastSeq = lastSeq
	return out, nil
}

// writeCache writes the cache of the profile of s, but for a cache of the image
// after this one.
func (m *Model) writeCache(ctx context.Context, tx pgx.Tx, profileID string, s Settled) error {
	if s.newerCache {
		return nil
	}
	// A state the fold gave always encodes.
	state, _ := learnermodel.EncodeState(s.State)
	return store.WriteSkillState(ctx, tx, profileID, store.SkillState{State: state, Mark: m.mark, LastSeq: s.LastSeq})
}

// step is the step of the fold of a piece of the journal on s, or s as it is
// when the fold refuses the piece: Recompute is this step over the journal from
// the empty state, so the cache and the state recomputed leave out the same.
func step(s learnermodel.State, e learnermodel.Evidence, g learnermodel.Graphs) learnermodel.State {
	next, _, err := learnermodel.Append(s, e, g)
	if err != nil {
		return s
	}
	return next
}

// Owing is up to n of the profiles that owe evidence this image can build, by
// ID after the ID after: those with an attempt closed with no request after it
// — by the daily job, a trigger or the image before.
func (m *Model) Owing(ctx context.Context, db store.Lister, after string, n int) ([]string, error) {
	return store.ProfilesOwingEvidence(ctx, db, m.digests, after, n)
}

// Reads says whether the state reads the evidence of the attempt p, which gives
// evidence: none of a package the index withdrew for a wrong key or of a task
// stopped for one, and none owed on a package the image no longer holds, of
// which it would be built.
func (m *Model) Reads(p store.Practice) bool {
	if m.cut(p.PackageDigest, p.ModuleID, p.ModuleVersion, p.TaskID) {
		return false
	}
	_, held := m.set.Packages[formatv0.Digest(p.PackageDigest)]
	return p.Journaled || held
}

// Graphs gives each of the modules the graph of its current version, or no
// current version, whose evidence then waits in the journal.
func (m *Model) Graphs(modules []string) learnermodel.Graphs {
	g := learnermodel.Graphs{}
	for _, id := range modules {
		graph, ok := m.graphs[formatv0.ModuleID(id)]
		g[id] = learnermodel.ModuleGraph{Graph: graph, Current: ok}
	}
	return g
}

// Read reads the settled state at at, against its graphs and those of the
// modules of the engine — the modules connected and fit for the learner — with
// the grade.
func (m *Model) Read(s Settled, at time.Time, engineModules []string) (learnermodel.Readout, error) {
	g := m.Graphs(engineModules)
	for id, graph := range s.Graphs {
		g[id] = graph
	}
	r, err := learnermodel.Read(s.State, g, at.Unix(), s.Grade, engineModules)
	if err != nil {
		return learnermodel.Readout{}, fmt.Errorf("model: read the state: %w", err)
	}
	return r, nil
}

// gradeOf is the profile's grade, as learner-model takes it: none is a case of
// its own, not grade 0.
func gradeOf(ctx context.Context, tx pgx.Tx, profileID string) (learnermodel.Grade, error) {
	grade, err := store.ProfileGrade(ctx, tx, profileID)
	if err != nil || grade == nil {
		return learnermodel.Grade{}, err
	}
	return learnermodel.Grade{Value: int32(*grade), Known: true}, nil
}

// newer says whether the cache's mark is newer than the image's in a part: a
// later version of learner-model, a later release of modules or a later window,
// as the image after this one writes it during a deployment, or a later stop of
// a task, as a request that came after it does.
func newer(cache, image store.Mark) bool {
	return later(cache.LearnerModel, image.LearnerModel) || later(cache.Release, image.Release) ||
		later(cache.Window, image.Window) || cache.Stops > image.Stops
}

// later says whether the version a is later than b, both X.Y.Z, with a v or
// without, or X.Y; a version either cannot read is no later.
func later(a, b string) bool {
	x, okA := numbers(a)
	y, okB := numbers(b)
	return okA && okB && slices.Compare(x, y) > 0
}

// numbers is the numbers of a version, without its v and what follows a - or a
// +, and whether it is one.
func numbers(v string) ([]int, bool) {
	v = strings.TrimPrefix(v, "v")
	if i := strings.IndexAny(v, "-+"); i >= 0 {
		v = v[:i]
	}
	var out []int
	for part := range strings.SplitSeq(v, ".") {
		n, err := strconv.Atoi(part)
		if err != nil || n < 0 {
			return nil, false
		}
		out = append(out, n)
	}
	return out, len(out) > 0
}

// Mark is the mark the model computes the cache on: the version of
// learner-model, the release of modules, the window of the format and the
// number of the last stop.
func (m *Model) Mark() store.Mark { return m.mark }
