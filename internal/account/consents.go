package account

import (
	"context"
	"errors"
	"time"

	"connectrpc.com/connect/v2"
	v1 "github.com/altnovatrail/spec/contracts/novatrail/api/v1"
	"github.com/altnovatrail/spec/contracts/novatrail/api/v1/apiv1connect"
	"github.com/jackc/pgx/v5"

	"github.com/altnovatrail/api/internal/authz"
	"github.com/altnovatrail/api/internal/consentage"
	"github.com/altnovatrail/api/internal/legal"
	"github.com/altnovatrail/api/internal/rpc"
	"github.com/altnovatrail/api/internal/store"
)

// youngestAge and oldestAge bound the age in years of a child: from 0 to 17.
const (
	youngestAge = 0
	oldestAge   = 17
)

// childrenMax is how many children an account may have, by the contract: its
// children's profiles and its consents for a child with no profile together.
const childrenMax = 3

// markedFrom is the first version of parent-consent written for the owner's
// mark, the first with no form: a version before it asks for a signed form,
// and a consent recorded under it by the mark would stand on terms never met.
// A self-hosted copy numbers its texts by the same rule.
const markedFrom = 2

// RequestChildConsent records a consent for a child, with the category worked
// out of the age and the country by the table of the age of digital consent;
// the age in years lives in this request's memory alone. Below the age of the
// country the consent is a parent's, given at once by the owner's mark under a
// version of parent-consent written for it; from it, the learner's own, which
// waits. The request names the current version of parent-consent whoever gives
// it, on the day of its time in UTC. A repeat under its key is the same
// consent, at the limit and past the day of a new version too, since the limit
// and the texts are checked after the key.
func (s *Service) RequestChildConsent(ctx context.Context, req *v1.RequestChildConsentRequest) (*v1.RequestChildConsentResponse, error) {
	if req.AgeYears == nil || req.GetAgeYears() < youngestAge || req.GetAgeYears() > oldestAge {
		return nil, rpc.Malformed("age_years")
	}
	if !s.ages.Country(req.GetCountry()) {
		return nil, rpc.Malformed("country")
	}
	return keyedOnce(ctx, s, apiv1connect.AccountServiceRequestChildConsentProcedure, req,
		func(tx pgx.Tx, accountID string, now time.Time) (*v1.RequestChildConsentResponse, error) {
			if !s.texts.On(now).NamesOne(req.GetParentConsentText(), legal.ParentConsent) {
				return nil, textNotCurrent(ctx)
			}
			if err := accepted(ctx, tx, req.GetCountry()); err != nil {
				return nil, err
			}
			category, applied := s.ages.Category(int(req.GetAgeYears()), req.GetCountry(), now)
			c := store.NewConsent{AgeCategory: category, Country: req.GetCountry(), Applied: applied, Giver: store.GiverLearner}
			if consentage.ParentConsents(category) {
				if err := s.marked(ctx, req.GetParentStated(), req.GetParentConsentText()); err != nil {
					return nil, err
				}
				c.Giver, c.TextVersion = store.GiverParent, textVersion(req.GetParentConsentText())
			}
			children, err := store.Children(ctx, tx, accountID)
			if err != nil {
				return nil, err
			}
			if children >= childrenMax {
				return nil, rpc.Refuse(ctx, connect.CodeResourceExhausted, v1.Cause_CAUSE_TOO_MANY_CONSENTS)
			}
			made, err := store.AskChildConsent(ctx, tx, accountID, c)
			if err != nil {
				return nil, err
			}
			return &v1.RequestChildConsentResponse{Consent: childConsent(made)}, nil
		})
}

// marked checks a parent's consent given by the owner's mark: the mark is there,
// or the request is malformed; and the version of parent-consent it is given
// under, the current one, is written for it, or the text is not current for it.
func (s *Service) marked(ctx context.Context, stated bool, text *v1.LegalTextRef) error {
	switch {
	case !stated:
		return rpc.Malformed("parent_stated")
	case text.GetVersion() < markedFrom:
		return textNotCurrent(ctx)
	}
	return nil
}

