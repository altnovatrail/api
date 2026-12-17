package account_test

import (
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	v1 "github.com/altnovatrail/spec/contracts/novatrail/api/v1"

	"github.com/altnovatrail/api/internal/legal"
)

// deactivatedOn is the day the tests deactivate on, and dueOn the day 12 months
// later, which the job deletes on.
var (
	deactivatedOn = time.Date(2026, 3, 10, 9, 30, 0, 0, time.UTC)
	dueOn         = time.Date(2027, 3, 10, 9, 30, 0, 0, time.UTC)
)

// deactivation fails the test unless d is a deactivation of at, due 12 months
// later; a zero at is none.
func deactivation(t *testing.T, what string, d *v1.Deactivation, at, due time.Time) {
	t.Helper()
	switch {
	case at.IsZero() && d != nil:
		t.Errorf("%s is deactivated: %v", what, d)
	case at.IsZero():
	case !d.GetDeactivatedAt().AsTime().Equal(at) || !d.GetDeletionDue().AsTime().Equal(due):
		t.Errorf("%s's deactivation = %v, want %v, due %v", what, d, at, due)
	}
}

// The owner deactivates the account, with every profile in it, by a fresh
// sign-in, and returns it the same way: the deactivated account is refused all
// but what the contract leaves open, and a repeat keeps the date.
func TestAnAccountIsDeactivatedAndReturned(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	w.allow(t, "US")
	ctx := w.owner(t, "uid-owner")
	owner := w.ownerProfile(t, ctx).GetProfileId()
	child := w.childOf(t, ctx, "key", 8)

	_, err := w.client.DeactivateAccount(w.stale(t, "uid-owner"), &v1.DeactivateAccountRequest{})
	refusedAs(t, err, connect.CodeUnauthenticated, v1.Cause_CAUSE_FRESH_SIGN_IN_NEEDED)
	ctx = w.signIn(t, "uid-owner")
	w.clock.set(deactivatedOn)
	res, err := w.client.DeactivateAccount(ctx, &v1.DeactivateAccountRequest{})
	if err != nil {
		t.Fatal(err)
	}
	deactivation(t, "the account", res.GetAccount().GetDeactivation(), deactivatedOn, dueOn)
	w.clock.advance(time.Hour)
	if res, err = w.client.DeactivateAccount(ctx, &v1.DeactivateAccountRequest{}); err != nil {
		t.Fatal(err)
	}
	deactivation(t, "the account repeated", res.GetAccount().GetDeactivation(), deactivatedOn, dueOn)
	account, err := w.client.GetAccount(ctx, &v1.GetAccountRequest{})
	if err != nil || len(account.GetAccount().GetProfiles()) != 2 {
		t.Fatalf("GetAccount = %v, %v; want the account with its two profiles", account, err)
	}
	deactivation(t, "the account read", account.GetAccount().GetDeactivation(), deactivatedOn, dueOn)
	for _, p := range account.GetAccount().GetProfiles() {
		deactivation(t, "a profile of the account", p.GetDeactivation(), time.Time{}, time.Time{})
	}

	// Refused: learning, settings, the PIN, a child's profile on its own.
	for name, call := range map[string]func() error{
		"UpdateProfile": func() error {
			_, err := w.client.UpdateProfile(ctx, &v1.UpdateProfileRequest{ProfileId: owner, Settings: &v1.ProfileSettings{}})
			return err
		},
		"GetQuota": func() error {
			_, err := w.client.GetQuota(ctx, &v1.GetQuotaRequest{ProfileId: child, Action: v1.Action_ACTION_LEARNING})
			return err
		},
		"SetPin": func() error {
			_, err := w.client.SetPin(ctx, &v1.SetPinRequest{IdempotencyKey: "pin", Pin: "1234"})
			return err
		},
		"DeactivateProfile": func() error {
			_, err := w.client.DeactivateProfile(ctx, &v1.DeactivateProfileRequest{ProfileId: child})
			return err
		},
		"ReactivateProfile": func() error {
			_, err := w.client.ReactivateProfile(ctx, &v1.ReactivateProfileRequest{ProfileId: child})
			return err
		},
		"switching the storage of works on": func() error {
			_, err := w.client.SetWorkStorage(ctx, &v1.SetWorkStorageRequest{ProfileId: owner, Action: v1.Action_ACTION_ADULT,
				Enabled: true, Text: w.texts.On(time.Now()).Refs(legal.StorageConsent)[0]})
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			refusedAs(t, call(), connect.CodeFailedPrecondition, v1.Cause_CAUSE_DEACTIVATED)
		})
	}
	// Open: the export, and switching the storage off.
	if _, err := w.client.ExportAccount(ctx, &v1.ExportAccountRequest{}); err != nil {
		t.Errorf("ExportAccount = %v, want it open", err)
	}
	if _, err := w.client.ExportProfile(ctx, &v1.ExportProfileRequest{ProfileId: child}); err != nil {
		t.Errorf("ExportProfile = %v, want it open", err)
	}
	if _, err := w.client.SetWorkStorage(ctx, &v1.SetWorkStorageRequest{ProfileId: owner, Action: v1.Action_ACTION_ADULT}); err != nil {
		t.Errorf("switching the storage off = %v, want it open", err)
	}

	_, err = w.client.ReactivateAccount(w.stale(t, "uid-owner"), &v1.ReactivateAccountRequest{})
	refusedAs(t, err, connect.CodeUnauthenticated, v1.Cause_CAUSE_FRESH_SIGN_IN_NEEDED)
	ctx = w.signIn(t, "uid-owner")
	back, err := w.client.ReactivateAccount(ctx, &v1.ReactivateAccountRequest{})
	if err != nil {
		t.Fatal(err)
	}
	deactivation(t, "the account returned", back.GetAccount().GetDeactivation(), time.Time{}, time.Time{})
	if back, err = w.client.ReactivateAccount(ctx, &v1.ReactivateAccountRequest{}); err != nil || back.GetAccount().GetDeactivation() != nil {
		t.Errorf("a return repeated = %v, %v; want the account as it is", back, err)
	}
	if _, err := w.client.UpdateProfile(ctx, &v1.UpdateProfileRequest{ProfileId: owner, Settings: &v1.ProfileSettings{}}); err != nil {
		t.Errorf("UpdateProfile after the return = %v, want it to go", err)
	}
}

