package learning_test

import (
	"slices"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	v1 "github.com/altnovatrail/spec/contracts/novatrail/api/v1"
	"github.com/altnovatrail/spec/types/formatv0"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/altnovatrail/api/internal/config"
	"github.com/altnovatrail/api/internal/packages/packagestest"
	"github.com/altnovatrail/api/internal/rpc"
)

const (
	monthOverReason   = v1.GoalEndReason_GOAL_END_REASON_MONTH_OVER
	nothingLeftReason = v1.GoalEndReason_GOAL_END_REASON_NOTHING_LEFT
)

// heldGoal is the profile's goal as the database holds it, read past every
// check of its end: its area, empty with none.
func (w *world) heldGoal(t *testing.T, profile string) string {
	t.Helper()
	var area string
	if err := w.pool.QueryRow(t.Context(), `SELECT coalesce((SELECT area FROM goals WHERE profile_id = $1), '')`, profile).Scan(&area); err != nil {
		t.Fatal(err)
	}
	return area
}

// lastGoalSet says whether the last goal set of the profile's journal is a goal
// of none, and how many goal sets the journal has.
func (w *world) lastGoalSet(t *testing.T, profile string) (none bool, sets int) {
	t.Helper()
	all := w.goalSets(t, profile)
	if len(all) == 0 {
		return false, 0
	}
	return len(all[len(all)-1].GoalItems) == 0, len(all)
}

// A goal's month over ends it at each reading of it — the account, a goal set,
// a choice across the modules, the preview and the history —, at its until,
// with a goal of none in the journal; a choice in one module, which reads no
// goal, leaves it standing.
func TestAGoalEndsByItsMonthAtEachReading(t *testing.T) {
	t.Parallel()

	w, l := warmWideWorld(t)
	readings := map[string]func() error{
		"GetAccount": func() error { _, err := w.accounts.GetAccount(l.ctx, &v1.GetAccountRequest{}); return err },
		"SetGoal":    func() error { _, err := w.setGoal(l, l.child, area("logic")); return err },
		"ChooseNext": func() error { _, err := w.chooseNext(l, l.child); return err },
		"PreviewGoal": func() error {
			_, err := w.learning.PreviewGoal(l.ctx, &v1.PreviewGoalRequest{ProfileId: l.child, Action: v1.Action_ACTION_LEARNING})
			return err
		},
		"GetMapHistory": func() error { _, err := w.history(l, l.child, v1.Action_ACTION_LEARNING, "UTC"); return err },
	}
	at := time.Date(2027, 1, 31, 9, 0, 0, 0, time.UTC)
	for _, name := range []string{"GetAccount", "SetGoal", "ChooseNext", "PreviewGoal", "GetMapHistory"} {
		w.clock.set(at)
		if _, err := w.setGoal(l, l.child, area("logic")); err != nil {
			t.Fatal(err)
		}
		until := untilOf(at)
		w.clock.set(until.Add(-time.Second))
		if _, err := w.solveIn(l, l.child, posts); err != nil {
			t.Fatal(err)
		}
		if got := w.heldGoal(t, l.child); got != "logic" {
			t.Fatalf("%s: the goal a second before its month ends = %q, want logic", name, got)
		}
		w.clock.set(until)
		_, before := w.lastGoalSet(t, l.child)
		if err := readings[name](); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		w.clock.set(until.Add(time.Hour))
		p := w.profileIn(t, l, l.child)
		if ends := endsIn(p); len(ends) == 0 || ends[0] != endLine("logic", monthOverReason, until) {
			t.Errorf("%s: the ends = %v, want logic's month over at %v first", name, ends, until)
		}
		none, after := w.lastGoalSet(t, l.child)
		switch name {
		case "SetGoal":
			if goalIn(p) != goalLine("logic", until) || after != before+2 || none {
				t.Errorf("SetGoal: the goal = %q, the goal sets %d after %d; want logic anew after a goal of none", goalIn(p), after, before)
			}
			if _, err := w.setGoal(l, l.child); err != nil {
				t.Fatal(err)
			}
		default:
			if p.GetGoal() != nil || after != before+1 || !none {
				t.Errorf("%s: the goal = %v, the goal sets %d after %d; want none, by a goal of none", name, p.GetGoal(), after, before)
			}
		}
		at = until.Add(2 * time.Hour)
	}
}

