package learning

import (
	"context"

	"connectrpc.com/connect/v2"
	v1 "github.com/altnovatrail/spec/contracts/novatrail/api/v1"

	"github.com/altnovatrail/api/internal/legal"
	"github.com/altnovatrail/api/internal/rpc"
	"github.com/altnovatrail/api/internal/store"
)

// covers says whether the version of the text that the profile's consent was
// given to names scope: a learner whose consent does not goes without it until
// a yes to a version that does. The owner's consent stands on no such text, and
// covers everything.
func (s *Service) covers(ctx context.Context, db store.Querier, profileID string, scope legal.Scope) (bool, error) {
	text, err := store.ConsentText(ctx, db, profileID)
	if err != nil || text.ID == "" {
		return err == nil, err
	}
	return s.texts.Covers(text.ID, text.Version, scope, s.now()), nil
}

// keepsWorks says whether the server keeps the works of the profile: the text
// its consent stands on names stored works, or the consent to the storage asked
// on its own before holds.
func (s *Service) keepsWorks(ctx context.Context, profileID string) (bool, error) {
	by, err := store.KeepingBasisOf(ctx, s.db, profileID)
	if err != nil {
		return false, err
	}
	return by.Earlier || s.texts.Covers(by.Text.ID, by.Text.Version, legal.StoredWorks, s.now()), nil
}

// named refuses, before anything of the request is read by AI or kept, what the
// profile's consent does not name: CAUSE_NOT_IN_CONSENT.
func (s *Service) named(ctx context.Context, db store.Querier, profileID string, scope legal.Scope) error {
	switch ok, err := s.covers(ctx, db, profileID, scope); {
	case err != nil:
		return refused(ctx, err)
	case !ok:
		return rpc.Refuse(ctx, connect.CodeFailedPrecondition, v1.Cause_CAUSE_NOT_IN_CONSENT)
	}
	return nil
}
