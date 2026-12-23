package account_test

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/altnovatrail/spec"
	v1 "github.com/altnovatrail/spec/contracts/novatrail/api/v1"
	"google.golang.org/protobuf/proto"

	"github.com/altnovatrail/api/internal/account"
	"github.com/altnovatrail/api/internal/legal"
	"github.com/altnovatrail/api/internal/store"
)

// texts is the current version of each of ids today in the worlds' texts, as a
// request names them: the tests that call it do not move the clock of their
// world.
func texts(ids ...string) []*v1.LegalTextRef {
	set, err := marked()
	if err != nil {
		panic(err)
	}
	return set.On(time.Now()).Refs(ids...)
}

func text(id string) *v1.LegalTextRef { return texts(id)[0] }

// An account is made on the current versions of the policy and the terms, which
// it records; a text left out, or a version not current, is refused.
func TestAnAccountIsMadeOnTheCurrentTexts(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := w.signIn(t, "uid-owner")
	code := w.code(t)
	policy := text(legal.PrivacyPolicy)
	old := &v1.LegalTextRef{Id: legal.PrivacyPolicy, Version: policy.GetVersion() - 1}
	for _, refs := range [][]*v1.LegalTextRef{nil, {policy}, {old, text(legal.TermsOfUse)}} {
		_, err := w.client.CreateAccount(ctx, &v1.CreateAccountRequest{InviteCode: code, AdultStated: true, AcceptedTexts: refs})
		refusedAs(t, err, connect.CodeFailedPrecondition, v1.Cause_CAUSE_TEXT_NOT_CURRENT)
	}
	if _, err := w.client.CreateAccount(ctx, &v1.CreateAccountRequest{InviteCode: code, AdultStated: true,
		AcceptedTexts: texts(legal.TermsOfUse, legal.PrivacyPolicy)}); err != nil {
		t.Fatal(err)
	}
	if n := w.count(t, "account_texts"); n != 2 {
		t.Errorf("account_texts = %d, want the two texts", n)
	}
}

// The texts a request names are those of its day in UTC: version 3 of the tag's
// policy, which applies from 2026-11-27, is refused the minute before, and
// version 2 the minute after, when 3 is current.
func TestTheTextsOfARequestAreThoseOfItsDay(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := w.signIn(t, "uid-owner")
	code := w.code(t)
	create := func(policy int32) error {
		terms := legal.Spec().On(w.clock.Now()).Refs(legal.TermsOfUse)
		_, err := w.client.CreateAccount(ctx, &v1.CreateAccountRequest{InviteCode: code, AdultStated: true,
			AcceptedTexts: append(terms, &v1.LegalTextRef{Id: legal.PrivacyPolicy, Version: policy})})
		return err
	}
	w.clock.set(time.Date(2026, 11, 26, 23, 59, 0, 0, time.UTC))
	refusedAs(t, create(3), connect.CodeFailedPrecondition, v1.Cause_CAUSE_TEXT_NOT_CURRENT)
	w.clock.set(time.Date(2026, 11, 27, 0, 1, 0, 0, time.UTC))
	refusedAs(t, create(2), connect.CodeFailedPrecondition, v1.Cause_CAUSE_TEXT_NOT_CURRENT)
	if err := create(3); err != nil {
		t.Fatal(err)
	}
}

// A repeat under its key past the day a text comes into force is its first
// answer, since the texts are checked after the key, while a request of its own
// is held to the new current version: here parent-consent applies from
// 2026-11-27 alone, so the day before a consent names none, as the learner's
// own, which takes no mark, may.
func TestARepeatPastTheDayOfATextIsItsFirstAnswer(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	sub, err := fs.Sub(spec.Legal, "texts")
	if err != nil {
		t.Fatal(err)
	}
	passport, err := fs.ReadFile(spec.Legal, "legal.yaml")
	if err != nil {
		t.Fatal(err)
	}
	version, err := fs.ReadFile(spec.Legal, "VERSION")
	if err != nil {
		t.Fatal(err)
	}
	const was = "  parent-consent:\n    place: app\n    versions:\n      - version: 1\n        status: in_force\n        in_force_since: \"2026-11-11\""
	if !bytes.Contains(passport, []byte(was)) {
		t.Fatal("the tag's legal.yaml has no parent-consent of 2026-11-11")
	}
	passport = bytes.Replace(passport, []byte(was), []byte(strings.Replace(was, "2026-11-11", "2026-11-27", 1)), 1)
	if err := errors.Join(os.CopyFS(filepath.Join(dir, "texts"), sub), os.WriteFile(filepath.Join(dir, "legal.yaml"), passport, 0o644),
		os.WriteFile(filepath.Join(dir, "VERSION"), version, 0o644)); err != nil {
		t.Fatal(err)
	}
	before := time.Date(2026, 11, 26, 23, 59, 30, 0, time.UTC)
	later, err := legal.LoadDir(dir, before)
	if err != nil {
		t.Fatal(err)
	}
	w := newWorldWith(t, []account.Option{account.WithTexts(later)})
	w.clock.set(before)
	w.allow(t, "US")
	ctx := w.owner(t, "uid-owner")
	ask := func(key string) (*v1.RequestChildConsentResponse, error) {
		return w.client.RequestChildConsent(ctx, &v1.RequestChildConsentRequest{IdempotencyKey: key, AgeYears: ptr(int32(15)), Country: "US"})
	}
	first, err := ask("k-before")
	if err != nil {
		t.Fatal(err)
	}
	w.clock.set(before.Add(time.Minute))
	again, err := ask("k-before")
	if err != nil || again.GetConsent().GetConsentId() != first.GetConsent().GetConsentId() {
		t.Errorf("the repeat past the day = %v, %v; want the consent %s", again, err, first.GetConsent().GetConsentId())
	}
	_, err = ask("k-after")
	refusedAs(t, err, connect.CodeFailedPrecondition, v1.Cause_CAUSE_TEXT_NOT_CURRENT)
}