// A goal ends with nothing left to do, and not reached, once no skill of its
// area is left for the engine — the child's space, whose one skill has no task
// for a child, its level on no task — at each reading of it, at the moment of
// the reading; with its month over too, it ends by its month.
func TestAGoalWithNoSkillLeftEndsWithNothingLeft(t *testing.T) {
	t.Parallel()

	w, l := warmWideWorld(t)
	readings := map[string]func() error{
		"GetAccount":    func() error { _, err := w.accounts.GetAccount(l.ctx, &v1.GetAccountRequest{}); return err },
		"SetGoal":       func() error { _, err := w.setGoal(l, l.child, area("logic")); return err },
		"ChooseNext":    func() error { _, err := w.chooseNext(l, l.child); return err },
		"GetMapHistory": func() error { _, err := w.history(l, l.child, v1.Action_ACTION_LEARNING, "UTC"); return err },
	}
	at := time.Date(2027, 3, 1, 9, 0, 0, 0, time.UTC)
	for _, name := range []string{"GetAccount", "SetGoal", "ChooseNext", "GetMapHistory"} {
		w.clock.set(at)
		if _, err := w.setGoal(l, l.child, area("space")); err != nil {
			t.Fatal(err)
		}
		read := at.Add(time.Minute + 300*time.Millisecond)
		w.clock.set(read)
		if err := readings[name](); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		p := w.profileIn(t, l, l.child)
		if ends := endsIn(p); len(ends) == 0 || ends[0] != endLine("space", nothingLeftReason, read) {
			t.Errorf("%s: the ends = %v, want space with nothing left at %v first", name, ends, read)
		}
		if name == "SetGoal" {
			if goalIn(p) != goalLine("logic", read) {
				t.Errorf("SetGoal: the goal = %q, want logic of now", goalIn(p))
			}
			if _, err := w.setGoal(l, l.child); err != nil {
				t.Fatal(err)
			}
		} else if p.GetGoal() != nil {
			t.Errorf("%s: the goal = %v, want none", name, p.GetGoal())
		}
		at = at.Add(time.Hour)
	}
	w.clock.set(at)
	if _, err := w.setGoal(l, l.child, area("space")); err != nil {
		t.Fatal(err)
	}
	if _, err := w.pool.Exec(t.Context(), `DELETE FROM goal_ends WHERE profile_id = $1`, l.child); err != nil {
		t.Fatal(err)
	}
	until := untilOf(at)
	w.clock.set(until.Add(time.Hour))
	p := w.profileIn(t, l, l.child)
	if ends := endsIn(p); !slices.Equal(ends, []string{endLine("space", monthOverReason, until)}) {
		t.Errorf("the ends of a month over with nothing left = %v, want its month over", ends)
	}
}

