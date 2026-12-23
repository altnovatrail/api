package account_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"connectrpc.com/connect/v2"
	v1 "github.com/altnovatrail/spec/contracts/novatrail/api/v1"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/protobuf/proto"

	"github.com/altnovatrail/api/internal/account"
	"github.com/altnovatrail/api/internal/authz"
	"github.com/altnovatrail/api/internal/legal"
	"github.com/altnovatrail/api/internal/rpc"
)

func (w *world) askConsent(t *testing.T, ctx context.Context, key string, age int32, country string) (*v1.ChildConsent, error) {
	t.Helper()
	res, err := w.client.RequestChildConsent(ctx, &v1.RequestChildConsentRequest{
		IdempotencyKey: key, AgeYears: ptr(age), Country: country,
		ParentConsentText: w.texts.On(w.clock.Now()).Refs(legal.ParentConsent)[0], ParentStated: true,
	})
	return res.GetConsent(), err
}

// confirm confirms a consent in the database, as a learner's own consent given
// does.
func (w *world) confirm(t *testing.T, consentID string) {
	t.Helper()
	if _, err := w.pool.Exec(t.Context(), `UPDATE consents SET state = 'confirmed', confirmed_at = now(), method = 'synthetic'
		WHERE id = $1`, consentID); err != nil {
		t.Fatal(err)
	}
}

// A consent for a child keeps its category and country alone: a parent's is
// given at once by the owner's mark, with its method and the version of
// parent-consent; the learner's own waits for them.
func TestAConsentForAChildHasItsCategoryAndCountryAlone(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	w.allow(t, "US")
	ctx := w.owner(t, "uid-owner")
	for _, tc := range []struct {
		age      int32
		category string
		giver    v1.ConsentGiver
	}{{0, "under_13", v1.ConsentGiver_CONSENT_GIVER_PARENT}, {12, "under_13", v1.ConsentGiver_CONSENT_GIVER_PARENT},
		{17, "from_consent_to_18", v1.ConsentGiver_CONSENT_GIVER_LEARNER}} {
		got, err := w.askConsent(t, ctx, "key-"+tc.category+string(rune('a'+tc.age)), tc.age, "US")
		if err != nil {
			t.Fatal(err)
		}
		want := &v1.ChildConsent{ConsentId: got.GetConsentId(), AgeCategory: tc.category, Country: "US",
			State: v1.ConsentState_CONSENT_STATE_WAITING, Giver: tc.giver}
		if tc.giver == v1.ConsentGiver_CONSENT_GIVER_PARENT {
			want.State, want.Method = v1.ConsentState_CONSENT_STATE_CONFIRMED, v1.ConsentMethod_CONSENT_METHOD_OWNER_STATEMENT
		}
		if !proto.Equal(got, want) {
			t.Errorf("a consent at %d = %v, want %v", tc.age, got, want)
		}
	}
	var parents int
	if err := w.pool.QueryRow(t.Context(), `SELECT count(*) FROM consents WHERE giver = 'parent' AND method = 'owner_statement'
		AND text_version = $1 AND confirmed_at IS NOT NULL`,
		w.texts.On(w.clock.Now()).Refs(legal.ParentConsent)[0].GetVersion()).Scan(&parents); err != nil || parents != 2 {
		t.Errorf("parents' consents by the mark = %d, %v; want 2, each confirmed with its version", parents, err)
	}
	account, err := w.client.GetAccount(ctx, &v1.GetAccountRequest{})
	if err != nil || len(account.GetAccount().GetChildConsents()) != 3 || len(account.GetAccount().GetProfiles()) != 0 {
		t.Errorf("GetAccount = %v, %v; want the three consents and no profile", account, err)
	}
}

func TestARepeatOfAConsentIsTheSameConsent(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	w.allow(t, "US", "CA")
	ctx := w.owner(t, "uid-owner")
	first, err := w.askConsent(t, ctx, "key", 9, "US")
	if err != nil {
		t.Fatal(err)
	}
	again, err := w.askConsent(t, ctx, "key", 9, "US")
	if err != nil || !proto.Equal(again, first) {
		t.Errorf("the repeat = %v, %v; want the first consent, %v", again, err, first)
	}
	// Another age or country under the key is another request.
	_, err = w.askConsent(t, ctx, "key", 10, "US")
	refusedAs(t, err, connect.CodeInvalidArgument, v1.Cause_CAUSE_KEY_ALREADY_USED)
	_, err = w.askConsent(t, ctx, "key", 9, "CA")
	refusedAs(t, err, connect.CodeInvalidArgument, v1.Cause_CAUSE_KEY_ALREADY_USED)
	if n := w.count(t, "consents"); n != 1 {
		t.Errorf("consents = %d, want one", n)
	}
}

