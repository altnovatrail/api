// Package account is api's AccountService of the contract novatrail.api.v1: the
// account and its invite code, its PIN, profiles, consents and deletion. Its
// methods run after the checks of package rpc, which give them the caller
// (rpc.CallerFrom); a method it has no handler for answers unimplemented.
package account

import (
	"context"
	"errors"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/altnovatrail/module-kit/modulepackage"
	v1 "github.com/altnovatrail/spec/contracts/novatrail/api/v1"
	"github.com/altnovatrail/spec/contracts/novatrail/api/v1/apiv1connect"
	"github.com/altnovatrail/spec/types/formatv0"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/altnovatrail/api/internal/authz"
	"github.com/altnovatrail/api/internal/consentage"
	"github.com/altnovatrail/api/internal/deletion"
	"github.com/altnovatrail/api/internal/export"
	"github.com/altnovatrail/api/internal/invite"
	"github.com/altnovatrail/api/internal/legal"
	"github.com/altnovatrail/api/internal/rpc"
	"github.com/altnovatrail/api/internal/store"
)

// Service is the AccountService on the database api.
type Service struct {
	apiv1connect.UnimplementedAccountServiceHandler
	db      rpc.DB
	rights  Rights
	deleter *deletion.Deleter
	texts   *legal.Texts
	ages    *consentage.Table
	export  *export.Exporter
	ownKeys OwnKeys
	goals   Goals
	// offers and newProfile are the modules a new profile starts with.
	offers     Offers
	newProfile []formatv0.ModuleID
	// unlimitedChecks lifts the limit of the checks of a key.
	unlimitedChecks bool
	// offDeployment says api runs off a deployment, where alone a tariff of the
	// dev projects has its caps, and so its share (quota.CapsOf).
	offDeployment bool
	now           func() time.Time
}

// Rights is what writes the tuple of a profile it makes, and deletes the tuples
// of what it deletes: authz.Rights.
type Rights interface {
	WriteOwner(ctx context.Context, accountID, profileID string) error
	Can(ctx context.Context, accountID string, right authz.Right, profileID string) (bool, error)
	deletion.Rights
}

// Option is a choice of New's that a test makes.
type Option func(*Service)

// WithClock is the clock the handlers go by — the PIN's count, the family day
// of the quota —, the system's by default.
func WithClock(now func() time.Time) Option { return func(s *Service) { s.now = now } }

// WithTexts is the legal texts the requests of a consent name, those of the
// tag by default (legal.Spec): a self-hosted copy's folder.
func WithTexts(texts *legal.Texts) Option { return func(s *Service) { s.texts = texts } }

// WithExport is the exporter of the profiles and the account; with none, the
// export is refused unimplemented.
func WithExport(x *export.Exporter) Option { return func(s *Service) { s.export = x } }

// Goals sets the goal for the tutor of a profile, checked against the
// packages the image holds, and checks its end: learning.Goals.
type Goals interface {
	SetGoal(ctx context.Context, profileID string, goal *v1.Goal) (store.Profile, error)
	// EndGoal checks the end of the profile's goal, ends it when it is over and
	// says whether it did.
	EndGoal(ctx context.Context, profileID string) (bool, error)
}

// WithGoals is what sets the goals for the tutor and checks their ends; with
// none, SetGoal is refused unimplemented and GetAccount checks no end.
func WithGoals(g Goals) Option { return func(s *Service) { s.goals = g } }

// Offers says which modules the catalog gives a learner of an age category:
// packages.Set.
type Offers interface {
	OfferedFor(id formatv0.ModuleID, category formatv0.AgeCategory) (*modulepackage.Package, bool)
}

// WithNewProfileModules is the modules a new profile starts with: those of ids
// that offers gives its learner; with none, a new profile has no module
// connected.
func WithNewProfileModules(offers Offers, ids []formatv0.ModuleID) Option {
	return func(s *Service) { s.offers, s.newProfile = offers, ids }
}

// OffDeployment says api runs off a deployment, as serve does on the dev
// projects: a tariff of the dev projects alone has its caps there alone
// (quota.CapsOf).
func OffDeployment() Option { return func(s *Service) { s.offDeployment = true } }

// New is the AccountService on db, with the tuples of the profiles in rights
// and the users at signin.
func New(db rpc.DB, rights Rights, signin deletion.Signin, options ...Option) *Service {
	s := &Service{db: db, rights: rights, deleter: deletion.New(db, rights, signin), now: time.Now,
		texts: legal.Spec(), ages: consentage.Spec()}
	for _, option := range options {
		option(s)
	}
	return s
}

