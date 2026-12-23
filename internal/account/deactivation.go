package account

import (
	"context"
	"errors"
	"time"

	"connectrpc.com/connect/v2"
	v1 "github.com/altnovatrail/spec/contracts/novatrail/api/v1"
	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/altnovatrail/api/internal/rpc"
	"github.com/altnovatrail/api/internal/store"
)

// DeactivateAccount deactivates the caller's account, with every profile in it,
// by a fresh sign-in, which the checks held: its data stay, and the checks
// refuse it all but what the contract leaves open. A repeat gets the account as
// it is, with the date of its deactivation unchanged.
func (s *Service) DeactivateAccount(ctx context.Context, _ *v1.DeactivateAccountRequest) (*v1.DeactivateAccountResponse, error) {
	caller, _ := rpc.CallerFrom(ctx)
	at := s.now().UTC().Truncate(time.Microsecond)
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		return store.DeactivateAccount(ctx, tx, caller.AccountID, at)
	})
	if err != nil {
		return nil, refused(ctx, err)
	}
	view, err := store.AccountView(ctx, s.db, caller.AccountID)
	if err != nil {
		return nil, refused(ctx, err)
	}
	return &v1.DeactivateAccountResponse{Account: s.account(view)}, nil
}

// ReactivateAccount returns the caller's deactivated account, by a fresh
// sign-in, which the checks held: the profiles deactivated with it learn again,
// and a child's profile deactivated on its own before stays so. An account not
// deactivated is the answer as it is.
func (s *Service) ReactivateAccount(ctx context.Context, _ *v1.ReactivateAccountRequest) (*v1.ReactivateAccountResponse, error) {
	caller, _ := rpc.CallerFrom(ctx)
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		return store.ReactivateAccount(ctx, tx, caller.AccountID, s.now())
	})
	if err != nil {
		return nil, refused(ctx, err)
	}
	view, err := store.AccountView(ctx, s.db, caller.AccountID)
	if err != nil {
		return nil, refused(ctx, err)
	}
	return &v1.ReactivateAccountResponse{Account: s.account(view)}, nil
}

// DeactivateProfile deactivates a child's profile, by can_manage, which the
// checks held, behind the PIN of the interface: its data stay, and it keeps its
// place among the three children. The owner's profile, deactivated only with the
// account, is invalid_argument, and a profile of a deactivated account
// "deactivated": the account is returned first. A repeat gets the profile as it
// is, with the date of its deactivation unchanged.
func (s *Service) DeactivateProfile(ctx context.Context, req *v1.DeactivateProfileRequest) (*v1.DeactivateProfileResponse, error) {
	at := s.now().UTC().Truncate(time.Microsecond)
	p, err := s.onChildsProfile(ctx, req.GetProfileId(), func(tx pgx.Tx, accountID string) error {
		return store.DeactivateProfile(ctx, tx, accountID, req.GetProfileId(), at)
	})
	if err != nil {
		return nil, err
	}
	return &v1.DeactivateProfileResponse{Profile: s.profile(p)}, nil
}

// ReactivateProfile returns a deactivated child's profile, by can_manage, which
// the checks held, behind the PIN of the interface. A profile of a deactivated
// account is "deactivated", and one not deactivated on its own — the owner's
// among them — is the answer as it is. After a no to the consent asked anew it
// is "no consent": a yes returns the profile.
func (s *Service) ReactivateProfile(ctx context.Context, req *v1.ReactivateProfileRequest) (*v1.ReactivateProfileResponse, error) {
	p, err := s.onChildsProfile(ctx, req.GetProfileId(), func(tx pgx.Tx, accountID string) error {
		c, err := s.consentOf(ctx, tx, accountID, req.GetProfileId())
		if err != nil {
			return err
		}
		if _, due := s.asked(c, s.now()); due && c.Refused {
			return rpc.Refuse(ctx, connect.CodeFailedPrecondition, v1.Cause_CAUSE_NO_CONSENT)
		}
		return store.ReactivateProfile(ctx, tx, accountID, req.GetProfileId())
	})
	if err != nil {
		return nil, err
	}
	return &v1.ReactivateProfileResponse{Profile: s.profile(p)}, nil
}

// onChildsProfile runs write under the caller's account and gives the profile
// as it then is, with its consent, or the refusal of the contract.
func (s *Service) onChildsProfile(ctx context.Context, profileID string, write func(pgx.Tx, string) error) (store.Profile, error) {
	caller, _ := rpc.CallerFrom(ctx)
	var p store.Profile
	err := store.WriteUnderAccount(ctx, s.db, caller.AccountID, func(tx pgx.Tx) error {
		if err := write(tx, caller.AccountID); err != nil {
			return err
		}
		var err error
		p, err = store.ProfileWithConsent(ctx, tx, caller.AccountID, profileID)
		return err
	})
	switch {
	case errors.Is(err, store.ErrOwnersProfile):
		return store.Profile{}, rpc.Malformed("profile_id")
	case err != nil:
		return store.Profile{}, refusedProfile(ctx, err)
	}
	return p, nil
}

// deactivationOf is a deactivation in the contract's words, nil for none.
func deactivationOf(d *store.Deactivation) *v1.Deactivation {
	if d == nil {
		return nil
	}
	return &v1.Deactivation{DeactivatedAt: timestamppb.New(d.At), DeletionDue: timestamppb.New(d.DeletionDue)}
}