func TestAConsentOfNoFormOrCountryOrMarkIsRefused(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	w.allow(t, "US")
	ctx := w.owner(t, "uid-owner")
	for _, age := range []int32{-1, 18, 40} {
		_, err := w.askConsent(t, ctx, "k", age, "US")
		refusedAs(t, err, connect.CodeInvalidArgument, v1.Cause_CAUSE_UNSPECIFIED)
	}
	_, err := w.client.RequestChildConsent(ctx, &v1.RequestChildConsentRequest{IdempotencyKey: "k", Country: "US"})
	refusedAs(t, err, connect.CodeInvalidArgument, v1.Cause_CAUSE_UNSPECIFIED)
	_, err = w.askConsent(t, ctx, "k", 9, "us")
	refusedAs(t, err, connect.CodeInvalidArgument, v1.Cause_CAUSE_UNSPECIFIED)
	_, err = w.askConsent(t, ctx, "", 9, "US")
	refusedAs(t, err, connect.CodeInvalidArgument, v1.Cause_CAUSE_UNSPECIFIED)
	for _, country := range []string{"CA", "GB"} {
		_, err = w.askConsent(t, ctx, "k-"+country, 9, country)
		refusedAs(t, err, connect.CodeFailedPrecondition, v1.Cause_CAUSE_COUNTRY_NOT_ACCEPTED)
	}
	// A parent's consent with no mark is malformed.
	_, err = w.client.RequestChildConsent(ctx, &v1.RequestChildConsentRequest{IdempotencyKey: "k-unmarked", AgeYears: ptr(int32(9)),
		Country: "US", ParentConsentText: w.texts.On(w.clock.Now()).Refs(legal.ParentConsent)[0]})
	refusedAs(t, err, connect.CodeInvalidArgument, v1.Cause_CAUSE_UNSPECIFIED)
	if n := w.count(t, "consents"); n != 0 {
		t.Errorf("consents = %d, want none", n)
	}
}

// The age in years lives in the request alone: neither the consent nor the
// key's record holds it, and a fast hash of the request would give it back.
func TestTheAgeInYearsIsKeptNowhere(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	w.allow(t, "US")
	ctx := w.owner(t, "uid-owner")
	if _, err := w.askConsent(t, ctx, "key", 11, "US"); err != nil {
		t.Fatal(err)
	}
	var consent, fingerprint string
	// Every column but the IDs and the times, which hold digits of their own.
	if err := w.pool.QueryRow(t.Context(), `SELECT (to_jsonb(c) - 'id' - 'account_id' - 'requested_at')::text FROM consents c`).Scan(&consent); err != nil {
		t.Fatal(err)
	}
	if err := w.pool.QueryRow(t.Context(), `SELECT fingerprint FROM idempotency_keys`).Scan(&fingerprint); err != nil {
		t.Fatal(err)
	}
	// Each value of each column, to its leaves, and not the text of the row: a
	// random code of the row may hold the digits of the age.
	var columns map[string]any
	if err := json.Unmarshal([]byte(consent), &columns); err != nil {
		t.Fatal(err)
	}
	for _, held := range []any{11.0, "11", []any{"x", 11.0}, map[string]any{"age": "11"}} {
		if !holdsAge(held, 11) {
			t.Errorf("the check misses the age in %v", held)
		}
	}
	if holdsAge("k11q", 11) || holdsAge(111.0, 11) {
		t.Error("the check takes digits of a code or another number for the age")
	}
	for column, value := range columns {
		if holdsAge(value, 11) {
			t.Errorf("the consent's %s = %v holds the age", column, value)
		}
	}
	if !strings.HasPrefix(fingerprint, "$argon2id$") {
		t.Errorf("fingerprint %s; want a slow one", fingerprint)
	}
}

// holdsAge says whether a value of JSON is the age, as a number or as its
// digits, or holds it among its values.
func holdsAge(value any, age int) bool {
	switch v := value.(type) {
	case float64:
		return v == float64(age)
	case string:
		return v == strconv.Itoa(age)
	case []any:
		return slices.ContainsFunc(v, func(e any) bool { return holdsAge(e, age) })
	case map[string]any:
		for _, e := range v {
			if holdsAge(e, age) {
				return true
			}
		}
	}
	return false
}