func textVersion(ref *v1.LegalTextRef) *int32 {
	if ref == nil {
		return nil
	}
	v := ref.GetVersion()
	return &v
}

// CreateChildProfile creates a child's profile by its consent, of its category
// and country, and its tuple before the COMMIT: a parent's consent once it is
// confirmed; the learner's own at once, and the profile waits for it. A consent
// with its profile already is CAUSE_ALREADY_EXISTS before its state is looked
// at, so that a repeat is told the profile is there.
func (s *Service) CreateChildProfile(ctx context.Context, req *v1.CreateChildProfileRequest) (*v1.CreateChildProfileResponse, error) {
	consentID := req.GetConsentId()
	if !store.CanonicalID(consentID) {
		return nil, notFound(ctx)
	}
	caller, _ := rpc.CallerFrom(ctx)
	var p store.Profile
	err := store.WriteUnderAccount(ctx, s.db, caller.AccountID, func(tx pgx.Tx) error {
		c, err := store.ConsentFor(ctx, tx, caller.AccountID, consentID)
		switch {
		case err != nil:
			return err
		case c.ProfileID != "":
			return store.ErrProfileExists
		case c.State != store.ConsentConfirmed && c.Giver != store.GiverLearner:
			return rpc.Refuse(ctx, connect.CodeFailedPrecondition, v1.Cause_CAUSE_NO_CONSENT)
		}
		p = newProfile(c.AgeCategory, c.Country)
		if err := apply(&p, req.GetSettings(), true); err != nil {
			return err
		}
		if p, err = store.CreateChildProfile(ctx, tx, caller.AccountID, c, p); err != nil {
			return err
		}
		if p, err = store.ProfileWithConsent(ctx, tx, caller.AccountID, p.ID); err != nil {
			return err
		}
		return s.rights.WriteOwner(ctx, caller.AccountID, p.ID)
	})
	if err != nil {
		return nil, refusedProfile(ctx, err)
	}
	return &v1.CreateChildProfileResponse{Profile: s.profile(p)}, nil
}

// CancelChildConsent takes back a consent for a child that has no profile: one
// that waits is erased, one confirmed leaves its minimal record for its term,
// and either frees its place among the children. A consent not there is
// CAUSE_NOT_FOUND, which is the answer to a repeat too.
func (s *Service) CancelChildConsent(ctx context.Context, req *v1.CancelChildConsentRequest) (*v1.CancelChildConsentResponse, error) {
	if !store.CanonicalID(req.GetConsentId()) {
		return nil, notFound(ctx)
	}
	caller, _ := rpc.CallerFrom(ctx)
	err := store.WriteUnderAccount(ctx, s.db, caller.AccountID, func(tx pgx.Tx) error {
		cancelled, err := store.CancelChildConsent(ctx, tx, caller.AccountID, req.GetConsentId())
		if err == nil && !cancelled {
			return store.ErrNoConsent
		}
		return err
	})
	if err != nil {
		return nil, refusedProfile(ctx, err)
	}
	return &v1.CancelChildConsentResponse{}, nil
}

// GiveOwnConsent gives the learner's own consent at their profile, to the
// current version of teen-consent, and at a profile whose parent's consent
// awaits it, in that consent's place: a profile below the age of digital
// consent, whose consent an adult gives, is CAUSE_ADULT_NEEDED. A consent given
// already is the answer, as a repeat's, unless a later version of the text asks
// it anew: it is then given to the current one, in the place of the one before.
func (s *Service) GiveOwnConsent(ctx context.Context, req *v1.GiveOwnConsentRequest) (*v1.GiveOwnConsentResponse, error) {
	caller, _ := rpc.CallerFrom(ctx)
	var p store.Profile
	err := store.WriteUnderAccount(ctx, s.db, caller.AccountID, func(tx pgx.Tx) error {
		c, err := s.consentOf(ctx, tx, caller.AccountID, req.GetProfileId())
		if err != nil {
			return err
		}
		asked := c.Giver == store.GiverLearner && c.State == store.ConsentWaiting || c.AwaitsOwn()
		current, anew := s.asked(c, s.now())
		// A repeat of the consent given to the version before is that consent.
		anew = anew && c.Giver == store.GiverLearner && req.GetText().GetVersion() != c.TextVersion
		switch {
		case c.Giver != store.GiverLearner && !c.AwaitsOwn():
			return adultNeeded(ctx)
		case (asked || anew) && !s.texts.On(s.now()).NamesOne(req.GetText(), legal.TeenConsent):
			return textNotCurrent(ctx)
		case asked:
			if _, err := store.GiveOwnConsent(ctx, tx, c, textVersion(req.GetText())); err != nil {
				return err
			}
		case anew:
			if err := store.RenewConsent(ctx, tx, c, current); err != nil {
				return err
			}
		}
		p, err = store.ProfileWithConsent(ctx, tx, caller.AccountID, c.ProfileID)
		return err
	})
	if err != nil {
		return nil, refusedProfile(ctx, err)
	}
	return &v1.GiveOwnConsentResponse{Profile: s.profile(p)}, nil
}

