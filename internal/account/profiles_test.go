package account_test

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/altnovatrail/module-kit/modulepackage"
	v1 "github.com/altnovatrail/spec/contracts/novatrail/api/v1"
	"github.com/altnovatrail/spec/types/formatv0"
	"google.golang.org/protobuf/proto"

	"github.com/altnovatrail/api/internal/account"
	"github.com/altnovatrail/api/internal/authz"
	"github.com/altnovatrail/api/internal/packages/packagestest"
	"github.com/altnovatrail/api/internal/store"
)

// allow takes learners from the countries, as the operator's command does.
func (w *world) allow(t *testing.T, countries ...string) {
	t.Helper()
	for _, c := range countries {
		if _, err := w.pool.Exec(t.Context(), `INSERT INTO accepted_countries (country) VALUES ($1)`, c); err != nil {
			t.Fatal(err)
		}
	}
}

func ptr[T any](v T) *T { return &v }

func (w *world) ownerProfile(t *testing.T, ctx context.Context) *v1.Profile {
	t.Helper()
	res, err := w.client.CreateOwnerProfile(ctx, &v1.CreateOwnerProfileRequest{
		Country: "US", Settings: &v1.ProfileSettings{Pseudonym: ptr("Owl")},
	})
	if err != nil {
		t.Fatal(err)
	}
	return res.GetProfile()
}

// The owner's profile stands on the policy the account accepted: the first that
// names the works kept leaves nothing closed, one before it their storage.
func TestTheOwnersProfileIsAnAdultsWithItsConsentAndTuple(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		on     time.Time
		closed []v1.ConsentScope
	}{
		"on a policy that names the works kept": {after, nil},
		"on a policy before it":                 {before, []v1.ConsentScope{v1.ConsentScope_CONSENT_SCOPE_STORED_WORKS}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ownersProfile(t, tc.on, tc.closed)
		})
	}
}

// ownersProfile makes the owner's profile of an account made on the day, whose
// consent leaves closed.
func ownersProfile(t *testing.T, on time.Time, closed []v1.ConsentScope) {
	t.Helper()

	w := newWorld(t)
	w.clock.set(on)
	w.allow(t, "US")
	ctx := w.owner(t, "uid-owner")
	got := w.ownerProfile(t, ctx)
	off := false
	want := &v1.Profile{
		ProfileId: got.GetProfileId(), Owner: true, Pseudonym: "Owl", AgeCategory: "adult", Country: "US",
		PresentationStyle: &v1.PresentationStyle{Voicing: &v1.Voicing{Enabled: &off, Speed: v1.VoicingSpeed_VOICING_SPEED_NORMAL}},
		HintMode:          v1.HintMode_HINT_MODE_SHOW_WHERE,
		WorkStorage:       len(closed) == 0,
		Consent:           &v1.ProfileConsent{Giver: v1.ConsentGiver_CONSENT_GIVER_OWNER, Need: v1.ConsentNeed_CONSENT_NEED_NONE, Closed: closed},
	}
	if !proto.Equal(got, want) {
		t.Errorf("CreateOwnerProfile = %v\nwant %v", got, want)
	}
	var accountID, method, state, subject string
	var statedOn, adultOn string
	if err := w.pool.QueryRow(t.Context(), `SELECT p.account_id, c.method, c.state, c.subject,
			p.age_stated_on::text, a.adult_stated_at::date::text
		FROM profiles p JOIN consents c ON c.profile_id = p.id JOIN accounts a ON a.id = p.account_id
		WHERE p.id = $1`, got.GetProfileId()).Scan(&accountID, &method, &state, &subject, &statedOn, &adultOn); err != nil {
		t.Fatal(err)
	}
	if method != "owner_statement" || state != "confirmed" || subject != "adult" || statedOn != adultOn {
		t.Errorf("consent = %s %s %s, age stated on %s; want the owner's statement, confirmed, of the statement's date %s",
			method, state, subject, statedOn, adultOn)
	}
	if can, err := w.rights.Can(t.Context(), accountID, authz.CanManage, got.GetProfileId()); err != nil || !can {
		t.Errorf("can_manage = %v, %v; want the tuple written", can, err)
	}
	// The account gives it; a second owner's profile is there already, even of
	// a country no longer taken.
	account, err := w.client.GetAccount(ctx, &v1.GetAccountRequest{})
	if err != nil || len(account.GetAccount().GetProfiles()) != 1 || !proto.Equal(account.GetAccount().GetProfiles()[0], want) {
		t.Errorf("GetAccount = %v, %v; want the profile", account, err)
	}
	if _, err := w.pool.Exec(t.Context(), `DELETE FROM accepted_countries`); err != nil {
		t.Fatal(err)
	}
	_, err = w.client.CreateOwnerProfile(ctx, &v1.CreateOwnerProfileRequest{Country: "US", Settings: &v1.ProfileSettings{Pseudonym: ptr("Elk")}})
	refusedAs(t, err, connect.CodeAlreadyExists, v1.Cause_CAUSE_ALREADY_EXISTS)
}