// A goal whose area's module was disconnected, while the profile keeps another
// module with no skill of the area, ends with nothing left to do at the next
// reading, as the database, the answer and the journal hold it: the level was
// not reached, so it is no "reached". So does a goal once every module is
// disconnected.
func TestAGoalWhoseModuleWasDisconnectedEndsWithNothingLeft(t *testing.T) {
	t.Parallel()

	built(t)
	pkg := packagestest.OwnEdited(t, "posts", "1.0.0", wideEdit)
	w := worldOn(t, packagestest.Set(t, packagestest.Entry{Pkg: pkg, Release: "v0.2.0"}, packagestest.Entry{Pkg: current, Release: "v0.2.0"}),
		gate(t, "", config.RungFull), nil)
	w.current, w.connected = pkg, []string{posts, module}
	l := w.learner(t)
	for k := 4; k <= 6; k++ {
		w.countRight(t, l, l.child, k)
	}
	at := time.Date(2027, 6, 1, 9, 0, 0, 0, time.UTC)
	w.clock.set(at)
	if _, err := w.setGoal(l, l.child, area("logic")); err != nil {
		t.Fatal(err)
	}
	if _, err := w.accounts.GetAccount(l.ctx, &v1.GetAccountRequest{}); err != nil {
		t.Fatal(err)
	}
	if got := w.heldGoal(t, l.child); got != "logic" {
		t.Fatalf("the goal with its module connected = %q, want logic", got)
	}
	w.exec(t, `DELETE FROM connected_modules WHERE profile_id = $1 AND module_id = $2`, l.child, posts)
	read := at.Add(time.Hour)
	w.clock.set(read)
	p := w.profileIn(t, l, l.child)
	if ends := endsIn(p); !slices.Equal(ends, []string{endLine("logic", nothingLeftReason, read)}) || p.GetGoal() != nil {
		t.Errorf("the goal = %v, its ends %v; want none, and logic with nothing left at %v", p.GetGoal(), ends, read)
	}
	var reason string
	if err := w.pool.QueryRow(t.Context(), `SELECT reason FROM goal_ends WHERE profile_id = $1`, l.child).Scan(&reason); err != nil || reason != "nothing_left" {
		t.Errorf("the end kept = %q, %v; want nothing_left", reason, err)
	}
	if none, _ := w.lastGoalSet(t, l.child); !none {
		t.Error("the journal's last goal set is no goal of none")
	}

	// A goal of an area the module left has stands, and with every module
	// disconnected ends so too.
	if _, err := w.setGoal(l, l.child, area("numbers")); err != nil {
		t.Fatal(err)
	}
	if p := w.profileIn(t, l, l.child); goalIn(p) != goalLine("numbers", read) {
		t.Fatalf("the goal of an area of the module left = %q, want numbers of now", goalIn(p))
	}
	w.exec(t, `DELETE FROM connected_modules WHERE profile_id = $1`, l.child)
	later := read.Add(time.Hour)
	w.clock.set(later)
	if ends := endsIn(w.profileIn(t, l, l.child)); len(ends) != 2 || ends[0] != endLine("numbers", nothingLeftReason, later) {
		t.Errorf("the ends with no module = %v, want numbers with nothing left at %v first", ends, later)
	}
}

// A goal is checked after each answer that gives evidence: a choice in one
// module and the beginning of an attempt, which give none, leave a goal past
// its month standing, and the answer ends it.
func TestAGoalEndsAfterAnAnswer(t *testing.T) {
	t.Parallel()

	w, l := warmWideWorld(t)
	at := time.Date(2027, 5, 10, 9, 0, 0, 0, time.UTC)
	w.clock.set(at)
	if _, err := w.setGoal(l, l.child, area("logic")); err != nil {
		t.Fatal(err)
	}
	until := untilOf(at)
	w.clock.set(until.Add(time.Minute))
	a := w.beginPosts(t, l, l.child, "count-7")
	if got := w.heldGoal(t, l.child); got != "logic" {
		t.Fatalf("the goal before the answer = %q, want logic", got)
	}
	if _, err := w.submit(l, l.child, a, tap(1, 1, "8")); err != nil {
		t.Fatal(err)
	}
	if got := w.heldGoal(t, l.child); got != "" {
		t.Errorf("the goal after the answer = %q, want none", got)
	}
	if none, _ := w.lastGoalSet(t, l.child); !none {
		t.Error("the journal's last goal set is no goal of none")
	}
	var reason string
	var ended time.Time
	if err := w.pool.QueryRow(t.Context(), `SELECT reason, ended_at FROM goal_ends WHERE profile_id = $1`, l.child).Scan(&reason, &ended); err != nil {
		t.Fatal(err)
	}
	if reason != "month_over" || !ended.Equal(until) {
		t.Errorf("the end = %s at %v, want month_over at %v", reason, ended, until)
	}
}

