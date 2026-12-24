package account

import (
	"context"
	"errors"

	"connectrpc.com/connect/v2"
	v1 "github.com/altnovatrail/spec/contracts/novatrail/api/v1"
	"github.com/altnovatrail/spec/types/formatv0"
	"github.com/jackc/pgx/v5"

	"github.com/altnovatrail/api/internal/rpc"
	"github.com/altnovatrail/api/internal/store"
)

// errCountry is a country the deployment does not take, found in the
// transaction and answered after it.
var errCountry = errors.New("account: the country is not accepted")

// errAdultSets is a setting of a child's profile that an adult sets on the
// profile's page alone.
var errAdultSets = errors.New("account: an adult sets this of a child's profile")

// CreateOwnerProfile creates the owner's profile, of the category adult by the
// owner's statement, with its consent and the modules a new profile starts with,
// and its tuple before the COMMIT. A
// profile of the owner there already comes before the country, so that a repeat
// is told it is there.
func (s *Service) CreateOwnerProfile(ctx context.Context, req *v1.CreateOwnerProfileRequest) (*v1.CreateOwnerProfileResponse, error) {
	if !s.ages.Country(req.GetCountry()) {
		return nil, rpc.Malformed("country")
	}
	p := newProfile("adult", req.GetCountry())
	if err := apply(&p, req.GetSettings(), true); err != nil {
		return nil, err
	}
	caller, _ := rpc.CallerFrom(ctx)
	err := store.WriteUnderAccount(ctx, s.db, caller.AccountID, func(tx pgx.Tx) error {
		if err := ownerProfileAbsent(ctx, tx, caller.AccountID); err != nil {
			return err
		}
		if err := accepted(ctx, tx, p.Country); err != nil {
			return err
		}
		created, err := store.CreateOwnerProfile(ctx, tx, caller.AccountID, p)
		if err != nil {
			return err
		}
		if err := s.connectNew(ctx, tx, created); err != nil {
			return err
		}
		if p, err = store.ProfileWithConsent(ctx, tx, caller.AccountID, created.ID); err != nil {
			return err
		}
		return s.rights.WriteOwner(ctx, caller.AccountID, created.ID)
	})
	if err != nil {
		return nil, refusedProfile(ctx, err)
	}
	return &v1.CreateOwnerProfileResponse{Profile: s.profile(p)}, nil
}

// connectNew connects to p, a profile made in tx, the modules a new profile
// starts with, each that the catalog gives its learner. They are connected at
// one time, so the profile has them in the order of their IDs. From then on they
// are as any module connected: the learner may disconnect each.
func (s *Service) connectNew(ctx context.Context, tx pgx.Tx, p store.Profile) error {
	for _, id := range s.newProfile {
		if _, ok := s.offers.OfferedFor(id, formatv0.AgeCategory(p.AgeCategory)); !ok {
			continue
		}
		if err := store.ConnectModule(ctx, tx, p.ID, string(id)); err != nil {
			return err
		}
	}
	return nil
}

// UpdateProfile changes the settings sent, and leaves the others. The checks
// have held the right can_manage.
func (s *Service) UpdateProfile(ctx context.Context, req *v1.UpdateProfileRequest) (*v1.UpdateProfileResponse, error) {
	p, err := s.change(ctx, req.GetProfileId(), req.GetSettings(), nil)
	if err != nil {
		return nil, err
	}
	return &v1.UpdateProfileResponse{Profile: s.profile(p)}, nil
}

// SetVoicing sets the voicing alone, from the screen of a task: the checks have
// held the right can_learn, which the learner has as well as the adult.
func (s *Service) SetVoicing(ctx context.Context, req *v1.SetVoicingRequest) (*v1.SetVoicingResponse, error) {
	p, err := s.change(ctx, req.GetProfileId(), &v1.ProfileSettings{Voicing: req.GetVoicing()}, nil)
	if err != nil {
		return nil, err
	}
	return &v1.SetVoicingResponse{Profile: s.profile(p)}, nil
}