// askChild asks the consent for a child of age in the country.
func (w *world) askChild(t *testing.T, ctx context.Context, key string, age int32, country string) *v1.ChildConsent {
	t.Helper()
	c, err := w.askConsent(t, ctx, key, age, country)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// childProfile creates the profile of the consent.
func (w *world) childProfile(t *testing.T, ctx context.Context, consentID string) *v1.Profile {
	t.Helper()
	res, err := w.client.CreateChildProfile(ctx, &v1.CreateChildProfileRequest{ConsentId: consentID,
		Settings: &v1.ProfileSettings{Pseudonym: ptr("Fox")}})
	if err != nil {
		t.Fatal(err)
	}
	return res.GetProfile()
}

// A learner from the age of digital consent of their country consents
// themselves: the profile is made at once and waits for the consent, which the
// learner gives to the current teen-consent, once; the owner, whose consent is
// their own statement, does not.
func TestALearnerFromTheAgeConsentsThemselves(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	w.allow(t, "US")
	ctx := w.owner(t, "uid-owner")
	teen := w.childProfile(t, ctx, w.askChild(t, ctx, "k-teen", 15, "US").GetConsentId())
	if c := teen.GetConsent(); c.GetGiver() != v1.ConsentGiver_CONSENT_GIVER_LEARNER || c.GetNeed() != v1.ConsentNeed_CONSENT_NEED_OWN {
		t.Errorf("the teen's profile has %v, want the learner's own consent needed", c)
	}
	_, err := w.client.GiveOwnConsent(ctx, &v1.GiveOwnConsentRequest{ProfileId: teen.GetProfileId()})
	refusedAs(t, err, connect.CodeFailedPrecondition, v1.Cause_CAUSE_TEXT_NOT_CURRENT)
	for range 2 {
		res, err := w.client.GiveOwnConsent(ctx, &v1.GiveOwnConsentRequest{ProfileId: teen.GetProfileId(), Text: text(legal.TeenConsent)})
		if err != nil || res.GetProfile().GetConsent().GetNeed() != v1.ConsentNeed_CONSENT_NEED_NONE {
			t.Fatalf("GiveOwnConsent = %v, %v; want no consent needed", res, err)
		}
	}
	var method string
	var version int32
	if err := w.pool.QueryRow(t.Context(), `SELECT method, text_version FROM consents WHERE profile_id = $1`,
		teen.GetProfileId()).Scan(&method, &version); err != nil || method != store.ConsentByLearner || version != text(legal.TeenConsent).GetVersion() {
		t.Errorf("the consent is %s of version %d, %v; want the learner's own to teen-consent", method, version, err)
	}

	owner := w.ownerProfile(t, ctx)
	_, err = w.client.GiveOwnConsent(ctx, &v1.GiveOwnConsentRequest{ProfileId: owner.GetProfileId(), Text: text(legal.TeenConsent)})
	refusedAs(t, err, connect.CodePermissionDenied, v1.Cause_CAUSE_ADULT_NEEDED)
	_, err = w.client.GiveOwnConsent(ctx, &v1.GiveOwnConsentRequest{ProfileId: "00000000-0000-0000-0000-000000000000"})
	refusedAs(t, err, connect.CodeNotFound, v1.Cause_CAUSE_NO_PROFILE)
}

// No parent's consent waits for a form: SendConsentForm, which the contract
// keeps, is unimplemented, whatever it sends.
func TestNoFormIsSent(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	w.allow(t, "US")
	ctx := w.owner(t, "uid-owner")
	c := w.askChild(t, ctx, "k", 9, "US")
	_, err := w.client.SendConsentForm(ctx, &v1.SendConsentFormRequest{ConsentId: c.GetConsentId(), IdempotencyKey: "k-form",
		Form: []byte("scan"), MediaType: "image/png"})
	if connect.CodeOf(err) != connect.CodeUnimplemented {
		t.Errorf("SendConsentForm = %v, want unimplemented", err)
	}
}

// With no exporter, the export is unimplemented.
func TestNoExportIsUnimplemented(t *testing.T) {
	t.Parallel()

	w := newWorldWith(t, nil)
	w.allow(t, "US")
	ctx := w.owner(t, "uid-owner")
	if _, err := w.client.ExportAccount(ctx, &v1.ExportAccountRequest{}); connect.CodeOf(err) != connect.CodeUnimplemented {
		t.Errorf("ExportAccount with no export = %v, want unimplemented", err)
	}
	if _, err := w.client.ExportProfile(ctx, &v1.ExportProfileRequest{ProfileId: w.ownerProfile(t, ctx).GetProfileId()}); connect.CodeOf(err) != connect.CodeUnimplemented {
		t.Errorf("ExportProfile with no export = %v, want unimplemented", err)
	}
}

// A consent with no profile is taken back: one that waits, the learner's own,
// leaves nothing; one confirmed, a parent's, leaves its minimal record, with its
// method. A repeat is "not found".
func TestAConsentIsTakenBack(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	w.allow(t, "US")
	ctx := w.owner(t, "uid-owner")
	waiting := w.askChild(t, ctx, "k-1", 15, "US")
	confirmed := w.askChild(t, ctx, "k-2", 9, "US")
	for _, id := range []string{waiting.GetConsentId(), confirmed.GetConsentId()} {
		if _, err := w.client.CancelChildConsent(ctx, &v1.CancelChildConsentRequest{ConsentId: id}); err != nil {
			t.Fatal(err)
		}
		_, err := w.client.CancelChildConsent(ctx, &v1.CancelChildConsentRequest{ConsentId: id})
		refusedAs(t, err, connect.CodeNotFound, v1.Cause_CAUSE_NOT_FOUND)
	}
	_, err := w.client.CancelChildConsent(ctx, &v1.CancelChildConsentRequest{ConsentId: "nope"})
	refusedAs(t, err, connect.CodeNotFound, v1.Cause_CAUSE_NOT_FOUND)
	if n := w.count(t, "consents WHERE subject = 'child'"); n != 0 {
		t.Errorf("consents = %d, want none", n)
	}
	if n := w.count(t, "child_consent_records WHERE method = 'owner_statement'"); n != 1 {
		t.Errorf("minimal records = %d, want the confirmed one's, by the owner's statement", n)
	}
}

// A learner withdraws their own consent, which deletes their profile and leaves
// its minimal record; at a profile whose consent an adult gives, it is "adult
// needed".
func TestALearnerWithdrawsTheirOwnConsent(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	w.allow(t, "US")
	ctx := w.owner(t, "uid-owner")
	teen := w.childProfile(t, ctx, w.askChild(t, ctx, "k-teen", 15, "US").GetConsentId())
	if _, err := w.client.GiveOwnConsent(ctx, &v1.GiveOwnConsentRequest{ProfileId: teen.GetProfileId(), Text: text(legal.TeenConsent)}); err != nil {
		t.Fatal(err)
	}
	owner := w.ownerProfile(t, ctx)
	_, err := w.client.WithdrawOwnConsent(ctx, &v1.WithdrawOwnConsentRequest{ProfileId: owner.GetProfileId()})
	refusedAs(t, err, connect.CodePermissionDenied, v1.Cause_CAUSE_ADULT_NEEDED)
	if _, err := w.client.WithdrawOwnConsent(ctx, &v1.WithdrawOwnConsentRequest{ProfileId: teen.GetProfileId()}); err != nil {
		t.Fatal(err)
	}
	if n := w.count(t, "profiles WHERE NOT owner"); n != 0 {
		t.Errorf("profiles = %d, want the teen's gone", n)
	}
	if n := w.count(t, "child_consent_records WHERE method = 'own_consent'"); n != 1 {
		t.Errorf("minimal records = %d, want the learner's", n)
	}
	_, err = w.client.WithdrawOwnConsent(ctx, &v1.WithdrawOwnConsentRequest{ProfileId: teen.GetProfileId()})
	refusedAs(t, err, connect.CodeNotFound, v1.Cause_CAUSE_NO_PROFILE)
}

// The age given again works out the category anew: below the country's age a
// parent's consent, which waits without the owner's mark and is given at once
// by it, from it the learner's own; the owner's profile gives its country alone.
func TestTheAgeIsGivenAgain(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	w.allow(t, "US", "CA")
	ctx := w.owner(t, "uid-owner")
	teen := w.childProfile(t, ctx, w.askChild(t, ctx, "k-teen", 15, "US").GetConsentId())
	parentText := w.texts.On(w.clock.Now()).Refs(legal.ParentConsent)[0]
	marked := func(key, profileID string, age *int32, country string, stated bool) (*v1.Profile, error) {
		res, err := w.client.RestateAge(ctx, &v1.RestateAgeRequest{ProfileId: profileID, IdempotencyKey: key, AgeYears: age,
			Country: country, ParentConsentText: parentText, ParentStated: stated})
		return res.GetProfile(), err
	}
	restate := func(key, profileID string, age *int32, country string) (*v1.Profile, error) {
		return marked(key, profileID, age, country, false)
	}
	p, err := restate("k-1", teen.GetProfileId(), ptr(int32(12)), "US")
	if err != nil || p.GetAgeCategory() != "under_13" || p.GetConsent().GetNeed() != v1.ConsentNeed_CONSENT_NEED_PARENT ||
		p.GetConsent().GetWaiting() != nil || p.GetConsent().GetMethod() != v1.ConsentMethod_CONSENT_METHOD_UNSPECIFIED {
		t.Fatalf("RestateAge to 12 = %v, %v; want a parent's consent waiting for the mark", p, err)
	}
	if again, err := restate("k-1", teen.GetProfileId(), ptr(int32(12)), "US"); err != nil || !proto.Equal(again, p) {
		t.Errorf("the repeat = %v, %v; want the same profile", again, err)
	}
	if again, err := restate("k-1b", teen.GetProfileId(), ptr(int32(12)), "US"); err != nil ||
		again.GetConsent().GetNeed() != v1.ConsentNeed_CONSENT_NEED_PARENT {
		t.Errorf("RestateAge to 12 again with no mark = %v, %v; want the parent's consent still waiting", again, err)
	}
	p, err = marked("k-1c", teen.GetProfileId(), ptr(int32(12)), "US", true)
	if err != nil || p.GetConsent().GetNeed() != v1.ConsentNeed_CONSENT_NEED_NONE ||
		p.GetConsent().GetMethod() != v1.ConsentMethod_CONSENT_METHOD_OWNER_STATEMENT {
		t.Fatalf("RestateAge to 12 with the mark = %v, %v; want the parent's consent given by the owner's statement", p, err)
	}
	var version int32
	if err := w.pool.QueryRow(t.Context(), `SELECT text_version FROM consents WHERE profile_id = $1 AND state = 'confirmed'`,
		teen.GetProfileId()).Scan(&version); err != nil || version != parentText.GetVersion() {
		t.Errorf("the consent by the mark names version %d, %v; want %d", version, err, parentText.GetVersion())
	}
	if again, err := marked("k-1d", teen.GetProfileId(), ptr(int32(11)), "US", true); err != nil ||
		again.GetConsent().GetNeed() != v1.ConsentNeed_CONSENT_NEED_NONE || w.count(t, "child_consent_records") != 0 {
		t.Errorf("RestateAge within the parent's category = %v, %v; want the consent kept, and no record of one replaced", again, err)
	}
	p, err = restate("k-2", teen.GetProfileId(), ptr(int32(16)), "US")
	if err != nil || p.GetAgeCategory() != "from_consent_to_18" || p.GetConsent().GetNeed() != v1.ConsentNeed_CONSENT_NEED_OWN {
		t.Errorf("RestateAge to 16 = %v, %v; want the learner's own consent asked", p, err)
	}
	owner := w.ownerProfile(t, ctx)
	_, err = restate("k-3", owner.GetProfileId(), ptr(int32(16)), "US")
	refusedAs(t, err, connect.CodeInvalidArgument, v1.Cause_CAUSE_UNSPECIFIED)
	if p, err := restate("k-4", owner.GetProfileId(), nil, "CA"); err != nil || p.GetCountry() != "CA" {
		t.Errorf("the owner's country = %v, %v; want CA", p, err)
	}
	_, err = restate("k-5", teen.GetProfileId(), nil, "US")
	refusedAs(t, err, connect.CodeInvalidArgument, v1.Cause_CAUSE_UNSPECIFIED)
	_, err = restate("k-6", teen.GetProfileId(), ptr(int32(16)), "MX")
	refusedAs(t, err, connect.CodeFailedPrecondition, v1.Cause_CAUSE_COUNTRY_NOT_ACCEPTED)
	for _, bad := range []*v1.RestateAgeRequest{
		{ProfileId: teen.GetProfileId(), IdempotencyKey: "k-7", AgeYears: ptr(int32(18)), Country: "US", ParentConsentText: text(legal.ParentConsent)},
		{ProfileId: teen.GetProfileId(), IdempotencyKey: "k-8", AgeYears: ptr(int32(16)), Country: "usa", ParentConsentText: text(legal.ParentConsent)},
	} {
		_, err = w.client.RestateAge(ctx, bad)
		refusedAs(t, err, connect.CodeInvalidArgument, v1.Cause_CAUSE_UNSPECIFIED)
	}
	_, err = w.client.RestateAge(ctx, &v1.RestateAgeRequest{ProfileId: teen.GetProfileId(), IdempotencyKey: "k-9",
		AgeYears: ptr(int32(16)), Country: "US"})
	refusedAs(t, err, connect.CodeFailedPrecondition, v1.Cause_CAUSE_TEXT_NOT_CURRENT)
}

// A child who reached the age of digital consent of their country keeps the
// parent's consent in force, and their profile waits for their own: the
// learner confirms it by their own consent, which takes its place, or
// withdraws it, which deletes the profile.
func TestAParentsConsentStandsUntilTheLearnerWhoReachedTheAgeGivesTheirOwn(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	w.allow(t, "US")
	ctx := w.owner(t, "uid-owner")
	parentText := w.texts.On(w.clock.Now()).Refs(legal.ParentConsent)[0]
	restate := func(key, profileID string, age int32) (*v1.Profile, error) {
		res, err := w.client.RestateAge(ctx, &v1.RestateAgeRequest{ProfileId: profileID, IdempotencyKey: key, AgeYears: ptr(age),
			Country: "US", ParentConsentText: parentText, ParentStated: true})
		return res.GetProfile(), err
	}
	awaits := func(p *v1.Profile) bool {
		return p.GetConsent().GetGiver() == v1.ConsentGiver_CONSENT_GIVER_PARENT &&
			p.GetConsent().GetNeed() == v1.ConsentNeed_CONSENT_NEED_OWN &&
			p.GetConsent().GetMethod() == v1.ConsentMethod_CONSENT_METHOD_OWNER_STATEMENT
	}
	child := w.childProfile(t, ctx, w.askChild(t, ctx, "k-child", 12, "US").GetConsentId())
	exportOwn := func(profileID string) error {
		_, err := w.client.ExportProfile(ctx, &v1.ExportProfileRequest{ProfileId: profileID, Action: v1.Action_ACTION_LEARNING})
		return err
	}
	refusedAs(t, exportOwn(child.GetProfileId()), connect.CodePermissionDenied, v1.Cause_CAUSE_ADULT_NEEDED)
	if on, err := w.client.SetWorkStorage(ctx, &v1.SetWorkStorageRequest{ProfileId: child.GetProfileId(), Action: v1.Action_ACTION_ADULT,
		Enabled: true, Text: text(legal.StorageConsent)}); err != nil ||
		on.GetProfile().GetWorkStorageGiver() != v1.ConsentGiver_CONSENT_GIVER_PARENT {
		t.Fatalf("SetWorkStorage by the parent = %v, %v; want it on, by the parent", on, err)
	}
	p, err := restate("k-1", child.GetProfileId(), 16)
	if err != nil || p.GetAgeCategory() != "from_consent_to_18" || !awaits(p) {
		t.Fatalf("RestateAge to 16 = %v, %v; want the parent's consent standing and the learner's own awaited", p, err)
	}
	if n := w.count(t, "child_consent_records"); n != 0 {
		t.Errorf("minimal records = %d, want none: the parent's consent stands", n)
	}
	// Before they decide, the learner may take their data with them.
	if err := exportOwn(child.GetProfileId()); err != nil {
		t.Errorf("the export of a learner whose own consent is awaited = %v", err)
	}
	if p, err := restate("k-2", child.GetProfileId(), 17); err != nil || !awaits(p) {
		t.Errorf("RestateAge to 17 = %v, %v; want the learner's own still awaited", p, err)
	}
	_, err = w.client.SetWorkStorage(ctx, &v1.SetWorkStorageRequest{ProfileId: child.GetProfileId(), Action: v1.Action_ACTION_ADULT,
		Enabled: true, Text: text(legal.StorageConsent)})
	refusedAs(t, err, connect.CodeFailedPrecondition, v1.Cause_CAUSE_NO_CONSENT)
	_, err = w.client.GiveOwnConsent(ctx, &v1.GiveOwnConsentRequest{ProfileId: child.GetProfileId()})
	refusedAs(t, err, connect.CodeFailedPrecondition, v1.Cause_CAUSE_TEXT_NOT_CURRENT)
	given, err := w.client.GiveOwnConsent(ctx, &v1.GiveOwnConsentRequest{ProfileId: child.GetProfileId(), Text: text(legal.TeenConsent)})
	if c := given.GetProfile().GetConsent(); err != nil || c.GetGiver() != v1.ConsentGiver_CONSENT_GIVER_LEARNER ||
		c.GetNeed() != v1.ConsentNeed_CONSENT_NEED_NONE || c.GetMethod() != v1.ConsentMethod_CONSENT_METHOD_UNSPECIFIED {
		t.Fatalf("GiveOwnConsent = %v, %v; want the learner's own consent, given", given, err)
	}
	// What the parent switched on stays theirs until the learner answers.
	if p := given.GetProfile(); !p.GetWorkStorage() || p.GetWorkStorageGiver() != v1.ConsentGiver_CONSENT_GIVER_PARENT {
		t.Errorf("the storage after the learner's consent = %v by %v, want on, by the parent", p.GetWorkStorage(), p.GetWorkStorageGiver())
	}
	if n := w.count(t, "child_consent_records WHERE method = 'owner_statement'"); n != 1 {
		t.Errorf("minimal records of the parent's consent = %d, want 1", n)
	}
	if n := w.count(t, "consents WHERE subject = 'child'"); n != 1 {
		t.Errorf("children's consents = %d, want the learner's alone", n)
	}
	if again, err := w.client.GiveOwnConsent(ctx, &v1.GiveOwnConsentRequest{ProfileId: child.GetProfileId(),
		Text: text(legal.TeenConsent)}); err != nil || !proto.Equal(again.GetProfile(), given.GetProfile()) {
		t.Errorf("the repeat = %v, %v; want the same profile", again, err)
	}

	// Back below the age, the parent's consent awaits nothing; past it again,
	// the learner withdraws it instead, and the profile goes.
	other := w.childProfile(t, ctx, w.askChild(t, ctx, "k-other", 12, "US").GetConsentId())
	if _, err := restate("k-3", other.GetProfileId(), 16); err != nil {
		t.Fatal(err)
	}
	if p, err := restate("k-4", other.GetProfileId(), 12); err != nil || p.GetConsent().GetNeed() != v1.ConsentNeed_CONSENT_NEED_NONE ||
		p.GetConsent().GetGiver() != v1.ConsentGiver_CONSENT_GIVER_PARENT {
		t.Errorf("RestateAge back to 12 = %v, %v; want the parent's consent awaiting nothing", p, err)
	}
	if _, err := restate("k-5", other.GetProfileId(), 16); err != nil {
		t.Fatal(err)
	}
	if _, err := w.client.WithdrawOwnConsent(ctx, &v1.WithdrawOwnConsentRequest{ProfileId: other.GetProfileId()}); err != nil {
		t.Fatal(err)
	}
	if n := w.count(t, "profiles WHERE NOT owner"); n != 1 {
		t.Errorf("children's profiles = %d, want the one withdrawn gone", n)
	}
	if n := w.count(t, "child_consent_records WHERE method = 'owner_statement'"); n != 2 {
		t.Errorf("minimal records of parents' consents = %d, want 2", n)
	}
}

// The age of a learner who consents themselves is asked again once their
// country raised its age above the one the category was given by.
func TestARaisedAgeAsksTheAgeAgain(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	w.allow(t, "US")
	ctx := w.owner(t, "uid-owner")
	teen := w.childProfile(t, ctx, w.askChild(t, ctx, "k-teen", 15, "US").GetConsentId())
	if _, err := w.client.GiveOwnConsent(ctx, &v1.GiveOwnConsentRequest{ProfileId: teen.GetProfileId(), Text: text(legal.TeenConsent)}); err != nil {
		t.Fatal(err)
	}
	// Austria's age is 14: a category given by 13 there is asked again.
	if _, err := w.pool.Exec(t.Context(), `UPDATE consents SET applied = 13, country = 'AT' WHERE profile_id = $1`, teen.GetProfileId()); err != nil {
		t.Fatal(err)
	}
	account, err := w.client.GetAccount(ctx, &v1.GetAccountRequest{})
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range account.GetAccount().GetProfiles() {
		if p.GetProfileId() == teen.GetProfileId() && p.GetConsent().GetNeed() != v1.ConsentNeed_CONSENT_NEED_AGE {
			t.Errorf("the teen's profile has %v, want the age needed", p.GetConsent())
		}
	}
}

// The storage of works is switched on by whoever consents for the learner — the
// adult, or a learner who consents themselves — to the current storage-consent,
// and off with its date.
func TestTheStorageOfWorks(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	w.allow(t, "US")
	ctx := w.owner(t, "uid-owner")
	owner := w.ownerProfile(t, ctx)
	set := func(profileID string, action v1.Action, on bool, ref *v1.LegalTextRef) (*v1.Profile, error) {
		res, err := w.client.SetWorkStorage(ctx, &v1.SetWorkStorageRequest{ProfileId: profileID, Action: action, Enabled: on, Text: ref})
		return res.GetProfile(), err
	}
	_, err := set(owner.GetProfileId(), v1.Action_ACTION_UNSPECIFIED, true, text(legal.StorageConsent))
	refusedAs(t, err, connect.CodeInvalidArgument, v1.Cause_CAUSE_UNSPECIFIED)
	_, err = set(owner.GetProfileId(), v1.Action_ACTION_ADULT, true, nil)
	refusedAs(t, err, connect.CodeFailedPrecondition, v1.Cause_CAUSE_TEXT_NOT_CURRENT)
	_, err = set(owner.GetProfileId(), v1.Action_ACTION_LEARNING, true, text(legal.StorageConsent))
	refusedAs(t, err, connect.CodePermissionDenied, v1.Cause_CAUSE_ADULT_NEEDED)
	for range 2 {
		p, err := set(owner.GetProfileId(), v1.Action_ACTION_ADULT, true, text(legal.StorageConsent))
		if err != nil || !p.GetWorkStorage() || p.GetWorkStorageGiver() != v1.ConsentGiver_CONSENT_GIVER_OWNER {
			t.Fatalf("SetWorkStorage on = %v, %v; want it on, by the owner", p, err)
		}
	}
	for range 2 {
		p, err := set(owner.GetProfileId(), v1.Action_ACTION_ADULT, false, nil)
		if err != nil || p.GetWorkStorage() || p.GetWorkStorageGiver() != v1.ConsentGiver_CONSENT_GIVER_UNSPECIFIED {
			t.Fatalf("SetWorkStorage off = %v, %v; want it off, by nobody", p, err)
		}
	}
	if n := w.count(t, "work_storage_consents WHERE giver = 'owner' AND off_at IS NOT NULL AND text_version IS NOT NULL"); n != 1 {
		t.Errorf("records of the storage = %d, want one, on and off", n)
	}
	teen := w.childProfile(t, ctx, w.askChild(t, ctx, "k-teen", 15, "US").GetConsentId())
	_, err = set(teen.GetProfileId(), v1.Action_ACTION_ADULT, true, text(legal.StorageConsent))
	refusedAs(t, err, connect.CodePermissionDenied, v1.Cause_CAUSE_LEARNER_DECIDES)
	_, err = set(teen.GetProfileId(), v1.Action_ACTION_LEARNING, true, text(legal.StorageConsent))
	refusedAs(t, err, connect.CodeFailedPrecondition, v1.Cause_CAUSE_NO_CONSENT)
	if _, err := w.client.GiveOwnConsent(ctx, &v1.GiveOwnConsentRequest{ProfileId: teen.GetProfileId(), Text: text(legal.TeenConsent)}); err != nil {
		t.Fatal(err)
	}
	if p, err := set(teen.GetProfileId(), v1.Action_ACTION_LEARNING, true, text(legal.StorageConsent)); err != nil || !p.GetWorkStorage() ||
		p.GetWorkStorageGiver() != v1.ConsentGiver_CONSENT_GIVER_LEARNER {
		t.Errorf("the teen's storage on = %v, %v; want it on, by the learner", p, err)
	}
	_, err = set("00000000-0000-0000-0000-000000000000", v1.Action_ACTION_ADULT, true, text(legal.StorageConsent))
	refusedAs(t, err, connect.CodeNotFound, v1.Cause_CAUSE_NO_PROFILE)
}

// A request that holds a profile's consent waits for the deletion of the
// profile, which holds the profile and then reaches the consent by the cascade,
// rather than deadlock with it or take the consent before it: the deletion goes
// through, and the request finds no profile.
func TestAConsentsWriteWaitsForTheDeletionOfItsProfile(t *testing.T) {
	t.Parallel()

	// teen is a profile whose learner consents themselves, with that consent
	// given when given is true.
	teen := func(t *testing.T, ctx context.Context, w *world, given bool) string {
		t.Helper()
		profileID := w.childProfile(t, ctx, w.askChild(t, ctx, "k-teen", 15, "US").GetConsentId()).GetProfileId()
		if given {
			if _, err := w.client.GiveOwnConsent(ctx, &v1.GiveOwnConsentRequest{ProfileId: profileID,
				Text: text(legal.TeenConsent)}); err != nil {
				t.Fatal(err)
			}
		}
		return profileID
	}
	for name, tc := range map[string]struct {
		profile func(t *testing.T, ctx context.Context, w *world) string
		write   func(ctx context.Context, w *world, profileID string) error
	}{
		"SetWorkStorage": {
			profile: func(t *testing.T, ctx context.Context, w *world) string {
				t.Helper()
				profileID := w.ownerProfile(t, ctx).GetProfileId()
				if _, err := w.client.SetWorkStorage(ctx, &v1.SetWorkStorageRequest{ProfileId: profileID,
					Action: v1.Action_ACTION_ADULT, Enabled: true, Text: text(legal.StorageConsent)}); err != nil {
					t.Fatal(err)
				}
				return profileID
			},
			write: func(ctx context.Context, w *world, profileID string) error {
				_, err := w.client.SetWorkStorage(ctx, &v1.SetWorkStorageRequest{ProfileId: profileID, Action: v1.Action_ACTION_ADULT})
				return err
			},
		},
		"RestateAge": {
			profile: func(t *testing.T, ctx context.Context, w *world) string {
				t.Helper()
				return w.ownerProfile(t, ctx).GetProfileId()
			},
			write: func(ctx context.Context, w *world, profileID string) error {
				_, err := w.client.RestateAge(ctx, &v1.RestateAgeRequest{ProfileId: profileID, IdempotencyKey: "k-restate",
					Country: "CA", ParentConsentText: text(legal.ParentConsent)})
				return err
			},
		},
		"GiveOwnConsent": {
			profile: func(t *testing.T, ctx context.Context, w *world) string { t.Helper(); return teen(t, ctx, w, false) },
			write: func(ctx context.Context, w *world, profileID string) error {
				_, err := w.client.GiveOwnConsent(ctx, &v1.GiveOwnConsentRequest{ProfileId: profileID, Text: text(legal.TeenConsent)})
				return err
			},
		},
		"WithdrawOwnConsent": {
			profile: func(t *testing.T, ctx context.Context, w *world) string { t.Helper(); return teen(t, ctx, w, true) },
			write: func(ctx context.Context, w *world, profileID string) error {
				_, err := w.client.WithdrawOwnConsent(ctx, &v1.WithdrawOwnConsentRequest{ProfileId: profileID})
				return err
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			w := newWorld(t)
			w.allow(t, "US", "CA")
			ctx := w.owner(t, "uid-owner")
			profileID := tc.profile(t, ctx, w)

			deletion, err := w.pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = deletion.Rollback(t.Context()) }()
			var pid int
			if err := deletion.QueryRow(t.Context(), `SELECT pg_backend_pid()`).Scan(&pid); err != nil {
				t.Fatal(err)
			}
			if _, err := deletion.Exec(t.Context(), `SELECT id FROM profiles WHERE id = $1 FOR UPDATE`, profileID); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() { done <- tc.write(ctx, w, profileID) }()
			for deadline := time.Now().Add(5 * time.Second); ; {
				var waiting int
				if err := w.pool.QueryRow(t.Context(), `SELECT count(*) FROM pg_stat_activity
					WHERE $1 = ANY(pg_blocking_pids(pid))`, pid).Scan(&waiting); err != nil {
					t.Fatal(err)
				}
				if waiting > 0 {
					break
				}
				select {
				case err := <-done:
					t.Fatalf("the request answered %v without waiting for the deletion", err)
				case <-time.After(10 * time.Millisecond):
				}
				if time.Now().After(deadline) {
					t.Fatal("the request never waited for the deletion")
				}
			}
			if err := store.DeleteProfileRows(t.Context(), deletion, profileID); err != nil {
				t.Fatalf("the deletion's cascade = %v, want it to go through", err)
			}
			if err := deletion.Commit(t.Context()); err != nil {
				t.Fatal(err)
			}
			refusedAs(t, <-done, connect.CodeNotFound, v1.Cause_CAUSE_NO_PROFILE)
		})
	}
}