// A version of parent-consent before the first written for the owner's mark
// asks for a signed form: a parent's consent under it is refused as not current
// for the mark, and the learner's own, which takes no mark, goes, and so does
// the age given again with the mark where a parent's consent stands, which
// takes none.
func TestAMarkUnderAVersionOfAFormIsRefused(t *testing.T) {
	t.Parallel()

	form := textsUpTo(t, 1)
	w := newWorldWith(t, []account.Option{account.WithTexts(form)})
	w.texts = form
	w.allow(t, "US")
	ctx := w.owner(t, "uid-owner")
	_, err := w.askConsent(t, ctx, "k-child", 9, "US")
	refusedAs(t, err, connect.CodeFailedPrecondition, v1.Cause_CAUSE_TEXT_NOT_CURRENT)
	if teen, err := w.askConsent(t, ctx, "k-teen", 15, "US"); err != nil || teen.GetGiver() != v1.ConsentGiver_CONSENT_GIVER_LEARNER {
		t.Errorf("the learner's own consent under version 1 = %v, %v; want it waiting", teen, err)
	}
	if n := w.count(t, "consents WHERE giver = 'parent'"); n != 0 {
		t.Errorf("parents' consents = %d, want none", n)
	}
	child := w.childProfile(t, ctx, w.askChild(t, ctx, "k-made", 15, "US").GetConsentId())
	if _, err := w.pool.Exec(t.Context(), `UPDATE consents SET giver = 'parent', state = 'confirmed', confirmed_at = now(),
		method = 'owner_statement', age_category = 'under_13' WHERE profile_id = $1`, child.GetProfileId()); err != nil {
		t.Fatal(err)
	}
	for _, age := range []int32{10, 16} {
		res, err := w.client.RestateAge(ctx, &v1.RestateAgeRequest{ProfileId: child.GetProfileId(), IdempotencyKey: fmt.Sprint("k-", age),
			AgeYears: ptr(age), Country: "US", ParentConsentText: form.On(w.clock.Now()).Refs(legal.ParentConsent)[0], ParentStated: true})
		if err != nil || res.GetProfile().GetConsent().GetGiver() != v1.ConsentGiver_CONSENT_GIVER_PARENT {
			t.Errorf("RestateAge to %d with the mark under version 1 = %v, %v; want the parent's consent standing", age, res, err)
		}
	}
}

