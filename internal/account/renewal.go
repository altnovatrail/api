package account

import (
	"context"
	"time"

	"connectrpc.com/connect/v2"
	v1 "github.com/altnovatrail/spec/contracts/novatrail/api/v1"
	"github.com/jackc/pgx/v5"

	"github.com/altnovatrail/api/internal/legal"
	"github.com/altnovatrail/api/internal/rpc"
	"github.com/altnovatrail/api/internal/store"
)

// ownersTexts is the texts the owner accepts with the account, in the order of
// their IDs.
var ownersTexts = []string{legal.PrivacyPolicy, legal.TermsOfUse}

// ownersTexts reads refs as the current versions of the texts the owner
// accepts: a text in force left out, another text, or a version not current is
// CAUSE_TEXT_NOT_CURRENT.
func (s *Service) ownersTexts(ctx context.Context, refs []*v1.LegalTextRef) ([]store.TextRef, error) {
	if !s.texts.On(s.now()).Names(refs, ownersTexts...) {
		return nil, textNotCurrent(ctx)
	}
	var texts []store.TextRef
	for _, ref := range refs {
		texts = append(texts, store.TextRef{ID: ref.GetId(), Version: ref.GetVersion()})
	}
	return texts, nil
}

// scopes is what app shows closed where the consent does not name it, in the
// contract's words and order. The stored works are beside them, since a consent
// asked on its own may cover them, and so may the owner's; the language of a
// task is not among them: api alone leaves it unkept.
var scopes = []struct {
	of legal.Scope
	is v1.ConsentScope
}{
	{legal.PagePhotos, v1.ConsentScope_CONSENT_SCOPE_PAGE_PHOTOS},
	{legal.OwnQuestions, v1.ConsentScope_CONSENT_SCOPE_OWN_QUESTIONS},
}

// renewal writes into out what the consent c, on a text of its own, says of its
// version at now: the version it was given to, what that does not name, whether
// a later one asks it anew, and whether the parent refused.
func (s *Service) renewal(c store.Consent, now time.Time, out *v1.ProfileConsent) {
	id := c.TextID()
	if id == "" || c.State != store.ConsentConfirmed {
		return
	}
	if c.TextVersion > 0 {
		out.Text = &v1.LegalTextRef{Id: id, Version: c.TextVersion}
	}
	for _, scope := range scopes {
		if !s.texts.Covers(id, c.TextVersion, scope.of, now) {
			out.Closed = append(out.Closed, scope.is)
		}
	}
	_, out.RenewalDue = s.asked(c, now)
	out.RenewalRefused = out.RenewalDue && c.Refused
}

// asked is the current version of the text of the consent c, and whether the
// consent, given, is asked anew for it: one that waits for the learner's own in
// its place is asked nothing.
func (s *Service) asked(c store.Consent, now time.Time) (int32, bool) {
	if c.State != store.ConsentConfirmed || c.TextID() == "" || c.AwaitsOwn() {
		return 0, false
	}
	return s.texts.Renewal(c.TextID(), c.TextVersion, now)
}

// AcceptTexts records the current versions of privacy-policy and terms-of-use
// that the owner accepts anew, beside those accepted before, and gives the
// account. A version accepted already keeps its time, so a repeat changes
// nothing.
func (s *Service) AcceptTexts(ctx context.Context, req *v1.AcceptTextsRequest) (*v1.AcceptTextsResponse, error) {
	texts, err := s.ownersTexts(ctx, req.GetAcceptedTexts())
	if err != nil {
		return nil, err
	}
	caller, _ := rpc.CallerFrom(ctx)
	err = store.WriteUnderAccount(ctx, s.db, caller.AccountID, func(tx pgx.Tx) error {
		return store.AcceptTexts(ctx, tx, caller.AccountID, texts, s.now())
	})
	if err != nil {
		return nil, refused(ctx, err)
	}
	view, err := store.AccountView(ctx, s.db, caller.AccountID)
	if err != nil {
		return nil, refused(ctx, err)
	}
	return &v1.AcceptTextsResponse{Account: s.account(view)}, nil
}

// RenewChildConsent records the answer to a parent's consent asked anew, by
// can_manage, which the checks held. A yes puts a consent of its own to the
// current version of parent-consent in the place of the one before, which stays
// among the profile's answers, and returns a profile that a no deactivated. A no
// is recorded with the version refused and deactivates the profile, whose data
// stay 12 months. An answer that stands already is the answer; a no once the
// consent to the current version is given is CAUSE_ALREADY_EXISTS.
func (s *Service) RenewChildConsent(ctx context.Context, req *v1.RenewChildConsentRequest) (*v1.RenewChildConsentResponse, error) {
	yes := req.GetAnswer() == v1.RenewalAnswer_RENEWAL_ANSWER_CONSENTED
	if !yes && req.GetAnswer() != v1.RenewalAnswer_RENEWAL_ANSWER_REFUSED {
		return nil, rpc.Malformed("answer")
	}
	at := s.now().UTC().Truncate(time.Microsecond)
	p, err := s.onChildsProfile(ctx, req.GetProfileId(), func(tx pgx.Tx, accountID string) error {
		c, err := s.consentOf(ctx, tx, accountID, req.GetProfileId())
		switch {
		case err != nil:
			return err
		case c.Giver == store.GiverOwner:
			return store.ErrOwnersProfile
		case c.Giver == store.GiverLearner || c.AwaitsOwn():
			return rpc.Refuse(ctx, connect.CodePermissionDenied, v1.Cause_CAUSE_LEARNER_DECIDES)
		case !s.texts.On(at).NamesOne(req.GetText(), legal.ParentConsent):
			return textNotCurrent(ctx)
		}
		current, due := s.asked(c, at)
		switch {
		case !due && !yes:
			return alreadyExists(ctx)
		case !due:
			return nil
		case !yes && c.Refused:
			return store.DeactivateProfile(ctx, tx, accountID, c.ProfileID, at)
		case !yes:
			if err := store.RefuseConsent(ctx, tx, c, current); err != nil {
				return err
			}
			return store.DeactivateProfile(ctx, tx, accountID, c.ProfileID, at)
		}
		if err := s.marked(ctx, true, req.GetText()); err != nil {
			return err
		}
		if err := store.RenewConsent(ctx, tx, c, current); err != nil || !c.Refused {
			return err
		}
		return store.ReactivateProfile(ctx, tx, accountID, c.ProfileID)
	})
	if err != nil {
		return nil, err
	}
	return &v1.RenewChildConsentResponse{Profile: s.profile(p)}, nil
}