func TestACountryNotTakenTakesNoProfile(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	w.allow(t, "US")
	ctx := w.owner(t, "uid-owner")
	for _, country := range []string{"CA", "DE"} {
		_, err := w.client.CreateOwnerProfile(ctx, &v1.CreateOwnerProfileRequest{Country: country, Settings: &v1.ProfileSettings{Pseudonym: ptr("Owl")}})
		refusedAs(t, err, connect.CodeFailedPrecondition, v1.Cause_CAUSE_COUNTRY_NOT_ACCEPTED)
	}
	for _, country := range []string{"", "us", "USA"} {
		_, err := w.client.CreateOwnerProfile(ctx, &v1.CreateOwnerProfileRequest{Country: country, Settings: &v1.ProfileSettings{Pseudonym: ptr("Owl")}})
		refusedAs(t, err, connect.CodeInvalidArgument, v1.Cause_CAUSE_UNSPECIFIED)
	}
	if n := w.count(t, "profiles"); n != 0 {
		t.Errorf("profiles = %d, want none", n)
	}
}

func (w *world) count(t *testing.T, table string) int {
	t.Helper()
	var n int
	if err := w.pool.QueryRow(t.Context(), `SELECT count(*) FROM `+table).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestATupleNotWrittenLeavesNoProfile(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	w.allow(t, "US")
	ctx := w.owner(t, "uid-owner")
	w.ownerFails.Store(true)
	_, err := w.client.CreateOwnerProfile(ctx, &v1.CreateOwnerProfileRequest{Country: "US", Settings: &v1.ProfileSettings{Pseudonym: ptr("Owl")}})
	refusedAs(t, err, connect.CodeUnavailable, v1.Cause_CAUSE_UNSPECIFIED)
	if n, c := w.count(t, "profiles"), w.count(t, "consents"); n != 0 || c != 0 {
		t.Errorf("profiles %d, consents %d; want the transaction rolled back", n, c)
	}
}

func TestTheSettingsOfAProfileAreCheckedAndPartial(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	w.allow(t, "US")
	ctx := w.owner(t, "uid-owner")
	id := w.ownerProfile(t, ctx).GetProfileId()
	update := func(s *v1.ProfileSettings) (*v1.Profile, error) {
		res, err := w.client.UpdateProfile(ctx, &v1.UpdateProfileRequest{ProfileId: id, Settings: s})
		return res.GetProfile(), err
	}
	got, err := update(&v1.ProfileSettings{
		Pseudonym: ptr("  Snowy Owl  "), Avatar: ptr("owl-2"), InterfaceLanguage: ptr("sr-Latn-RS"), Grade: ptr[int32](7),
		Voicing: &v1.Voicing{Enabled: ptr(true), Speed: v1.VoicingSpeed_VOICING_SPEED_SLOW},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got.GetPseudonym() != "Snowy Owl" || got.GetAvatar() != "owl-2" || got.GetInterfaceLanguage() != "sr-Latn-RS" ||
		got.GetGrade() != 7 ||
		!got.GetPresentationStyle().GetVoicing().GetEnabled() || got.GetPresentationStyle().GetVoicing().GetSpeed() != v1.VoicingSpeed_VOICING_SPEED_SLOW {
		t.Fatalf("UpdateProfile = %v, want every field set", got)
	}
	// What is not sent stays; empty and 0 clear.
	got, err = update(&v1.ProfileSettings{Avatar: ptr(""), InterfaceLanguage: ptr(""), Grade: ptr[int32](0)})
	if err != nil || got.GetPseudonym() != "Snowy Owl" || got.GetAvatar() != "" || got.InterfaceLanguage != nil ||
		got.Grade != nil {
		t.Errorf("UpdateProfile clearing = %v, %v; want the three cleared and the rest kept", got, err)
	}
	if got, err := update(nil); err != nil || got.GetPseudonym() != "Snowy Owl" {
		t.Errorf("UpdateProfile of nothing = %v, %v; want the profile as it is", got, err)
	}
	// The mode and "ask before showing", which no screen has, are ignored, of
	// any value, and the profile gives neither.
	for _, s := range []*v1.ProfileSettings{{DefaultMode: v1.Mode_MODE_SELF}, {DefaultMode: v1.Mode(9)}, {AskBeforeShowing: ptr(true)}} {
		if got, err := update(s); err != nil || got.GetDefaultMode() != v1.Mode_MODE_UNSPECIFIED || got.GetAskBeforeShowing() {
			t.Errorf("UpdateProfile of %v = %v, %v; want it ignored", s, got, err)
		}
	}
	// A language the library does not know is still a well-formed tag.
	if got, err := update(&v1.ProfileSettings{InterfaceLanguage: ptr("qaa-x-private")}); err != nil || got.GetInterfaceLanguage() != "qaa-x-private" {
		t.Errorf("a well-formed unknown tag = %v, %v; want it kept", got, err)
	}
	for name, s := range map[string]*v1.ProfileSettings{
		"an empty pseudonym":    {Pseudonym: ptr("   ")},
		"a long pseudonym":      {Pseudonym: ptr(strings.Repeat("ё", 31))},
		"a long avatar":         {Avatar: ptr(strings.Repeat("a", 65))},
		"an avatar not ASCII":   {Avatar: ptr("сова")},
		"a tag of no form":      {InterfaceLanguage: ptr("en_US!")},
		"an underscore":         {InterfaceLanguage: ptr("en_US")},
		"a tag too long":        {InterfaceLanguage: ptr("en-x-" + strings.Repeat("abcdefgh-", 7) + "a")},
		"a NUL in a pseudonym":  {Pseudonym: ptr("Owl\x00")},
		"a line in a pseudonym": {Pseudonym: ptr("Snowy\nOwl")},
		"grade 13":              {Grade: ptr[int32](13)},
		"grade -1":              {Grade: ptr[int32](-1)},
		"a speed unknown":       {Voicing: &v1.Voicing{Speed: v1.VoicingSpeed(9)}},
	} {
		_, err := update(s)
		if connect.CodeOf(err) != connect.CodeInvalidArgument {
			t.Errorf("%s: %v, want invalid_argument", name, err)
		}
	}
	if got, err := update(&v1.ProfileSettings{Pseudonym: ptr(strings.Repeat("ё", 30))}); err != nil || got.GetPseudonym() != strings.Repeat("ё", 30) {
		t.Errorf("a pseudonym of 30 code points = %v, %v; want it kept", got, err)
	}
}

func TestTheVoicingAloneIsSetFromATask(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	w.allow(t, "US")
	ctx := w.owner(t, "uid-owner")
	before := w.ownerProfile(t, ctx)
	res, err := w.client.SetVoicing(ctx, &v1.SetVoicingRequest{ProfileId: before.GetProfileId(),
		Voicing: &v1.Voicing{Enabled: ptr(true)}})
	if err != nil {
		t.Fatal(err)
	}
	want := proto.Clone(before).(*v1.Profile)
	want.PresentationStyle.Voicing.Enabled = ptr(true)
	if !proto.Equal(res.GetProfile(), want) {
		t.Errorf("SetVoicing = %v\nwant %v", res.GetProfile(), want)
	}
}

// An answer by a tap alone is off on a new profile; an adult turns it on on the
// profile's page, an owner's and a child's, and a change that does not name it
// leaves it.
func TestAnAdultSetsTheAnswerByATap(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	w.allow(t, "US")
	ctx := w.owner(t, "uid-owner")
	owner := w.ownerProfile(t, ctx)
	for _, profile := range []string{owner.GetProfileId(), w.childOf(t, ctx, "key-tap", 8)} {
		for _, step := range []struct {
			settings *v1.ProfileSettings
			want     bool
		}{
			{&v1.ProfileSettings{Avatar: ptr("fox")}, false},
			{&v1.ProfileSettings{AnswerByTap: ptr(true)}, true},
			{&v1.ProfileSettings{Avatar: ptr("owl")}, true},
			{&v1.ProfileSettings{AnswerByTap: ptr(false)}, false},
		} {
			got, err := w.client.UpdateProfile(ctx, &v1.UpdateProfileRequest{ProfileId: profile, Settings: step.settings})
			if err != nil || got.GetProfile().GetAnswerByTap() != step.want {
				t.Errorf("UpdateProfile of %v = %v, %v; want the answer by a tap %v", step.settings, got, err, step.want)
			}
		}
	}
}

func TestTheHintModeAloneIsSetFromTheMenu(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	w.allow(t, "US")
	ctx := w.owner(t, "uid-owner")
	before := w.ownerProfile(t, ctx)
	res, err := w.client.SetHintMode(ctx, &v1.SetHintModeRequest{ProfileId: before.GetProfileId(),
		HintMode: v1.HintMode_HINT_MODE_QUESTIONS_ONLY})
	if err != nil {
		t.Fatal(err)
	}
	want := proto.Clone(before).(*v1.Profile)
	want.HintMode = v1.HintMode_HINT_MODE_QUESTIONS_ONLY
	if !proto.Equal(res.GetProfile(), want) {
		t.Errorf("SetHintMode = %v\nwant %v", res.GetProfile(), want)
	}
	// UpdateProfile leaves a mode not named as it is, and sets one named.
	got, err := w.client.UpdateProfile(ctx, &v1.UpdateProfileRequest{ProfileId: before.GetProfileId(),
		Settings: &v1.ProfileSettings{Avatar: ptr("fox")}})
	if err != nil || got.GetProfile().GetHintMode() != v1.HintMode_HINT_MODE_QUESTIONS_ONLY {
		t.Errorf("UpdateProfile without a mode = %v, %v; want questions only kept", got, err)
	}
	got, err = w.client.UpdateProfile(ctx, &v1.UpdateProfileRequest{ProfileId: before.GetProfileId(),
		Settings: &v1.ProfileSettings{HintMode: v1.HintMode_HINT_MODE_SHOW_WHERE}})
	if err != nil || got.GetProfile().GetHintMode() != v1.HintMode_HINT_MODE_SHOW_WHERE {
		t.Errorf("UpdateProfile to show where = %v, %v", got, err)
	}
	_, err = w.client.SetHintMode(ctx, &v1.SetHintModeRequest{ProfileId: before.GetProfileId()})
	if connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Errorf("SetHintMode of no mode = %v; want invalid_argument", err)
	}
	_, err = w.client.UpdateProfile(ctx, &v1.UpdateProfileRequest{ProfileId: before.GetProfileId(),
		Settings: &v1.ProfileSettings{HintMode: v1.HintMode(9)}})
	if connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Errorf("UpdateProfile of an unknown mode = %v; want invalid_argument", err)
	}
	// A child's mode is an adult's, on the profile's page.
	child := w.childOf(t, ctx, "key-hints", 10)
	_, err = w.client.SetHintMode(ctx, &v1.SetHintModeRequest{ProfileId: child, HintMode: v1.HintMode_HINT_MODE_QUESTIONS_ONLY})
	if connect.CodeOf(err) != connect.CodePermissionDenied {
		t.Errorf("SetHintMode of a child's profile = %v; want permission_denied", err)
	}
	got, err = w.client.UpdateProfile(ctx, &v1.UpdateProfileRequest{ProfileId: child,
		Settings: &v1.ProfileSettings{HintMode: v1.HintMode_HINT_MODE_QUESTIONS_ONLY}})
	if err != nil || got.GetProfile().GetHintMode() != v1.HintMode_HINT_MODE_QUESTIONS_ONLY {
		t.Errorf("UpdateProfile of a child's mode = %v, %v", got, err)
	}
}

func TestAProfileThatIsNotThereIsNone(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	w.allow(t, "US")
	ctx := w.owner(t, "uid-owner")
	id := w.ownerProfile(t, ctx).GetProfileId()
	// A tuple whose profile is gone — dangling — gives nothing.
	if _, err := w.pool.Exec(t.Context(), `DELETE FROM profiles`); err != nil {
		t.Fatal(err)
	}
	_, err := w.client.UpdateProfile(ctx, &v1.UpdateProfileRequest{ProfileId: id})
	refusedAs(t, err, connect.CodeNotFound, v1.Cause_CAUSE_NO_PROFILE)
	_, err = w.client.SetVoicing(ctx, &v1.SetVoicingRequest{ProfileId: id})
	refusedAs(t, err, connect.CodeNotFound, v1.Cause_CAUSE_NO_PROFILE)
}

func TestNoPseudonymIsInTheLog(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	w.allow(t, "US")
	ctx := w.owner(t, "uid-owner")
	id := w.ownerProfile(t, ctx).GetProfileId()
	if _, err := w.client.UpdateProfile(ctx, &v1.UpdateProfileRequest{ProfileId: id, Settings: &v1.ProfileSettings{Pseudonym: ptr("Quokka")}}); err != nil {
		t.Fatal(err)
	}
	if log := w.log.String(); strings.Contains(log, "Owl") || strings.Contains(log, "Quokka") || strings.Contains(log, id) ||
		!strings.Contains(log, "UpdateProfile") {
		t.Errorf("the log %s holds a pseudonym or the profile's ID, or no line of the requests", log)
	}
}

// A new profile starts with the modules the deployment names, those that suit
// its learner, connected as it is made, in the order of their IDs; its learner
// may disconnect each, and a refused repeat connects none again.
func TestANewProfileStartsWithTheModulesNamed(t *testing.T) {
	t.Parallel()

	set := packagestest.Set(t,
		packagestest.Entry{Pkg: packagestest.OwnEdited(t, "posts", "1.0.0", packagestest.As("example/all", "[under_13, from_13_to_consent, from_consent_to_18, adult]")), Release: "v0.1.0"},
		packagestest.Entry{Pkg: packagestest.OwnEdited(t, "posts", "1.0.0", packagestest.As("example/grown", "[adult]")), Release: "v0.1.0"},
		packagestest.Entry{Pkg: packagestest.OwnEdited(t, "posts", "1.0.0", packagestest.As("example/unnamed", "[under_13, adult]")), Release: "v0.1.0"})
	w := newWorldWith(t, []account.Option{account.WithExport(exporter(t)),
		account.WithNewProfileModules(set, []formatv0.ModuleID{"example/grown", "example/all"})})
	w.allow(t, "US")
	ctx := w.owner(t, "uid-owner")
	connected := func(profileID string) []string {
		t.Helper()
		rows, err := store.ConnectedModules(t.Context(), w.pool, profileID)
		if err != nil {
			t.Fatal(err)
		}
		var ids []string
		for _, row := range rows {
			ids = append(ids, row.ModuleID)
		}
		return ids
	}

	owner := w.ownerProfile(t, ctx).GetProfileId()
	if got := connected(owner); !slices.Equal(got, []string{"example/all", "example/grown"}) {
		t.Errorf("the owner's profile starts with %q, want both modules named", got)
	}
	for name, age := range map[string]int32{"a child": 8, "a teenager": 15} {
		consent, err := w.askConsent(t, ctx, "key-"+name, age, "US")
		if err != nil {
			t.Fatal(err)
		}
		res, err := w.client.CreateChildProfile(ctx, &v1.CreateChildProfileRequest{ConsentId: consent.GetConsentId(),
			Settings: &v1.ProfileSettings{Pseudonym: ptr("Fox")}})
		if err != nil {
			t.Fatal(err)
		}
		if got := connected(res.GetProfile().GetProfileId()); !slices.Equal(got, []string{"example/all"}) {
			t.Errorf("the profile of %s starts with %q, want the module that suits them alone", name, got)
		}
	}

	if err := store.DisconnectModule(t.Context(), w.pool, owner, "example/all"); err != nil {
		t.Fatal(err)
	}
	_, err := w.client.CreateOwnerProfile(ctx, &v1.CreateOwnerProfileRequest{Country: "US", Settings: &v1.ProfileSettings{Pseudonym: ptr("Elk")}})
	refusedAs(t, err, connect.CodeAlreadyExists, v1.Cause_CAUSE_ALREADY_EXISTS)
	if got := connected(owner); !slices.Equal(got, []string{"example/grown"}) {
		t.Errorf("after a module is disconnected the profile has %q, want example/grown alone", got)
	}
}

// everyModule offers each module it is asked for.
type everyModule struct{}

func (everyModule) OfferedFor(formatv0.ModuleID, formatv0.AgeCategory) (*modulepackage.Package, bool) {
	return nil, true
}

// A profile and the modules it starts with are made together: where one does not
// connect, here for an ID longer than the table takes, there is no profile left.
func TestANewProfileIsNotMadeWithoutItsModules(t *testing.T) {
	t.Parallel()

	w := newWorldWith(t, []account.Option{account.WithExport(exporter(t)),
		account.WithNewProfileModules(everyModule{}, []formatv0.ModuleID{"example/all", formatv0.ModuleID(strings.Repeat("m", 129))})})
	w.allow(t, "US")
	ctx := w.owner(t, "uid-owner")
	if _, err := w.client.CreateOwnerProfile(ctx, &v1.CreateOwnerProfileRequest{Country: "US",
		Settings: &v1.ProfileSettings{Pseudonym: ptr("Owl")}}); err == nil {
		t.Fatal("a profile was made with a module that does not connect")
	}
	for _, table := range []string{"profiles", "connected_modules"} {
		var rows int
		if err := w.pool.QueryRow(t.Context(), "SELECT count(*) FROM "+table).Scan(&rows); err != nil {
			t.Fatal(err)
		}
		if rows != 0 {
			t.Errorf("%s has %d rows after the refusal, want none", table, rows)
		}
	}
}