// WithdrawOwnConsent withdraws the learner's own consent — given, or asked of a
// learner who reached the age while a parent's stood — and deletes their
// profile and all of it, as DeleteProfile does, leaving the consent's minimal
// record and the problem reports. A consent an adult gives is
// CAUSE_ADULT_NEEDED; a profile gone, a repeat's, CAUSE_NO_PROFILE.
func (s *Service) WithdrawOwnConsent(ctx context.Context, req *v1.WithdrawOwnConsentRequest) (*v1.WithdrawOwnConsentResponse, error) {
	caller, _ := rpc.CallerFrom(ctx)
	err := store.WriteUnderAccount(ctx, s.db, caller.AccountID, func(tx pgx.Tx) error {
		c, err := s.consentOf(ctx, tx, caller.AccountID, req.GetProfileId())
		if err == nil && c.Giver != store.GiverLearner && !c.AwaitsOwn() {
			return adultNeeded(ctx)
		}
		return err
	})
	if err != nil {
		return nil, refusedProfile(ctx, err)
	}
	if err := deleted(ctx, s.deleter.Profile(ctx, caller.AccountID, req.GetProfileId())); err != nil {
		return nil, err
	}
	return &v1.WithdrawOwnConsentResponse{}, nil
}

// RestateAge gives the age of a profile again — after CAUSE_AGE_NEEDED, at the
// yearly check, or with a new country — and works out its category anew by the
// table, keeping the age nowhere. A category whose consent another gives leaves
// the profile waiting for it: the learner's own, or a parent's, which the
// owner's mark in the request gives at once; the consent before is kept as its
// minimal record. A parent's consent given stays in force for a learner who
// reached the age, and the profile awaits their own. The owner's profile gives
// its country alone. A repeat under its key is the same profile; the
// fingerprint is slow, as the request carries the age.
func (s *Service) RestateAge(ctx context.Context, req *v1.RestateAgeRequest) (*v1.RestateAgeResponse, error) {
	if req.AgeYears != nil && (req.GetAgeYears() < youngestAge || req.GetAgeYears() > oldestAge) {
		return nil, rpc.Malformed("age_years")
	}
	if !s.ages.Country(req.GetCountry()) {
		return nil, rpc.Malformed("country")
	}
	return keyedOnce(ctx, s, apiv1connect.AccountServiceRestateAgeProcedure, req,
		func(tx pgx.Tx, accountID string, now time.Time) (*v1.RestateAgeResponse, error) {
			if !s.texts.On(now).NamesOne(req.GetParentConsentText(), legal.ParentConsent) {
				return nil, textNotCurrent(ctx)
			}
			c, err := s.consentOf(ctx, tx, accountID, req.GetProfileId())
			if err != nil {
				return nil, err
			}
			if err := accepted(ctx, tx, req.GetCountry()); err != nil {
				return nil, err
			}
			r := store.Restated{AgeCategory: consentage.Adult, Country: req.GetCountry()}
			switch {
			case c.Giver == store.GiverOwner && req.AgeYears != nil:
				return nil, rpc.Malformed("age_years")
			case c.Giver == store.GiverOwner:
			case req.AgeYears == nil:
				return nil, rpc.Malformed("age_years")
			default:
				r.AgeCategory, r.Applied = s.ages.Category(int(req.GetAgeYears()), req.GetCountry(), now)
				giver := store.GiverLearner
				if consentage.ParentConsents(r.AgeCategory) {
					giver = store.GiverParent
				}
				stated := giver == store.GiverParent && req.GetParentStated()
				switch {
				case giver == store.GiverLearner && c.Giver == store.GiverParent && c.State == store.ConsentConfirmed:
					// A parent's consent given stands until the learner who reached
					// the age gives their own in its place.
				case giver != c.Giver, stated && c.State == store.ConsentWaiting:
					// A parent's consent that waits takes the mark when it comes, and
					// waits on without it.
					r.Giver = giver
				}
				// The mark is taken, and its text checked, only for the parent's
				// consent it gives: one that stands needs none.
				if stated && r.Giver == store.GiverParent {
					if err := s.marked(ctx, true, req.GetParentConsentText()); err != nil {
						return nil, err
					}
					r.Stated, r.TextVersion = true, textVersion(req.GetParentConsentText())
				}
			}
			if err := store.RestateAge(ctx, tx, c, r); err != nil {
				return nil, err
			}
			p, err := store.ProfileWithConsent(ctx, tx, accountID, c.ProfileID)
			if err != nil {
				return nil, err
			}
			return &v1.RestateAgeResponse{Profile: s.profile(p)}, nil
		})
}

