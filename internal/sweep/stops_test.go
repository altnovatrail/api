package sweep_test

import (
	"log/slog"
	"testing"
	"time"

	learnermodel "github.com/altnovatrail/learner-model"
	"github.com/jackc/pgx/v5"

	"github.com/altnovatrail/api/internal/logging"
	"github.com/altnovatrail/api/internal/store"
	"github.com/altnovatrail/api/internal/sweep"
)

// The job settles each profile on the tasks stopped by then: the evidence of
// one stopped for a wrong key goes to the journal, and its state, under the
// number of the stop, leaves it out. An item that cannot read the stops fails,
// and writes nothing.
func TestTheJobSettlesOnTheStoppedTasks(t *testing.T) {
	t.Parallel()

	w := newWorldOn(t, "")
	today := time.Now().UTC()
	profile := w.profile(t, w.account(t, "uid-learner", today), today, true)
	attempt := w.attempt(t, profile, string(choices.Digest), "", "1 hour")
	if _, err := w.pool.Exec(t.Context(), `UPDATE attempts SET close_reason = 'unchecked', closed_at = now() WHERE id = $1`, attempt); err != nil {
		t.Fatal(err)
	}
	var added []store.StoppedTask
	if err := pgx.BeginFunc(t.Context(), w.pool, func(tx pgx.Tx) (err error) {
		added, err = store.StopTasks(t.Context(), tx, []store.StoppedTask{{ModuleID: "example/choices", ModuleVersion: "1.0.0", TaskID: "pick", Reason: "wrong_key"}})
		return err
	}); err != nil {
		t.Fatal(err)
	}

	down := sweep.New(failing{Pool: w.pool, failOn: "FROM stopped_tasks"}, w.set, w.model, w.rights, w.signin, settle,
		logging.New(&w.log, slog.LevelDebug)).Run(t.Context(), time.Now())
	if s := step(t, down, logging.StepEvidence); s.Failed != 1 || s.Done != 0 || w.count(t, "evidence") != 0 {
		t.Errorf("%+v with the stops unread, want the profile failed and no evidence", s)
	}

	report := w.run(t)
	if s := step(t, report, logging.StepEvidence); !report.Clean() || s.Done != 1 || w.count(t, "evidence WHERE profile_id = $1", profile) != 1 {
		t.Fatalf("report = %+v, want the evidence owed in the journal", report)
	}
	state, err := store.SkillStateOf(t.Context(), w.pool, profile)
	if err != nil || state.Mark.Stops != added[0].Number || state.LastSeq != 1 {
		t.Fatalf("the cache = %+v, %v; want it under the stop %d", state.Mark, err, added[0].Number)
	}
	if folded, err := learnermodel.DecodeState(state.State); err != nil || len(folded.Modules) != 0 {
		t.Errorf("the state = %+v, %v; want the fold of nothing", folded, err)
	}
}
