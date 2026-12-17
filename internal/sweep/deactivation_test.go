package sweep_test

import (
	"testing"
	"time"

	"github.com/altnovatrail/api/internal/logging"
)

// deactivate dates the deactivation of the table's row id at at.
func (w *world) deactivate(t *testing.T, table, id string, at time.Time) {
	t.Helper()
	if _, err := w.pool.Exec(t.Context(), `UPDATE `+table+` SET deactivated_at = $2 WHERE id = $1`, id, at); err != nil {
		t.Fatal(err)
	}
}

// What the owner deactivated is deleted 12 months after, by its own date,
// whatever requests came since; before then it is kept, an idle profile of it
// too, and a child's profile deactivated on its own goes by its own date, its
// account deactivated or not.
func TestADeactivationIsDeletedAtTheEndOfItsTerm(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	now := time.Now().UTC()
	past, within, longAgo := now.AddDate(-1, 0, -1), now.AddDate(0, -11, 0), now.AddDate(-1, 0, -1)

	// An account past its term, asked today: it goes with its profiles.
	gone := w.account(t, "uid-gone", now)
	goneOwner := w.profile(t, gone, now, true)
	goneChild := w.profile(t, gone, longAgo, false)
	w.deactivate(t, "accounts", gone, past)
	// An account within its term, a profile of it idle, and a child of it
	// deactivated on its own past its term.
	kept := w.account(t, "uid-kept", now)
	keptIdle := w.profile(t, kept, longAgo, true)
	keptChildGone := w.profile(t, kept, now, false)
	w.deactivate(t, "accounts", kept, within)
	w.deactivate(t, "profiles", keptChildGone, past)
	// An account not deactivated: a child past its term, and one within it,
	// idle.
	active := w.account(t, "uid-active", now)
	activeChildGone := w.profile(t, active, now, false)
	activeChildKept := w.profile(t, active, longAgo, false)
	w.deactivate(t, "profiles", activeChildGone, past)
	w.deactivate(t, "profiles", activeChildKept, within)

	report := w.run(t)
	if !report.Clean() {
		t.Fatalf("report = %+v, want a clean pass", report)
	}
	for name, want := range map[string]int64{
		logging.StepIdleAccounts: 0, logging.StepIdleProfiles: 0,
		logging.StepDeactivatedAccounts: 1, logging.StepDeactivatedProfiles: 2,
	} {
		if got := step(t, report, name).Done; got != want {
			t.Errorf("%s did %d, want %d", name, got, want)
		}
	}
	if w.count(t, "accounts WHERE id = $1", gone) != 0 || w.count(t, "profiles WHERE account_id = $1", gone) != 0 ||
		!w.removed("uid-gone") || w.owns(t, gone, goneOwner) || w.owns(t, gone, goneChild) {
		t.Error("the account past its term was not deleted with its profiles")
	}
	for _, p := range []struct{ account, profile string }{{kept, keptIdle}, {active, activeChildKept}} {
		if w.count(t, "profiles WHERE id = $1", p.profile) != 1 || !w.owns(t, p.account, p.profile) {
			t.Error("a profile within its deactivation's term was deleted")
		}
	}
	for _, p := range []struct{ account, profile string }{{kept, keptChildGone}, {active, activeChildGone}} {
		if w.count(t, "profiles WHERE id = $1", p.profile) != 0 || w.owns(t, p.account, p.profile) {
			t.Error("a child's profile past its term was not deleted")
		}
	}
	if w.count(t, "accounts WHERE id = $1 AND deleting_at IS NULL", kept) != 1 || w.removed("uid-kept") {
		t.Error("the account within its term was deleted")
	}
}