// An end of a goal is kept 30 days from its moment: the account gives it until
// then and deletes it after, and another end written deletes the old ones of
// the profile.
func TestAnEndOfAGoalIsKeptThirtyDays(t *testing.T) {
	t.Parallel()

	w := wideWorld(t)
	l := w.learner(t)
	ended := time.Now().UTC().Truncate(time.Second).Add(-29 * 24 * time.Hour)
	old := ended.Add(-2 * 24 * time.Hour)
	if _, err := w.pool.Exec(t.Context(), `INSERT INTO goal_ends (profile_id, area, reason, ended_at)
		VALUES ($1, 'logic', 'removed', $2), ($1, 'numbers', 'reached', $3)`, l.child, ended, old); err != nil {
		t.Fatal(err)
	}
	p := w.profileIn(t, l, l.child)
	if ends := endsIn(p); !slices.Equal(ends, []string{endLine("logic", v1.GoalEndReason_GOAL_END_REASON_REMOVED, ended)}) {
		t.Errorf("the ends = %v, want logic's alone", ends)
	}
	var kept int
	if err := w.pool.QueryRow(t.Context(), `SELECT count(*) FROM goal_ends WHERE profile_id = $1`, l.child).Scan(&kept); err != nil || kept != 1 {
		t.Errorf("the ends kept = %d, %v; want 1", kept, err)
	}
}

// The level a goal ends by is the area's level over the modules as the profile
// of abilities gives it: with one module, its level and its tasks.
func TestTheLevelOfAGoalIsTheProfileOfAbilities(t *testing.T) {
	t.Parallel()

	w, l := warmWideWorld(t)
	for k := 1; k <= 3; k++ {
		w.countRight(t, l, l.child, k)
	}
	got, err := w.abilityProfile(l, l.child, v1.Action_ACTION_LEARNING, "UTC")
	if err != nil {
		t.Fatal(err)
	}
	var ability *v1.ModuleAbility
	for _, a := range got.GetAbilities() {
		if a.GetArea() == "logic" {
			ability = a
		}
	}
	if ability == nil {
		t.Fatalf("no ability of logic in %v", got.GetAbilities())
	}
	level, tasks, err := w.service.GoalLevel(t.Context(), w.pool, l.child, formatv0.AgeCategoryUnder13, "logic")
	if err != nil {
		t.Fatal(err)
	}
	if level != ability.GetLevel() || tasks != int(ability.GetTaskCount()) || tasks == 0 {
		t.Errorf("the goal's level = %d on %d tasks, want %d on %d", level, tasks, ability.GetLevel(), ability.GetTaskCount())
	}
	if level, tasks, err := w.service.GoalLevel(t.Context(), w.pool, l.child, formatv0.AgeCategoryUnder13, "language"); err != nil || level != 0 || tasks != 0 {
		t.Errorf("the level of an area of no module = %d on %d, %v; want 0 on 0", level, tasks, err)
	}
}