// SetWorkStorage switches the storage of the learner's works on the server on
// or off: an adult with can_manage, as the action ADULT, or, at a profile whose
// learner consents themselves, the learner alone, as the action LEARNING — the
// other is CAUSE_LEARNER_DECIDES or CAUSE_ADULT_NEEDED. Switching on names the
// current version of storage-consent and needs the profile's consent; switching
// off records when, even while it waits. A learner who switches on what an
// adult did gives their own consent in its place. A state that holds already is
// the answer, as a repeat's.
func (s *Service) SetWorkStorage(ctx context.Context, req *v1.SetWorkStorageRequest) (*v1.SetWorkStorageResponse, error) {
	action := req.GetAction()
	if action != v1.Action_ACTION_ADULT && action != v1.Action_ACTION_LEARNING {
		return nil, rpc.Malformed("action")
	}
	caller, _ := rpc.CallerFrom(ctx)
	if action == v1.Action_ACTION_ADULT {
		can, err := s.rights.Can(ctx, caller.AccountID, authz.CanManage, req.GetProfileId())
		switch {
		case err != nil:
			return nil, rpc.Failed(ctx, err)
		case !can:
			return nil, rpc.Refuse(ctx, connect.CodeNotFound, v1.Cause_CAUSE_NO_PROFILE)
		}
	}
	var p store.Profile
	err := store.WriteUnderAccount(ctx, s.db, caller.AccountID, func(tx pgx.Tx) error {
		c, err := s.consentOf(ctx, tx, caller.AccountID, req.GetProfileId())
		if err != nil {
			return err
		}
		learnerDecides := c.Giver == store.GiverLearner
		switch {
		case learnerDecides && action == v1.Action_ACTION_ADULT:
			return rpc.Refuse(ctx, connect.CodePermissionDenied, v1.Cause_CAUSE_LEARNER_DECIDES)
		case !learnerDecides && action == v1.Action_ACTION_LEARNING:
			return adultNeeded(ctx)
		}
		// Switching it off is a consent's withdrawal, open to a deactivated
		// profile; switching it on is not.
		if req.GetEnabled() {
			switch off, err := store.Deactivated(ctx, tx, caller.AccountID, c.ProfileID); {
			case err != nil:
				return err
			case off:
				return store.ErrDeactivated
			}
		}
		giver, on, err := store.WorkStorageOn(ctx, tx, c.ProfileID)
		if err != nil {
			return err
		}
		now := s.now().UTC().Truncate(time.Microsecond)
		switch {
		case !req.GetEnabled() && on:
			err = store.SwitchWorkStorageOff(ctx, tx, c.ProfileID, now)
		case !req.GetEnabled():
		case s.need(c, now) != v1.ConsentNeed_CONSENT_NEED_NONE:
			return rpc.Refuse(ctx, connect.CodeFailedPrecondition, v1.Cause_CAUSE_NO_CONSENT)
		case on && giver == c.Giver:
		case !s.texts.On(now).NamesOne(req.GetText(), legal.StorageConsent):
			return textNotCurrent(ctx)
		default:
			err = store.SwitchWorkStorageOn(ctx, tx, c.ProfileID, c.Giver, textVersion(req.GetText()), now)
		}
		if err != nil {
			return err
		}
		p, err = store.ProfileWithConsent(ctx, tx, caller.AccountID, c.ProfileID)
		return err
	})
	if err != nil {
		return nil, refusedProfile(ctx, err)
	}
	return &v1.SetWorkStorageResponse{Profile: s.profile(p)}, nil
}