// SetHintMode sets the hint mode alone, from the profile's menu: the checks
// have held the right can_learn. A mode not named is invalid_argument, as the
// contract has it, where UpdateProfile leaves the mode as it is; a child's
// profile is CAUSE_ADULT_NEEDED, whose mode an adult sets with UpdateProfile.
func (s *Service) SetHintMode(ctx context.Context, req *v1.SetHintModeRequest) (*v1.SetHintModeResponse, error) {
	if req.GetHintMode() == v1.HintMode_HINT_MODE_UNSPECIFIED {
		return nil, rpc.Malformed("hint_mode")
	}
	p, err := s.change(ctx, req.GetProfileId(), &v1.ProfileSettings{HintMode: req.GetHintMode()}, func(p store.Profile) error {
		if p.AgeCategory != "adult" {
			return errAdultSets
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &v1.SetHintModeResponse{Profile: s.profile(p)}, nil
}

// change applies settings to the account's profile, held FOR UPDATE under the
// account, once allowed, when given, takes the profile.
func (s *Service) change(ctx context.Context, profileID string, settings *v1.ProfileSettings, allowed func(store.Profile) error) (store.Profile, error) {
	caller, _ := rpc.CallerFrom(ctx)
	var p store.Profile
	err := store.WriteUnderAccount(ctx, s.db, caller.AccountID, func(tx pgx.Tx) error {
		var err error
		if p, err = store.ProfileFor(ctx, tx, caller.AccountID, profileID); err != nil {
			return err
		}
		if allowed != nil {
			if err := allowed(p); err != nil {
				return err
			}
		}
		if err := apply(&p, settings, false); err != nil {
			return err
		}
		if err := store.WriteProfile(ctx, tx, p); err != nil {
			return err
		}
		p, err = store.ProfileWithConsent(ctx, tx, caller.AccountID, profileID)
		return err
	})
	if err != nil {
		return store.Profile{}, refusedProfile(ctx, err)
	}
	return p, nil
}

// ownerProfileAbsent refuses an account whose owner has a profile already.
func ownerProfileAbsent(ctx context.Context, tx pgx.Tx, accountID string) error {
	has, err := store.HasOwnerProfile(ctx, tx, accountID)
	switch {
	case err != nil:
		return err
	case has:
		return store.ErrProfileExists
	}
	return nil
}

// accepted refuses a country the deployment does not take.
func accepted(ctx context.Context, tx pgx.Tx, country string) error {
	ok, err := store.CountryAccepted(ctx, tx, country)
	switch {
	case err != nil:
		return err
	case !ok:
		return errCountry
	}
	return nil
}

// refusedProfile answers what a request on a profile met: a refusal of the
// contract, a form refused, or a failure.
func refusedProfile(ctx context.Context, err error) error {
	var refusal *connect.Error
	switch {
	case errors.As(err, &refusal):
		return err
	case errors.Is(err, errAdultSets):
		return rpc.Refuse(ctx, connect.CodePermissionDenied, v1.Cause_CAUSE_ADULT_NEEDED)
	case errors.Is(err, errCountry):
		return rpc.Refuse(ctx, connect.CodeFailedPrecondition, v1.Cause_CAUSE_COUNTRY_NOT_ACCEPTED)
	case errors.Is(err, store.ErrProfileExists):
		return alreadyExists(ctx)
	case errors.Is(err, store.ErrNoProfile):
		return rpc.Refuse(ctx, connect.CodeNotFound, v1.Cause_CAUSE_NO_PROFILE)
	case errors.Is(err, store.ErrNoConsent):
		return notFound(ctx)
	}
	return refused(ctx, err)
}

// SetGoal sets the goal for the tutor of a profile, the whole goal, and gives
// the profile with it: the checks have held the right can_manage, and the
// goals checks and writes the rest.
func (s *Service) SetGoal(ctx context.Context, req *v1.SetGoalRequest) (*v1.SetGoalResponse, error) {
	if s.goals == nil {
		return nil, connect.NewError(connect.CodeUnimplemented, "no goals are configured")
	}
	p, err := s.goals.SetGoal(ctx, req.GetProfileId(), req.GetGoal())
	if err != nil {
		return nil, err
	}
	return &v1.SetGoalResponse{Profile: s.profile(p)}, nil
}
