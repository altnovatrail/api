package account_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	v1 "github.com/altnovatrail/spec/contracts/novatrail/api/v1"

	"github.com/altnovatrail/api/internal/account"
	"github.com/altnovatrail/api/internal/legal"
	"github.com/altnovatrail/api/internal/legal/legaltest"
)

// before is a day the texts say nothing new on, and after the day they do, on which
// each asks its learner and its owner anew.
var (
	before = time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	after  = time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
)

// everyScope is what version 2 of a consent leaves closed.
var everyScope = []v1.ConsentScope{v1.ConsentScope_CONSENT_SCOPE_PAGE_PHOTOS, v1.ConsentScope_CONSENT_SCOPE_OWN_QUESTIONS,
	v1.ConsentScope_CONSENT_SCOPE_STORED_WORKS}

// renewalWorld is a world whose texts say something new from the day after
// before, its clock on before, and its owner of the US with a profile.
func renewalWorld(t *testing.T) (*world, context.Context) {
	t.Helper()
	texts := legaltest.InForce(t)
	w := newWorldWith(t, []account.Option{account.WithTexts(texts)})
	w.texts = texts
	w.clock.set(before)
	w.allow(t, "US")
	ctx := w.signIn(t, "uid-owner")
	if _, err := w.client.CreateAccount(ctx, &v1.CreateAccountRequest{InviteCode: w.code(t), AdultStated: true,
		AcceptedTexts: w.current(legal.PrivacyPolicy, legal.TermsOfUse)}); err != nil {
		t.Fatal(err)
	}
	w.ownerProfile(t, ctx)
	return w, ctx
}

// current is the current versions of the texts by the world's clock.
func (w *world) current(ids ...string) []*v1.LegalTextRef {
	return w.texts.On(w.clock.Now()).Refs(ids...)
}

// profileOf reads the profile from the account.
func (w *world) profileOf(t *testing.T, ctx context.Context, id string) *v1.Profile {
	t.Helper()
	res, err := w.client.GetAccount(ctx, &v1.GetAccountRequest{})
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range res.GetAccount().GetProfiles() {
		if p.GetProfileId() == id {
			return p
		}
	}
	t.Fatalf("the account has no profile %s", id)
	return nil
}

// asks fails the test unless c says that its consent, to version, is asked
// anew or not, was refused or not, and leaves closed what is given.
func asks(t *testing.T, what string, c *v1.ProfileConsent, version int32, due, refused bool, closed []v1.ConsentScope) {
	t.Helper()
	if c.GetText().GetVersion() != version || c.GetRenewalDue() != due || c.GetRenewalRefused() != refused || !slices.Equal(c.GetClosed(), closed) {
		t.Errorf("%s: %v; want version %d, due %v, refused %v, closed %v", what, c, version, due, refused, closed)
	}
}

// answers reads the versions and the answers kept of the profile, by their time.
func (w *world) answers(t *testing.T, profileID string) string {
	t.Helper()
	var kept string
	if err := w.pool.QueryRow(t.Context(), `SELECT coalesce(string_agg(giver || ' ' || text_version || ' ' || consented, ', ' ORDER BY answered_at), '')
		FROM consent_answers WHERE profile_id = $1`, profileID).Scan(&kept); err != nil {
		t.Fatal(err)
	}
	return kept
}

