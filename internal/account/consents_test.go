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
		ParentConsentText: legal.Spec().On(w.clock.Now()).Refs(legal.ParentConsent)[0],
	})
	return res.GetConsent(), err
}

// confirm confirms a consent, as the operator does.
func (w *world) confirm(t *testing.T, consentID string) {
	t.Helper()
	if _, err := w.pool.Exec(t.Context(), `UPDATE consents SET state = 'confirmed', confirmed_at = now(), method = 'synthetic'
		WHERE id = $1`, consentID); err != nil {
		t.Fatal(err)
	}
}

func TestAConsentForAChildWaitsWithItsCategoryAndCountryAlone(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	w.allow(t, "US")
	ctx := w.owner(t, "uid-owner")
	for _, tc := range []struct {
		age      int32
		category string
		giver    v1.ConsentGiver
	}{{0, "under_13", v1.ConsentGiver_CONSENT_GIVER_PARENT}, {12, "under_13", v1.ConsentGiver_CONSENT_GIVER_PARENT},
		{13, "from_consent_to_18", v1.ConsentGiver_CONSENT_GIVER_LEARNER}, {17, "from_consent_to_18", v1.ConsentGiver_CONSENT_GIVER_LEARNER}} {
		got, err := w.askConsent(t, ctx, "key-"+tc.category+string(rune('a'+tc.age)), tc.age, "US")
		if err != nil {
			t.Fatal(err)
		}
		want := &v1.ChildConsent{ConsentId: got.GetConsentId(), AgeCategory: tc.category, Country: "US",
			State: v1.ConsentState_CONSENT_STATE_WAITING, Giver: tc.giver, RequestCode: got.GetRequestCode()}
		if tc.giver == v1.ConsentGiver_CONSENT_GIVER_PARENT {
			want.Form = v1.FormState_FORM_STATE_NOT_SENT
			if len(got.GetRequestCode()) != 11 || got.GetRequestCode()[5] != '-' {
				t.Errorf("a parent's consent has the code %q, want ABCDE-FGHJK", got.GetRequestCode())
			}
		}
		if !proto.Equal(got, want) {
			t.Errorf("a consent at %d = %v, want %v", tc.age, got, want)
		}
	}
	account, err := w.client.GetAccount(ctx, &v1.GetAccountRequest{})
	if err != nil || len(account.GetAccount().GetChildConsents()) != 4 || len(account.GetAccount().GetProfiles()) != 0 {
		t.Errorf("GetAccount = %v, %v; want the four consents and no profile", account, err)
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

func TestAConsentOfNoFormOrCountryIsRefused(t *testing.T) {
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

func TestAChildsProfileIsMadeByItsConfirmedConsent(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	w.allow(t, "US")
	ctx := w.owner(t, "uid-owner")
	consent, err := w.askConsent(t, ctx, "key", 8, "US")
	if err != nil {
		t.Fatal(err)
	}
	create := func(settings *v1.ProfileSettings) (*v1.Profile, error) {
		res, err := w.client.CreateChildProfile(ctx, &v1.CreateChildProfileRequest{ConsentId: consent.GetConsentId(), Settings: settings})
		return res.GetProfile(), err
	}
	_, err = create(&v1.ProfileSettings{Pseudonym: ptr("Fox")})
	refusedAs(t, err, connect.CodeFailedPrecondition, v1.Cause_CAUSE_NO_CONSENT)

	w.confirm(t, consent.GetConsentId())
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
		Consent:           &v1.ProfileConsent{Giver: v1.ConsentGiver_CONSENT_GIVER_PARENT, Need: v1.ConsentNeed_CONSENT_NEED_NONE},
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
	if err != nil || len(account.GetAccount().GetProfiles()) != 1 || len(account.GetAccount().GetChildConsents()) != 0 {
		t.Errorf("GetAccount = %v, %v; want the profile and no consent waiting", account, err)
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
	w.confirm(t, theirs.GetConsentId())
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
	w.confirm(t, consent.GetConsentId())
	w.ownerFails.Store(true)
	_, err = w.client.CreateChildProfile(ctx, &v1.CreateChildProfileRequest{ConsentId: consent.GetConsentId(),
		Settings: &v1.ProfileSettings{Pseudonym: ptr("Fox")}})
	refusedAs(t, err, connect.CodeUnavailable, v1.Cause_CAUSE_UNSPECIFIED)
	var bound bool
	if err := w.pool.QueryRow(t.Context(), `SELECT profile_id IS NOT NULL FROM consents`).Scan(&bound); err != nil || bound || w.count(t, "profiles") != 0 {
		t.Errorf("bound %v, %v, profiles %d; want the transaction rolled back", bound, err, w.count(t, "profiles"))
	}
}

// consentsLimit is the consents for a child that may wait under an account.
const consentsLimit = account.WaitingConsentsMax

// Consents wait up to the limit: one more is CAUSE_TOO_MANY_CONSENTS, and a
// repeat at the limit is still the same consent. A confirmed consent and
// another account's do not count.
func TestConsentsWaitUpToTheLimit(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	w.allow(t, "US")
	ctx := w.owner(t, "uid-owner")
	var last *v1.ChildConsent
	for i := range consentsLimit + 1 {
		consent, err := w.askConsent(t, ctx, fmt.Sprintf("key-%d", i), 8, "US")
		if err != nil {
			t.Fatalf("consent %d: %v", i, err)
		}
		if i == 0 {
			w.confirm(t, consent.GetConsentId())
		}
		last = consent
	}
	_, err := w.askConsent(t, ctx, "key-over", 8, "US")
	refusedAs(t, err, connect.CodeResourceExhausted, v1.Cause_CAUSE_TOO_MANY_CONSENTS)
	again, err := w.askConsent(t, ctx, fmt.Sprintf("key-%d", consentsLimit), 8, "US")
	if err != nil || !proto.Equal(again, last) {
		t.Errorf("the repeat at the limit = %v, %v; want the same consent, %v", again, err, last)
	}
	other := w.owner(t, "uid-other")
	if _, err := w.askConsent(t, other, "key-0", 8, "US"); err != nil {
		t.Errorf("another account's consent: %v", err)
	}
	if n := w.count(t, "consents WHERE state = 'waiting'"); n != consentsLimit+1 {
		t.Errorf("consents waiting = %d, want %d", n, consentsLimit+1)
	}
}

// Requests beside each other at the limit go one after the other on the
// account's row: one of them takes the last place, and the rest are refused.
func TestConsentsAskedTogetherKeepToTheLimit(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	w.allow(t, "US")
	ctx := w.owner(t, "uid-owner")
	for i := range consentsLimit - 1 {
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
	if n := w.count(t, "consents"); taken != 1 || n != consentsLimit {
		t.Errorf("%d took a place and %d consents wait, want 1 and %d", taken, n, consentsLimit)
	}
}

// countFails is the database with the count of the consents that wait failing in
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

// A count of the consents that fails is a failure, and leaves no consent.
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
