package model

import (
	"context"
	"time"

	learnermodel "github.com/altnovatrail/learner-model"
	"github.com/altnovatrail/spec/types/formatv0"
	"github.com/jackc/pgx/v5"

	"github.com/altnovatrail/api/internal/store"
)

// Log is a profile's journal of evidence as the fold takes it, with the
// evidence its closed attempts owe after it, for replaying it up to a moment:
// the state at the end of a week of the history of the cognitive map, or at the
// start of the window of the indicators. It holds the graphs of the current
// versions of its modules and the learner's grade now, by which every moment
// is read.
type Log struct {
	evidence []learnermodel.Evidence
	graphs   learnermodel.Graphs
	grade    learnermodel.Grade
}

// Log reads, in tx, the profile's journal whole and the evidence its closed
// attempts owe, and writes nothing: the owed attempts stay owed and the cache
// stays as it was. It leaves out what the fold leaves out — a piece that does
// not decode, a goal set, the evidence of a package withdrawn for a wrong key
// or of a task stopped for one, and an owed attempt whose evidence cannot be built —, so that replayed with
// no bound it gives the state Look gives.
func (m *Model) Log(ctx context.Context, tx pgx.Tx, profileID string) (Log, error) {
	in, err := m.inputs(ctx, tx, profileID)
	if err != nil {
		return Log{}, err
	}
	journal, err := store.Journal(ctx, tx, profileID, 0)
	if err != nil {
		return Log{}, err
	}
	return m.logOf(ctx, in, journal), nil
}

// logOf is the log of the journal and the inputs of its fold.
func (m *Model) logOf(ctx context.Context, in inputs, journal []store.Entry) Log {
	out := Log{grade: in.grade, graphs: m.Graphs(in.modules)}
	for _, entry := range journal {
		if e, ok := m.folded(entry); ok {
			out.evidence = append(out.evidence, e)
		}
	}
	for _, o := range in.owed {
		e, err := evidence(ctx, m.set.Packages[formatv0.Digest(o.PackageDigest)], o, in.grade)
		if err == nil && !m.cut(o.PackageDigest, o.ModuleID, o.ModuleVersion, o.TaskID) {
			out.evidence = append(out.evidence, e)
		}
	}
	return out
}

// Before reads the state of log at the moment, by the records before it in the
// order of the log, against the graphs of the modules' current versions — the
// evidence of a skill a version retired goes to the skills that replaced it —
// and those of engineModules, with the learner's grade now: learner-model's
// ReplayBefore and then its Read at that moment. It refuses what Read refuses.
func (m *Model) Before(log Log, moment time.Time, engineModules []string) (learnermodel.Readout, error) {
	return m.Read(replay(log, moment), moment, engineModules)
}

// replay is the state of log at the moment, learner-model's ReplayBefore, with
// the graphs and the grade it is read by.
func replay(log Log, moment time.Time) Settled {
	return Settled{State: learnermodel.ReplayBefore(log.evidence, log.graphs, moment.Unix()), Graphs: log.graphs, Grade: log.grade}
}

// folded is the evidence of a piece of the journal as the fold takes it, and
// whether it takes it at all: a goal set moves no skill, the evidence of a
// package withdrawn for a wrong key, or of a task stopped for one, is left out
// of the state, and a piece that does not decode is left out too. An adult's correction of a level is taken
// whatever its package.
func (m *Model) folded(entry store.Entry) (learnermodel.Evidence, bool) {
	if entry.GoalSet || (entry.AttemptID != "" && m.cut(entry.PackageDigest, entry.ModuleID, entry.ModuleVersion, entry.TaskID)) {
		return learnermodel.Evidence{}, false
	}
	e, err := learnermodel.DecodeEvidence(entry.Evidence)
	return e, err == nil
}