// A database that fails at a step of the check of a goal's end, or of the
// writing of the end, makes the reading unavailable but the account's, and the
// goal stands.
func TestTheEndOfAGoalOnADatabaseThatFailsIsUnavailable(t *testing.T) {
	t.Parallel()

	built(t)
	for _, c := range []struct {
		failOn, reading string
		over            bool
	}{
		{"FROM goals g JOIN profiles", "GetMapHistory", true},
		{"FROM goals g JOIN profiles", "GetAccount", true},
		{"SELECT state, learner_model_version", "GetMapHistory", false},
		{"FOR KEY SHARE", "GetMapHistory", true},
		{"INSERT INTO evidence (profile_id, seq, goal_set_id", "GetMapHistory", true},
		{"INSERT INTO goal_ends", "PreviewGoal", true},
		{"goal_set_id IS NOT NULL", "GetMapHistory", false},
	} {
		t.Run(c.reading+" "+c.failOn, func(t *testing.T) {
			t.Parallel()

			w := worldOf(t, gate(t, "", config.RungFull), nil, func(p *pgxpool.Pool) rpc.DB { return &failing{Pool: p, failOn: c.failOn} })
			l := w.learner(t)
			until := time.Now().Add(time.Hour)
			if c.over {
				until = time.Now().Add(-time.Hour)
			}
			if _, err := w.pool.Exec(t.Context(), `INSERT INTO goals (profile_id, area, set_at, until) VALUES ($1, 'logic', $2, $3)`,
				l.child, until.Add(-24*time.Hour), until); err != nil {
				t.Fatal(err)
			}
			var err error
			switch c.reading {
			case "GetMapHistory":
				_, err = w.history(l, l.child, v1.Action_ACTION_LEARNING, "UTC")
			case "GetAccount":
				_, err = w.accounts.GetAccount(l.ctx, &v1.GetAccountRequest{})
			case "PreviewGoal":
				_, err = w.learning.PreviewGoal(l.ctx, &v1.PreviewGoalRequest{ProfileId: l.child, Action: v1.Action_ACTION_LEARNING})
			}
			switch {
			case c.reading == "GetAccount" && err != nil:
				t.Errorf("the account = %v, want it answered whatever one goal's check", err)
			case c.reading != "GetAccount" && connect.CodeOf(err) != connect.CodeUnavailable:
				t.Errorf("the reading = %v, want unavailable", err)
			}
			if got := w.heldGoal(t, l.child); got != "logic" {
				t.Errorf("the goal after the failure = %q, want logic", got)
			}
		})
	}
}

// An answer in a lesson that gives evidence checks the goal's end too, as one
// outside a lesson does.
func TestAGoalEndsAfterAnAnswerInALesson(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	l := w.learner(t)
	until := time.Now().Add(-time.Minute).UTC().Truncate(time.Second)
	if _, err := w.pool.Exec(t.Context(), `INSERT INTO goals (profile_id, area, set_at, until) VALUES ($1, 'logic', $2, $3)`,
		l.child, until.AddDate(0, -1, 0), until); err != nil {
		t.Fatal(err)
	}
	run := w.open(t, l, l.child, "basics").GetLessonRunId()
	pick, err := w.segment(l, l.child, run, 2)
	if err != nil {
		t.Fatal(err)
	}
	if got := w.heldGoal(t, l.child); got != "logic" {
		t.Fatalf("the goal before the answer = %q, want logic", got)
	}
	solved, err := w.attempts.SubmitWork(l.ctx, &v1.SubmitWorkRequest{ProfileId: l.child, AttemptId: pick.GetAttemptId(),
		IdempotencyKey: "k-1", TappedChoices: []*v1.TappedChoice{tap(1, 1, "three and four")}})
	if err != nil || solved.GetSolved() == nil {
		t.Fatalf("the answer = %v, %v", solved, err)
	}
	if got := w.heldGoal(t, l.child); got != "" {
		t.Errorf("the goal after the answer = %q, want none", got)
	}
	if none, _ := w.lastGoalSet(t, l.child); !none {
		t.Error("the journal's last goal set is no goal of none")
	}
}

// A profile whose consent is not confirmed has its goal's end checked by no
// reading, which would read and write the learner's records: the account and
// an adult's history leave its goal past its month standing, and the account
// gives it as none.
func TestTheEndOfAGoalWaitsForTheConsent(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	l := w.learner(t)
	until := time.Now().Add(-time.Minute)
	w.exec(t, `INSERT INTO goals (profile_id, area, set_at, until) VALUES ($1, 'logic', $2, $3)`, l.child, until.AddDate(0, -1, 0), until)
	w.exec(t, `DELETE FROM consents WHERE profile_id = $1`, l.child)
	if _, err := w.history(l, l.child, v1.Action_ACTION_ADULT, "UTC"); err != nil {
		t.Fatal(err)
	}
	if p := w.profileIn(t, l, l.child); p.GetGoal() != nil || len(p.GetGoalEnds()) != 0 {
		t.Errorf("the profile = goal %v, ends %v; want none of either", p.GetGoal(), p.GetGoalEnds())
	}
	if got := w.heldGoal(t, l.child); got != "logic" {
		t.Errorf("the goal held = %q, want logic", got)
	}
}