func TestAChildsProfileIsMadeByItsConfirmedConsent(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	w.allow(t, "US")
	ctx := w.owner(t, "uid-owner")
	// A parent's consent that waits — one RestateAge asked without the mark —
	// makes no profile.
	var waiting string
	if err := w.pool.QueryRow(t.Context(), `INSERT INTO consents (account_id, subject, state, age_category, country, giver)
		SELECT id, 'child', 'waiting', 'under_13', 'US', 'parent' FROM accounts WHERE auth_uid = 'uid-owner' RETURNING id`).Scan(&waiting); err != nil {
		t.Fatal(err)
	}
	_, err := w.client.CreateChildProfile(ctx, &v1.CreateChildProfileRequest{ConsentId: waiting, Settings: &v1.ProfileSettings{Pseudonym: ptr("Fox")}})
	refusedAs(t, err, connect.CodeFailedPrecondition, v1.Cause_CAUSE_NO_CONSENT)
	consent, err := w.askConsent(t, ctx, "key", 8, "US")
	if err != nil {
		t.Fatal(err)
	}
	create := func(settings *v1.ProfileSettings) (*v1.Profile, error) {
		res, err := w.client.CreateChildProfile(ctx, &v1.CreateChildProfileRequest{ConsentId: consent.GetConsentId(), Settings: settings})
		return res.GetProfile(), err
	}
	_, err = create(&v1.ProfileSettings{})
	refusedAs(t, err, connect.CodeInvalidArgument, v1.Cause_CAUSE_UNSPECIFIED)
	got, err := create(&v1.ProfileSettings{Pseudonym: ptr("Fox")})
	if err != nil {
		t.Fatal(err)
	}
	on := true
	want := &v1.Profile{
		ProfileId: got.GetProfileId(), Pseudonym: "Fox", AgeCategory: "under_13", Country: "US",
		PresentationStyle: &v1.PresentationStyle{Voicing: &v1.Voicing{Enabled: &on, Speed: v1.VoicingSpeed_VOICING_SPEED_NORMAL}},
		HintMode:          v1.HintMode_HINT_MODE_SHOW_WHERE,
		Consent: &v1.ProfileConsent{Giver: v1.ConsentGiver_CONSENT_GIVER_PARENT, Need: v1.ConsentNeed_CONSENT_NEED_NONE,
			Method: v1.ConsentMethod_CONSENT_METHOD_OWNER_STATEMENT, Text: &v1.LegalTextRef{Id: legal.ParentConsent, Version: 2},
			// Version 2 names none of them.
			Closed: []v1.ConsentScope{v1.ConsentScope_CONSENT_SCOPE_PAGE_PHOTOS, v1.ConsentScope_CONSENT_SCOPE_OWN_QUESTIONS,
				v1.ConsentScope_CONSENT_SCOPE_STORED_WORKS}},
	}
	if !proto.Equal(got, want) {
		t.Errorf("CreateChildProfile = %v\nwant %v", got, want)
	}
	var accountID string
	if err := w.pool.QueryRow(t.Context(), `SELECT account_id FROM consents WHERE profile_id = $1`, got.GetProfileId()).Scan(&accountID); err != nil {
		t.Fatalf("the consent is not bound to the profile: %v", err)
	}
	if can, err := w.rights.Can(t.Context(), accountID, authz.CanLearn, got.GetProfileId()); err != nil || !can {
		t.Errorf("can_learn = %v, %v; want the tuple written", can, err)
	}
	// Its repeat is told it is there; the account no longer gives the consent.
	_, err = create(&v1.ProfileSettings{Pseudonym: ptr("Fox")})
	refusedAs(t, err, connect.CodeAlreadyExists, v1.Cause_CAUSE_ALREADY_EXISTS)
	account, err := w.client.GetAccount(ctx, &v1.GetAccountRequest{})
	if err != nil || len(account.GetAccount().GetProfiles()) != 1 || len(account.GetAccount().GetChildConsents()) != 1 {
		t.Errorf("GetAccount = %v, %v; want the profile and the parent's consent that waits", account, err)
	}
	// "Ask before showing", which no screen has, is no setting of a child's:
	// ignored, and given off.
	res, err := w.client.UpdateProfile(ctx, &v1.UpdateProfileRequest{ProfileId: got.GetProfileId(),
		Settings: &v1.ProfileSettings{AskBeforeShowing: ptr(true)}})
	if err != nil || res.GetProfile().GetAskBeforeShowing() {
		t.Errorf("UpdateProfile of ask before showing = %v, %v; want it ignored", res, err)
	}
}

func TestAConsentOfAnotherOrOfNoneIsNotFound(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	w.allow(t, "US")
	other := w.owner(t, "uid-other")
	theirs, err := w.askConsent(t, other, "key", 8, "US")
	if err != nil {
		t.Fatal(err)
	}
	ctx := w.owner(t, "uid-owner")
	for _, id := range []string{theirs.GetConsentId(), "00000000-0000-0000-0000-000000000000", strings.ToUpper(theirs.GetConsentId()), "not-a-uuid"} {
		_, err := w.client.CreateChildProfile(ctx, &v1.CreateChildProfileRequest{ConsentId: id, Settings: &v1.ProfileSettings{Pseudonym: ptr("Fox")}})
		refusedAs(t, err, connect.CodeNotFound, v1.Cause_CAUSE_NOT_FOUND)
	}
}

func TestAChildsTupleNotWrittenLeavesNoProfile(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	w.allow(t, "US")
	ctx := w.owner(t, "uid-owner")
	consent, err := w.askConsent(t, ctx, "key", 8, "US")
	if err != nil {
		t.Fatal(err)
	}
	w.ownerFails.Store(true)
	_, err = w.client.CreateChildProfile(ctx, &v1.CreateChildProfileRequest{ConsentId: consent.GetConsentId(),
		Settings: &v1.ProfileSettings{Pseudonym: ptr("Fox")}})
	refusedAs(t, err, connect.CodeUnavailable, v1.Cause_CAUSE_UNSPECIFIED)
	var bound bool
	if err := w.pool.QueryRow(t.Context(), `SELECT profile_id IS NOT NULL FROM consents`).Scan(&bound); err != nil || bound || w.count(t, "profiles") != 0 {
		t.Errorf("bound %v, %v, profiles %d; want the transaction rolled back", bound, err, w.count(t, "profiles"))
	}
}

// childrenLimit is how many children an account may have, by the contract.
const childrenLimit = 3