// The export gives api.zip of a profile and of the account, by the version of
// the part, and a learner's own only at a profile whose learner consents
// themselves.
func TestTheExportIsGiven(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	w.allow(t, "US")
	ctx := w.owner(t, "uid-owner")
	owner := w.ownerProfile(t, ctx)
	names := func(part []byte) map[string]bool {
		t.Helper()
		r, err := zip.NewReader(bytes.NewReader(part), int64(len(part)))
		if err != nil {
			t.Fatal(err)
		}
		got := map[string]bool{}
		for _, f := range r.File {
			got[f.Name] = true
		}
		return got
	}
	profile, err := w.client.ExportProfile(ctx, &v1.ExportProfileRequest{ProfileId: owner.GetProfileId()})
	if err != nil || profile.GetExportFormatVersion() != "14" {
		t.Fatalf("ExportProfile = %v, %v", profile, err)
	}
	if got := names(profile.GetPart()); !got["profiles/"+owner.GetProfileId()+".json"] || got["account.json"] ||
		!got["proto/novatrail/learnermodel/v1/state.proto"] {
		t.Errorf("the export of the profile holds %v", got)
	}
	account, err := w.client.ExportAccount(ctx, &v1.ExportAccountRequest{})
	if err != nil || !names(account.GetPart())["account.json"] {
		t.Errorf("ExportAccount = %v, %v; want the account's file", account, err)
	}
	_, err = w.client.ExportProfile(ctx, &v1.ExportProfileRequest{ProfileId: owner.GetProfileId(), Action: v1.Action_ACTION_LEARNING})
	refusedAs(t, err, connect.CodePermissionDenied, v1.Cause_CAUSE_ADULT_NEEDED)
	teen := w.childProfile(t, ctx, w.askChild(t, ctx, "k-teen", 15, "US").GetConsentId())
	if _, err := w.client.ExportProfile(ctx, &v1.ExportProfileRequest{ProfileId: teen.GetProfileId(), Action: v1.Action_ACTION_LEARNING}); err != nil {
		t.Errorf("the learner's own export = %v", err)
	}
	_, err = w.client.ExportProfile(ctx, &v1.ExportProfileRequest{ProfileId: "00000000-0000-0000-0000-000000000000"})
	refusedAs(t, err, connect.CodeNotFound, v1.Cause_CAUSE_NO_PROFILE)
}