// A child's profile is deactivated and returned on its own: the owner's profile
// only with the account, and the other profiles do not change. A child's
// profile deactivated before its account keeps its own date when the account is
// returned.
func TestAChildsProfileIsDeactivatedAndReturned(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	w.allow(t, "US")
	ctx := w.owner(t, "uid-owner")
	owner := w.ownerProfile(t, ctx).GetProfileId()
	child := w.childOf(t, ctx, "key", 8)

	_, err := w.client.DeactivateProfile(ctx, &v1.DeactivateProfileRequest{ProfileId: owner})
	refusedAs(t, err, connect.CodeInvalidArgument, v1.Cause_CAUSE_UNSPECIFIED)
	w.clock.set(deactivatedOn)
	res, err := w.client.DeactivateProfile(ctx, &v1.DeactivateProfileRequest{ProfileId: child})
	if err != nil {
		t.Fatal(err)
	}
	deactivation(t, "the child's profile", res.GetProfile().GetDeactivation(), deactivatedOn, dueOn)
	w.clock.advance(time.Hour)
	if res, err = w.client.DeactivateProfile(ctx, &v1.DeactivateProfileRequest{ProfileId: child}); err != nil {
		t.Fatal(err)
	}
	deactivation(t, "the child's profile repeated", res.GetProfile().GetDeactivation(), deactivatedOn, dueOn)

	_, err = w.client.UpdateProfile(ctx, &v1.UpdateProfileRequest{ProfileId: child, Settings: &v1.ProfileSettings{}})
	refusedAs(t, err, connect.CodeFailedPrecondition, v1.Cause_CAUSE_DEACTIVATED)
	if _, err := w.client.UpdateProfile(ctx, &v1.UpdateProfileRequest{ProfileId: owner, Settings: &v1.ProfileSettings{}}); err != nil {
		t.Errorf("UpdateProfile of the owner's = %v, want it to go", err)
	}
	if _, err := w.client.ExportProfile(ctx, &v1.ExportProfileRequest{ProfileId: child}); err != nil {
		t.Errorf("ExportProfile = %v, want it open", err)
	}
	account, err := w.client.GetAccount(ctx, &v1.GetAccountRequest{})
	if err != nil {
		t.Fatal(err)
	}
	deactivation(t, "the account", account.GetAccount().GetDeactivation(), time.Time{}, time.Time{})
	for _, p := range account.GetAccount().GetProfiles() {
		if p.GetProfileId() == child {
			deactivation(t, "the child's profile read", p.GetDeactivation(), deactivatedOn, dueOn)
		} else {
			deactivation(t, "the owner's profile", p.GetDeactivation(), time.Time{}, time.Time{})
		}
	}

	// The account deactivated and returned: the child's own deactivation stays.
	if _, err := w.client.DeactivateAccount(ctx, &v1.DeactivateAccountRequest{}); err != nil {
		t.Fatal(err)
	}
	back, err := w.client.ReactivateAccount(ctx, &v1.ReactivateAccountRequest{})
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range back.GetAccount().GetProfiles() {
		if p.GetProfileId() == child {
			deactivation(t, "the child's profile after the account's return", p.GetDeactivation(), deactivatedOn, dueOn)
		}
	}

	// The return; the owner's, never deactivated, is the answer as it is.
	returned, err := w.client.ReactivateProfile(ctx, &v1.ReactivateProfileRequest{ProfileId: child})
	if err != nil {
		t.Fatal(err)
	}
	deactivation(t, "the child's profile returned", returned.GetProfile().GetDeactivation(), time.Time{}, time.Time{})
	if returned, err = w.client.ReactivateProfile(ctx, &v1.ReactivateProfileRequest{ProfileId: owner}); err != nil || returned.GetProfile().GetProfileId() != owner {
		t.Errorf("ReactivateProfile of the owner's = %v, %v; want it as it is", returned, err)
	}
	if _, err := w.client.UpdateProfile(ctx, &v1.UpdateProfileRequest{ProfileId: child, Settings: &v1.ProfileSettings{}}); err != nil {
		t.Errorf("UpdateProfile of the child's returned = %v, want it to go", err)
	}
}

// A deactivated child's profile keeps its place among the three children, and
// its deletion frees it.
func TestADeactivatedChildKeepsItsPlace(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	w.allow(t, "US")
	ctx := w.owner(t, "uid-owner")
	first := w.childOf(t, ctx, "key-1", 8)
	w.childOf(t, ctx, "key-2", 9)
	w.childOf(t, ctx, "key-3", 10)
	if _, err := w.client.DeactivateProfile(ctx, &v1.DeactivateProfileRequest{ProfileId: first}); err != nil {
		t.Fatal(err)
	}
	_, err := w.askConsent(t, ctx, "key-4", 7, "US")
	refusedAs(t, err, connect.CodeResourceExhausted, v1.Cause_CAUSE_TOO_MANY_CONSENTS)
	if _, err := w.client.DeleteProfile(ctx, &v1.DeleteProfileRequest{ProfileId: first}); err != nil {
		t.Fatalf("DeleteProfile of the deactivated = %v, want it open", err)
	}
	if _, err := w.askConsent(t, ctx, "key-5", 7, "US"); err != nil {
		t.Errorf("a consent once the deactivated was deleted = %v, want its place free", err)
	}
}