// The owner is asked the policy and the terms anew once a later version of
// either says what is new, and accepts the current ones beside those accepted
// before; a version not current is refused, and a repeat changes nothing. The
// works of the owner's own profile are kept from that yes on, and not before.
func TestTheOwnerAcceptsTheTextsAnew(t *testing.T) {
	t.Parallel()

	w, ctx := renewalWorld(t)
	due := func() []*v1.LegalTextRef {
		t.Helper()
		res, err := w.client.GetAccount(ctx, &v1.GetAccountRequest{})
		if err != nil {
			t.Fatal(err)
		}
		return res.GetAccount().GetTextsToAccept()
	}
	if asked := due(); len(asked) != 0 {
		t.Errorf("before the day the owner is asked %v, want nothing", asked)
	}
	old := w.current(legal.PrivacyPolicy, legal.TermsOfUse)
	w.clock.set(after)
	// works says whether the server keeps the works of the owner's own profile,
	// in the scope and in the field a build from before reads.
	works := func() bool {
		t.Helper()
		res, err := w.client.GetAccount(ctx, &v1.GetAccountRequest{})
		if err != nil {
			t.Fatal(err)
		}
		p := res.GetAccount().GetProfiles()[0]
		if closed := slices.Contains(p.GetConsent().GetClosed(), v1.ConsentScope_CONSENT_SCOPE_STORED_WORKS); closed == p.GetWorkStorage() {
			t.Errorf("the works closed %v and work_storage %v, want one or the other", closed, p.GetWorkStorage())
		}
		return p.GetWorkStorage()
	}
	if works() {
		t.Error("the owner's works are kept before the yes")
	}
	asked := due()
	if now := w.current(legal.PrivacyPolicy, legal.TermsOfUse); len(asked) != 2 ||
		asked[0].GetVersion() != now[0].GetVersion() || asked[1].GetVersion() != now[1].GetVersion() || asked[0].GetId() != legal.PrivacyPolicy {
		t.Fatalf("from the day the owner is asked %v, want %v", asked, now)
	}
	_, err := w.client.AcceptTexts(ctx, &v1.AcceptTextsRequest{AcceptedTexts: old})
	refusedAs(t, err, connect.CodeFailedPrecondition, v1.Cause_CAUSE_TEXT_NOT_CURRENT)
	_, err = w.client.AcceptTexts(ctx, &v1.AcceptTextsRequest{AcceptedTexts: asked[:1]})
	refusedAs(t, err, connect.CodeFailedPrecondition, v1.Cause_CAUSE_TEXT_NOT_CURRENT)
	for range 2 {
		res, err := w.client.AcceptTexts(ctx, &v1.AcceptTextsRequest{AcceptedTexts: asked})
		if err != nil || len(res.GetAccount().GetTextsToAccept()) != 0 || len(res.GetAccount().GetProfiles()) != 1 ||
			res.GetAccount().GetAcceptedTexts()[0].GetVersion() != asked[0].GetVersion() {
			t.Fatalf("AcceptTexts = %v, %v; want the account with nothing to accept", res, err)
		}
	}
	if !works() {
		t.Error("the owner's works are not kept after the yes")
	}
	if n := w.count(t, "account_texts"); n != 4 {
		t.Errorf("the versions accepted = %d, want the two before kept beside the two new", n)
	}
}