// An account has three children at most: its children's profiles and its
// consents with no profile, waiting or confirmed, together, and the owner's
// profile not among them. One more is CAUSE_TOO_MANY_CONSENTS, a repeat at the
// limit is still the same consent, and a consent taken back frees its place.
// Another account's children do not count.
func TestChildrenUpToTheLimit(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	w.allow(t, "US")
	ctx := w.owner(t, "uid-owner")
	w.ownerProfile(t, ctx)
	w.childProfile(t, ctx, w.askChild(t, ctx, "key-0", 8, "US").GetConsentId())
	w.askChild(t, ctx, "key-1", 8, "US")
	last := w.askChild(t, ctx, "key-2", 15, "US")
	_, err := w.askConsent(t, ctx, "key-over", 8, "US")
	refusedAs(t, err, connect.CodeResourceExhausted, v1.Cause_CAUSE_TOO_MANY_CONSENTS)
	again, err := w.askConsent(t, ctx, "key-2", 15, "US")
	if err != nil || !proto.Equal(again, last) {
		t.Errorf("the repeat at the limit = %v, %v; want the same consent, %v", again, err, last)
	}
	other := w.owner(t, "uid-other")
	if _, err := w.askConsent(t, other, "key-0", 8, "US"); err != nil {
		t.Errorf("another account's consent: %v", err)
	}
	if _, err := w.client.CancelChildConsent(ctx, &v1.CancelChildConsentRequest{ConsentId: last.GetConsentId()}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.askConsent(t, ctx, "key-freed", 8, "US"); err != nil {
		t.Errorf("a consent in the place freed: %v", err)
	}
	_, err = w.askConsent(t, ctx, "key-over-again", 8, "US")
	refusedAs(t, err, connect.CodeResourceExhausted, v1.Cause_CAUSE_TOO_MANY_CONSENTS)
}

// Requests beside each other at the limit go one after the other on the
// account's row: one of them takes the last place, and the rest are refused.
func TestConsentsAskedTogetherKeepToTheLimit(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	w.allow(t, "US")
	ctx := w.owner(t, "uid-owner")
	for i := range childrenLimit - 1 {
		if _, err := w.askConsent(t, ctx, fmt.Sprintf("key-%d", i), 8, "US"); err != nil {
			t.Fatal(err)
		}
	}
	const together = 5
	errs := make(chan error, together)
	var wg sync.WaitGroup
	for i := range together {
		wg.Go(func() {
			_, err := w.askConsent(t, as(t, "uid-owner"), fmt.Sprintf("key-together-%d", i), 8, "US")
			errs <- err
		})
	}
	wg.Wait()
	close(errs)
	taken := 0
	for err := range errs {
		if err == nil {
			taken++
			continue
		}
		refusedAs(t, err, connect.CodeResourceExhausted, v1.Cause_CAUSE_TOO_MANY_CONSENTS)
	}
	if n := w.count(t, "consents"); taken != 1 || n != childrenLimit {
		t.Errorf("%d took a place and %d consents are there, want 1 and %d", taken, n, childrenLimit)
	}
}

// countFails is the database with the count of the children failing in
// every transaction, and every other statement as it is.
type countFails struct{ *pgxpool.Pool }

func (c countFails) Begin(ctx context.Context) (pgx.Tx, error) {
	tx, err := c.Pool.Begin(ctx)
	return countFailsTx{tx}, err
}

func (c countFails) BeginTx(ctx context.Context, options pgx.TxOptions) (pgx.Tx, error) {
	tx, err := c.Pool.BeginTx(ctx, options)
	return countFailsTx{tx}, err
}

type countFailsTx struct{ pgx.Tx }

type failedCount struct{}

func (failedCount) Scan(...any) error { return errors.New("the test's count fails") }

func (t countFailsTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if strings.Contains(sql, "SELECT count(*) FROM consents") {
		return failedCount{}
	}
	return t.Tx.QueryRow(ctx, sql, args...)
}

// A count of the children that fails is a failure, and leaves no consent.
func TestAConsentWhoseCountFailsIsAFailure(t *testing.T) {
	t.Parallel()

	w := newWorld(t, func(pool *pgxpool.Pool) rpc.DB { return countFails{pool} })
	w.allow(t, "US")
	ctx := w.owner(t, "uid-owner")
	_, err := w.askConsent(t, ctx, "key", 8, "US")
	refusedAs(t, err, connect.CodeUnavailable, v1.Cause_CAUSE_UNSPECIFIED)
	if n := w.count(t, "consents"); n != 0 {
		t.Errorf("consents = %d, want none", n)
	}
}