// consentOf is the consent of the account's profile, held, or ErrNoProfile: a
// profile has a consent always. The profile is held first, as its deletion
// holds it, since SetWorkStorage and RestateAge change the profile after the
// consent.
func (s *Service) consentOf(ctx context.Context, tx pgx.Tx, accountID, profileID string) (store.Consent, error) {
	if !store.CanonicalID(profileID) {
		return store.Consent{}, store.ErrNoProfile
	}
	if err := store.HoldProfile(ctx, tx, accountID, profileID); err != nil {
		return store.Consent{}, err
	}
	c, err := store.ConsentOfProfile(ctx, tx, accountID, profileID)
	if errors.Is(err, store.ErrNoConsent) {
		return store.Consent{}, store.ErrNoProfile
	}
	return c, err
}

// need is what the profile of the consent c needs before its learning at now: a
// parent's consent by the owner's mark, the learner's own consent — theirs that
// waits, or in the place of a parent's once they reached the age —, the age
// given again, or nothing.
func (s *Service) need(c store.Consent, now time.Time) v1.ConsentNeed {
	switch {
	case c.State == store.ConsentWaiting && c.Giver == store.GiverParent:
		return v1.ConsentNeed_CONSENT_NEED_PARENT
	case c.State == store.ConsentWaiting, c.AwaitsOwn():
		return v1.ConsentNeed_CONSENT_NEED_OWN
	case s.ages.AskAgain(c.AgeCategory, c.Applied, c.Country, now):
		return v1.ConsentNeed_CONSENT_NEED_AGE
	}
	return v1.ConsentNeed_CONSENT_NEED_NONE
}

func notFound(ctx context.Context) error {
	return rpc.Refuse(ctx, connect.CodeNotFound, v1.Cause_CAUSE_NOT_FOUND)
}

func textNotCurrent(ctx context.Context) error {
	return rpc.Refuse(ctx, connect.CodeFailedPrecondition, v1.Cause_CAUSE_TEXT_NOT_CURRENT)
}

func adultNeeded(ctx context.Context) error {
	return rpc.Refuse(ctx, connect.CodePermissionDenied, v1.Cause_CAUSE_ADULT_NEEDED)
}

// givers is who gives a consent, in the contract's words.
var givers = map[string]v1.ConsentGiver{
	store.GiverOwner:   v1.ConsentGiver_CONSENT_GIVER_OWNER,
	store.GiverParent:  v1.ConsentGiver_CONSENT_GIVER_PARENT,
	store.GiverLearner: v1.ConsentGiver_CONSENT_GIVER_LEARNER,
}

// methodOf is how a parent's consent was given, in the contract's words: the
// owner's statement, or none at a consent that is not a parent's, that waits,
// or that a method before it gave.
func methodOf(c store.ChildConsent) v1.ConsentMethod {
	if c.Giver == store.GiverParent && c.Method == store.ConsentByOwnerStatement {
		return v1.ConsentMethod_CONSENT_METHOD_OWNER_STATEMENT
	}
	return v1.ConsentMethod_CONSENT_METHOD_UNSPECIFIED
}

func childConsent(c store.ChildConsent) *v1.ChildConsent {
	return &v1.ChildConsent{ConsentId: c.ID, AgeCategory: c.AgeCategory, Country: c.Country, State: consentStates[c.State],
		Giver: givers[c.Giver], Method: methodOf(c)}
}