// GetAccount gives the account of the caller: whether its PIN is set, its
// profiles, with their open attempts and lesson runs, their goals for the
// tutor and the ends of their goals, and its consents for a child with no
// profile. It reads each goal once its end is checked, and so ends a goal that
// is over, and deletes the ends of the account's goals kept their term; a
// check that fails is noted in the request's line and leaves its goal as it
// is, given as none once its month is over, as every answer with a profile
// gives a goal.
func (s *Service) GetAccount(ctx context.Context, _ *v1.GetAccountRequest) (*v1.GetAccountResponse, error) {
	caller, _ := rpc.CallerFrom(ctx)
	view, err := store.AccountView(ctx, s.db, caller.AccountID)
	if err != nil {
		return nil, refused(ctx, err)
	}
	if err := store.DropGoalEnds(ctx, s.db, caller.AccountID, s.now()); err != nil {
		return nil, refused(ctx, err)
	}
	if s.goals != nil {
		ended := false
		for _, p := range view.Profiles {
			if p.Goal == nil {
				continue
			}
			// A check that fails leaves that goal as it is, past its month given as
			// none, and the account is answered: one profile's records do not keep
			// the owner from the account.
			e, err := s.goals.EndGoal(ctx, p.ID)
			if err != nil {
				rpc.NoteFailure(ctx, err)
			}
			ended = ended || e
		}
		if ended {
			if view, err = store.AccountView(ctx, s.db, caller.AccountID); err != nil {
				return nil, refused(ctx, err)
			}
		}
	}
	return &v1.GetAccountResponse{Account: s.account(view)}, nil
}

// CreateAccount creates the caller's account by an invite code, the owner's
// statement that they are 18 or older and the current versions of
// privacy-policy and terms-of-use, which it records: a text in force left out,
// or a version not current, is CAUSE_TEXT_NOT_CURRENT. A caller with an account
// already gets CAUSE_ALREADY_EXISTS before the statement and the code are
// looked at, so that a repeat after a lost answer gets that rather than a code
// redeemed.
func (s *Service) CreateAccount(ctx context.Context, req *v1.CreateAccountRequest) (*v1.CreateAccountResponse, error) {
	caller, _ := rpc.CallerFrom(ctx)
	if caller.AccountID != "" {
		return nil, alreadyExists(ctx)
	}
	code, ok := invite.Read(req.GetInviteCode())
	if !req.GetAdultStated() || !ok {
		return nil, s.malformed(ctx, caller.UID, req.GetAdultStated())
	}
	texts, err := s.ownersTexts(ctx, req.GetAcceptedTexts())
	if err != nil {
		return nil, err
	}
	id, err := store.CreateAccount(ctx, s.db, caller.UID, code[:], texts)
	if err != nil {
		return nil, refused(ctx, err)
	}
	return &v1.CreateAccountResponse{Account: &v1.Account{AccountId: id, AcceptedTexts: req.GetAcceptedTexts()}}, nil
}

// malformed refuses a request whose statement or code will not do. An account
// made since the checks, by a request beside this one, still comes first, as
// the store puts it before the code: a repeat is told the account is there.
func (s *Service) malformed(ctx context.Context, uid string, adultStated bool) error {
	switch found, err := store.AccountByUID(ctx, s.db, uid); {
	case err == nil && found.Deleting:
		return rpc.AccountGone(ctx)
	case err == nil:
		return alreadyExists(ctx)
	case !errors.Is(err, store.ErrNoAccount):
		return rpc.Failed(ctx, err)
	}
	if !adultStated {
		return connect.NewError(connect.CodeInvalidArgument, "adult_stated")
	}
	return codeNotAccepted(ctx)
}

// refused answers a refusal of the store by the contract's cause, and anything
// else as a failure.
func refused(ctx context.Context, err error) error {
	switch {
	case errors.Is(err, store.ErrAccountExists):
		return alreadyExists(ctx)
	case errors.Is(err, store.ErrCodeNotAccepted):
		return codeNotAccepted(ctx)
	case errors.Is(err, store.ErrAccountDeleting), errors.Is(err, store.ErrNoAccount):
		// Marked or deleted after the checks let the request through.
		return rpc.AccountGone(ctx)
	case errors.Is(err, store.ErrDeactivated):
		return rpc.Deactivated(ctx)
	}
	return rpc.Failed(ctx, err)
}

func alreadyExists(ctx context.Context) error {
	return rpc.Refuse(ctx, connect.CodeAlreadyExists, v1.Cause_CAUSE_ALREADY_EXISTS)
}

func codeNotAccepted(ctx context.Context) error {
	return rpc.Refuse(ctx, connect.CodeInvalidArgument, v1.Cause_CAUSE_CODE_NOT_ACCEPTED)
}

// account is the view in the contract's words.
func (s *Service) account(view store.View) *v1.Account {
	out := &v1.Account{AccountId: view.ID, PinSet: view.PinSet, Deactivation: deactivationOf(view.Deactivation)}
	accepted := map[string]int32{}
	for _, t := range view.Accepted {
		accepted[t.ID] = t.Version
		out.AcceptedTexts = append(out.AcceptedTexts, &v1.LegalTextRef{Id: t.ID, Version: t.Version})
	}
	for _, id := range ownersTexts {
		if current, asks := s.texts.Renewal(id, accepted[id], s.now()); asks {
			out.TextsToAccept = append(out.TextsToAccept, &v1.LegalTextRef{Id: id, Version: current})
		}
	}
	for _, p := range view.Profiles {
		out.Profiles = append(out.Profiles, s.profile(p))
	}
	for _, c := range view.ChildConsents {
		out.ChildConsents = append(out.ChildConsents, childConsent(c))
	}
	return out
}