// A parent's consent to a version before the one that says what is new is asked
// anew from its day, with what it does not name closed; a yes puts a consent to
// the current version in its place, the one before kept, and opens it all. A
// repeat is the same answer, and a no after it is "already exists".
func TestAParentConsentsAnew(t *testing.T) {
	t.Parallel()

	w, ctx := renewalWorld(t)
	child := w.childProfile(t, ctx, w.askChild(t, ctx, "k", 9, "US").GetConsentId()).GetProfileId()
	asks(t, "before the day", w.profileOf(t, ctx, child).GetConsent(), 2, false, false, everyScope)
	answer := func(a v1.RenewalAnswer, text *v1.LegalTextRef) (*v1.Profile, error) {
		res, err := w.client.RenewChildConsent(ctx, &v1.RenewChildConsentRequest{ProfileId: child, Answer: a, Text: text})
		return res.GetProfile(), err
	}
	_, err := answer(v1.RenewalAnswer_RENEWAL_ANSWER_REFUSED, w.current(legal.ParentConsent)[0])
	refusedAs(t, err, connect.CodeAlreadyExists, v1.Cause_CAUSE_ALREADY_EXISTS)

	old := w.current(legal.ParentConsent)[0]
	w.clock.set(after)
	now := w.current(legal.ParentConsent)[0]
	asks(t, "from the day", w.profileOf(t, ctx, child).GetConsent(), 2, true, false, everyScope)
	_, err = answer(v1.RenewalAnswer_RENEWAL_ANSWER_CONSENTED, old)
	refusedAs(t, err, connect.CodeFailedPrecondition, v1.Cause_CAUSE_TEXT_NOT_CURRENT)
	_, err = answer(v1.RenewalAnswer_RENEWAL_ANSWER_UNSPECIFIED, now)
	refusedAs(t, err, connect.CodeInvalidArgument, v1.Cause_CAUSE_UNSPECIFIED)
	for range 2 {
		p, err := answer(v1.RenewalAnswer_RENEWAL_ANSWER_CONSENTED, now)
		if err != nil {
			t.Fatal(err)
		}
		asks(t, "after a yes", p.GetConsent(), 3, false, false, nil)
		if p.GetConsent().GetNeed() != v1.ConsentNeed_CONSENT_NEED_NONE || p.GetDeactivation() != nil {
			t.Errorf("after a yes the profile is %v, want it learning", p)
		}
	}
	_, err = answer(v1.RenewalAnswer_RENEWAL_ANSWER_REFUSED, now)
	refusedAs(t, err, connect.CodeAlreadyExists, v1.Cause_CAUSE_ALREADY_EXISTS)
	if kept := w.answers(t, child); kept != "parent 2 true" {
		t.Errorf("the answers kept = %q, want the consent before", kept)
	}
}

// A no deactivates the profile, whose data stay, and keeps the consent before
// with the refusal; the profile returns by a yes alone, which is given later.
func TestAParentRefusesAnew(t *testing.T) {
	t.Parallel()

	w, ctx := renewalWorld(t)
	child := w.childProfile(t, ctx, w.askChild(t, ctx, "k", 9, "US").GetConsentId()).GetProfileId()
	w.clock.set(after)
	now := w.current(legal.ParentConsent)[0]
	answer := func(a v1.RenewalAnswer) *v1.Profile {
		t.Helper()
		res, err := w.client.RenewChildConsent(ctx, &v1.RenewChildConsentRequest{ProfileId: child, Answer: a, Text: now})
		if err != nil {
			t.Fatal(err)
		}
		return res.GetProfile()
	}
	for range 2 {
		p := answer(v1.RenewalAnswer_RENEWAL_ANSWER_REFUSED)
		asks(t, "after a no", p.GetConsent(), 2, true, true, everyScope)
		deactivation(t, "the profile refused", p.GetDeactivation(), after, after.AddDate(1, 0, 0))
	}
	if kept := w.answers(t, child); kept != "parent 3 false" {
		t.Errorf("the answers kept = %q, want one refusal", kept)
	}
	_, err := w.client.ReactivateProfile(ctx, &v1.ReactivateProfileRequest{ProfileId: child})
	refusedAs(t, err, connect.CodeFailedPrecondition, v1.Cause_CAUSE_NO_CONSENT)
	p := answer(v1.RenewalAnswer_RENEWAL_ANSWER_CONSENTED)
	asks(t, "a yes after a no", p.GetConsent(), 3, false, false, nil)
	deactivation(t, "the profile returned", p.GetDeactivation(), time.Time{}, time.Time{})
	if kept := w.answers(t, child); kept != "parent 2 true, parent 3 false" && kept != "parent 3 false, parent 2 true" {
		t.Errorf("the answers kept = %q, want the consent before and the refusal", kept)
	}
	if n := w.count(t, "child_consent_records WHERE method = 'owner_statement'"); n != 1 {
		t.Errorf("minimal records = %d, want the replaced consent's", n)
	}
}