// What the requests of the consent refuse beyond their own: a request for a
// child's consent that names no parent-consent, a profile not the caller's or
// of no ID.
func TestTheRefusalsOfTheConsents(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	w.allow(t, "US")
	ctx := w.owner(t, "uid-owner")
	_, err := w.client.RequestChildConsent(ctx, &v1.RequestChildConsentRequest{IdempotencyKey: "k", AgeYears: ptr(int32(9)), Country: "US"})
	refusedAs(t, err, connect.CodeFailedPrecondition, v1.Cause_CAUSE_TEXT_NOT_CURRENT)
	other := w.ownerProfile(t, w.owner(t, "uid-other"))
	_, err = w.client.SetWorkStorage(ctx, &v1.SetWorkStorageRequest{ProfileId: other.GetProfileId(), Action: v1.Action_ACTION_ADULT, Enabled: true})
	refusedAs(t, err, connect.CodeNotFound, v1.Cause_CAUSE_NO_PROFILE)
	for _, id := range []string{"not an ID", other.GetProfileId()} {
		_, err = w.client.WithdrawOwnConsent(ctx, &v1.WithdrawOwnConsentRequest{ProfileId: id})
		refusedAs(t, err, connect.CodeNotFound, v1.Cause_CAUSE_NO_PROFILE)
	}
	_, err = w.client.ExportProfile(ctx, &v1.ExportProfileRequest{ProfileId: other.GetProfileId(), Action: v1.Action_ACTION_LEARNING})
	refusedAs(t, err, connect.CodeNotFound, v1.Cause_CAUSE_NO_PROFILE)
}