// goalEndReasons is each reason of a goal's end of the schema in the
// contract's words.
var goalEndReasons = map[string]v1.GoalEndReason{
	store.GoalReached:     v1.GoalEndReason_GOAL_END_REASON_REACHED,
	store.GoalNothingLeft: v1.GoalEndReason_GOAL_END_REASON_NOTHING_LEFT,
	store.GoalMonthOver:   v1.GoalEndReason_GOAL_END_REASON_MONTH_OVER,
	store.GoalRemoved:     v1.GoalEndReason_GOAL_END_REASON_REMOVED,
}

func (s *Service) profile(p store.Profile) *v1.Profile {
	out := &v1.Profile{
		ProfileId:   p.ID,
		Owner:       p.Owner,
		Pseudonym:   p.Pseudonym,
		Avatar:      p.Avatar,
		AgeCategory: p.AgeCategory,
		Country:     p.Country,
		PresentationStyle: &v1.PresentationStyle{Voicing: &v1.Voicing{
			Enabled: &p.VoicingEnabled,
			Speed:   voicingSpeeds[p.VoicingSpeed],
		}},
		InterfaceLanguage: p.InterfaceLanguage,
		HintMode:          hintModes[p.HintMode],
		AnswerByTap:       p.AnswerByTap,
		Deactivation:      deactivationOf(p.Deactivation),
	}
	if g := p.Goal; g != nil && s.now().Before(g.Until) {
		out.Goal = &v1.Goal{Items: []*v1.GoalItem{{Item: &v1.GoalItem_Area{Area: g.Area}}}, SetAt: timestamppb.New(g.SetAt),
			Until: timestamppb.New(g.Until)}
	}
	for _, e := range store.LiveGoalEnds(p.GoalEnds, s.now()) {
		out.GoalEnds = append(out.GoalEnds, &v1.GoalEnd{Area: e.Area, Reason: goalEndReasons[e.Reason], EndedAt: timestamppb.New(e.EndedAt)})
	}
	if p.Grade != nil {
		grade := int32(*p.Grade)
		out.Grade = &grade
	}
	if a := p.OpenAttempt; a != nil {
		out.OpenAttempt = &v1.OpenAttemptRef{AttemptId: a.ID}
		if a.LessonRunID != nil {
			out.OpenAttempt.Segment = &v1.SegmentPlace{LessonRunId: *a.LessonRunID, Segment: int32(*a.Segment)}
		}
	}
	for _, r := range p.OpenLessonRuns {
		out.OpenLessonRuns = append(out.OpenLessonRuns, &v1.LessonRunRef{LessonRunId: r.ID, Lesson: r.LessonID,
			PackageDigest: r.PackageDigest})
	}
	now := s.now()
	if p.Consent.Giver != "" {
		out.Consent = &v1.ProfileConsent{Giver: givers[p.Consent.Giver], Need: s.need(p.Consent, now),
			Method: methodOf(p.Consent.ChildConsent)}
		s.renewal(p.Consent, now, out.Consent)
		// The works are the server's to keep, or the consent does not name them; a
		// build from before the scope reads work_storage alone.
		if p.Consent.State == store.ConsentConfirmed {
			by := p.Keeping()
			out.WorkStorage = by.Earlier || s.texts.Covers(by.Text.ID, by.Text.Version, legal.StoredWorks, now)
			if !out.WorkStorage {
				out.Consent.Closed = append(out.Consent.Closed, v1.ConsentScope_CONSENT_SCOPE_STORED_WORKS)
			}
		}
	}
	// The category of a child is refined a year after its age was given; the
	// owner's is their statement.
	out.AgeCheckDue = !p.Owner && p.AgeStatedOn != nil && !now.UTC().Before(p.AgeStatedOn.AddDate(1, 0, 0))
	return out
}

// The codes of the schema, in the contract's enums. The schema's checks hold
// every code a row may have.
var (
	voicingSpeeds = map[string]v1.VoicingSpeed{
		"normal": v1.VoicingSpeed_VOICING_SPEED_NORMAL,
		"slow":   v1.VoicingSpeed_VOICING_SPEED_SLOW,
	}
	hintModes = map[string]v1.HintMode{
		"questions_only": v1.HintMode_HINT_MODE_QUESTIONS_ONLY,
		"show_where":     v1.HintMode_HINT_MODE_SHOW_WHERE,
	}
	consentStates = map[string]v1.ConsentState{
		"waiting":   v1.ConsentState_CONSENT_STATE_WAITING,
		"confirmed": v1.ConsentState_CONSENT_STATE_CONFIRMED,
	}
)