// A profile the owner deactivated while its consent was asked anew stays so
// after a yes, which only a refusal's pause is ended by.
func TestAYesLeavesTheOwnersOwnDeactivation(t *testing.T) {
	t.Parallel()

	w, ctx := renewalWorld(t)
	child := w.childProfile(t, ctx, w.askChild(t, ctx, "k", 9, "US").GetConsentId()).GetProfileId()
	w.clock.set(after)
	if _, err := w.client.DeactivateProfile(ctx, &v1.DeactivateProfileRequest{ProfileId: child}); err != nil {
		t.Fatal(err)
	}
	res, err := w.client.RenewChildConsent(ctx, &v1.RenewChildConsentRequest{ProfileId: child,
		Answer: v1.RenewalAnswer_RENEWAL_ANSWER_CONSENTED, Text: w.current(legal.ParentConsent)[0]})
	if err != nil {
		t.Fatal(err)
	}
	deactivation(t, "the profile the owner deactivated", res.GetProfile().GetDeactivation(), after, after.AddDate(1, 0, 0))
	if _, err := w.client.ReactivateProfile(ctx, &v1.ReactivateProfileRequest{ProfileId: child}); err != nil {
		t.Errorf("ReactivateProfile = %v, want it to go with the consent given", err)
	}
}

// A learner who consented themselves is asked themselves, by GiveOwnConsent: the
// owner's answer is refused, at their profile and at the owner's own.
func TestALearnerConsentsAnewThemselves(t *testing.T) {
	t.Parallel()

	w, ctx := renewalWorld(t)
	teen := w.childProfile(t, ctx, w.askChild(t, ctx, "k", 15, "US").GetConsentId()).GetProfileId()
	give := func(text *v1.LegalTextRef) (*v1.Profile, error) {
		res, err := w.client.GiveOwnConsent(ctx, &v1.GiveOwnConsentRequest{ProfileId: teen, Text: text})
		return res.GetProfile(), err
	}
	old := w.current(legal.TeenConsent)[0]
	if _, err := give(old); err != nil {
		t.Fatal(err)
	}
	w.clock.set(after)
	asks(t, "from the day", w.profileOf(t, ctx, teen).GetConsent(), 2, true, false, everyScope)
	if p, err := give(old); err != nil {
		t.Errorf("a repeat of the consent before = %v, want it to be that consent", err)
	} else {
		asks(t, "a repeat of the consent before", p.GetConsent(), 2, true, false, everyScope)
	}
	owner := w.ownerProfileID(t, ctx)
	for profile, cause := range map[string]v1.Cause{teen: v1.Cause_CAUSE_LEARNER_DECIDES, owner: v1.Cause_CAUSE_UNSPECIFIED} {
		_, err := w.client.RenewChildConsent(ctx, &v1.RenewChildConsentRequest{ProfileId: profile,
			Answer: v1.RenewalAnswer_RENEWAL_ANSWER_CONSENTED, Text: w.current(legal.ParentConsent)[0]})
		if profile == teen {
			refusedAs(t, err, connect.CodePermissionDenied, cause)
		} else if err == nil {
			t.Error("the owner's own profile was asked a parent's consent anew")
		}
	}
	for range 2 {
		p, err := give(w.current(legal.TeenConsent)[0])
		if err != nil {
			t.Fatal(err)
		}
		asks(t, "after the learner's yes", p.GetConsent(), 3, false, false, nil)
	}
	if kept := w.answers(t, teen); kept != "learner 2 true" {
		t.Errorf("the answers kept = %q, want the consent before", kept)
	}
}

// ownerProfileID is the ID of the owner's profile of the account.
func (w *world) ownerProfileID(t *testing.T, ctx context.Context) string {
	t.Helper()
	res, err := w.client.GetAccount(ctx, &v1.GetAccountRequest{})
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range res.GetAccount().GetProfiles() {
		if p.GetOwner() {
			return p.GetProfileId()
		}
	}
	t.Fatal("the account has no owner's profile")
	return ""
}
