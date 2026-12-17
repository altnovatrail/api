package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// ErrDeactivated is an account, or a profile, the owner deactivated, found in a
// write that it stops: a child's profile of a deactivated account is neither
// deactivated nor returned on its own until the account is returned.
var ErrDeactivated = errors.New("store: deactivated")

// ErrOwnersProfile is the owner's profile named where a child's is asked for: it
// is deactivated only with its account.
var ErrOwnersProfile = errors.New("store: the owner's profile is deactivated only with the account")

// deactivationTerm is the term of a deactivation, in SQL, which the column
// deactivated_at adds to give when it ends: the one reckoning of the 12 months,
// which GetAccount gives and the job deletes by, so that the day a device shows
// is the day the job keeps.
const deactivationTerm = `interval '12 months'`

// Deactivation is a deactivation of an account or of a child's profile: when the
// owner deactivated it, and when the job deletes it unless it is returned.
type Deactivation struct {
	At          time.Time
	DeletionDue time.Time
}

// deactivation is the deactivation of the two columns read, nil when there is
// none.
func deactivation(at, due *time.Time) *Deactivation {
	if at == nil || due == nil {
		return nil
	}
	return &Deactivation{At: *at, DeletionDue: *due}
}

// DeactivateAccount deactivates the account in tx at at, and leaves the date of
// a deactivation there already: a repeat moves nothing. A profile deactivated on
// its own before keeps its own date. The account is held FOR UPDATE, as its
// deletion holds it: the writes under it, FOR KEY SHARE, finish before it or
// begin after it and see it. A marked one is ErrAccountDeleting.
func DeactivateAccount(ctx context.Context, tx pgx.Tx, accountID string, at time.Time) error {
	if err := holdAccount(ctx, tx, accountID); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE accounts SET deactivated_at = $2 WHERE id = $1 AND deactivated_at IS NULL`,
		accountID, at); err != nil {
		return fmt.Errorf("store: deactivate the account: %w", err)
	}
	return nil
}

// ReactivateAccount returns the deactivated account in tx, held as
// DeactivateAccount holds it: the profiles deactivated with it learn again, and
// a child's profile deactivated on its own before stays so, with its own date.
// The profiles it returns count the return, at now, as their activity, as a
// request on a profile counts, so that the job's term of 12 months without
// activity does not take at once a profile that could not learn while it was
// deactivated. An account not deactivated is left as it is.
func ReactivateAccount(ctx context.Context, tx pgx.Tx, accountID string, now time.Time) error {
	if err := holdAccount(ctx, tx, accountID); err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, `UPDATE accounts SET deactivated_at = NULL WHERE id = $1 AND deactivated_at IS NOT NULL`, accountID)
	if err != nil {
		return fmt.Errorf("store: return the account: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return nil
	}
	if _, err := tx.Exec(ctx, `UPDATE profiles SET active_on = $2 WHERE account_id = $1 AND deactivated_at IS NULL`,
		accountID, dateOf(now)); err != nil {
		return fmt.Errorf("store: return the account's profiles: %w", err)
	}
	return nil
}

// holdAccount holds the account's row FOR UPDATE in tx, or is ErrNoAccount, or
// ErrAccountDeleting for one marked.
func holdAccount(ctx context.Context, tx pgx.Tx, accountID string) error {
	var deleting *time.Time
	err := tx.QueryRow(ctx, `SELECT deleting_at FROM accounts WHERE id = $1 FOR UPDATE`, accountID).Scan(&deleting)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return ErrNoAccount
	case err != nil:
		return fmt.Errorf("store: hold the account: %w", err)
	case deleting != nil:
		return ErrAccountDeleting
	}
	return nil
}

// DeactivateProfile deactivates the account's child's profile in tx at at, and
// leaves the date of a deactivation there already. Under the account's row, held
// as WriteUnderAccount holds it: a deactivated account is ErrDeactivated, the
// owner's profile ErrOwnersProfile, and a profile not the account's
// ErrNoProfile.
func DeactivateProfile(ctx context.Context, tx pgx.Tx, accountID, profileID string, at time.Time) error {
	return onChildsProfile(ctx, tx, accountID, profileID, func() error {
		_, err := tx.Exec(ctx, `UPDATE profiles SET deactivated_at = $2 WHERE id = $1 AND deactivated_at IS NULL`, profileID, at)
		if err != nil {
			return fmt.Errorf("store: deactivate the profile: %w", err)
		}
		return nil
	})
}

// ReactivateProfile returns the account's deactivated child's profile in tx, by
// the same rules as DeactivateProfile; one not deactivated, the owner's among
// them, is left as it is.
func ReactivateProfile(ctx context.Context, tx pgx.Tx, accountID, profileID string) error {
	err := onChildsProfile(ctx, tx, accountID, profileID, func() error {
		_, err := tx.Exec(ctx, `UPDATE profiles SET deactivated_at = NULL WHERE id = $1 AND deactivated_at IS NOT NULL`, profileID)
		if err != nil {
			return fmt.Errorf("store: return the profile: %w", err)
		}
		return nil
	})
	if errors.Is(err, ErrOwnersProfile) {
		return nil
	}
	return err
}

// onChildsProfile runs write on the account's child's profile, held FOR UPDATE,
// once the account is not deactivated: tx holds the account FOR KEY SHARE, which
// waits for its deactivation's FOR UPDATE, so the read sees one that committed.
func onChildsProfile(ctx context.Context, tx pgx.Tx, accountID, profileID string, write func() error) error {
	var deactivated bool
	err := tx.QueryRow(ctx, `SELECT deactivated_at IS NOT NULL FROM accounts WHERE id = $1`, accountID).Scan(&deactivated)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return ErrNoAccount
	case err != nil:
		return fmt.Errorf("store: read the account: %w", err)
	case deactivated:
		return ErrDeactivated
	}
	p, err := ProfileFor(ctx, tx, accountID, profileID)
	switch {
	case err != nil:
		return err
	case p.Owner:
		return ErrOwnersProfile
	}
	return write()
}

// Deactivated says whether the account, or its profile, is deactivated: what a
// request left open to a deactivated profile reads when it would start something
// the deactivation stops.
func Deactivated(ctx context.Context, db Querier, accountID, profileID string) (bool, error) {
	var deactivated bool
	err := db.QueryRow(ctx, `SELECT a.deactivated_at IS NOT NULL OR p.deactivated_at IS NOT NULL
		FROM profiles p JOIN accounts a ON a.id = p.account_id WHERE p.id = $1 AND p.account_id = $2`,
		profileID, accountID).Scan(&deactivated)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return false, ErrNoProfile
	case err != nil:
		return false, fmt.Errorf("store: read the deactivation: %w", err)
	}
	return deactivated, nil
}

// DeactivatedAccountsDue is up to limit accounts not marked whose deactivation's
// term ended by now, whose ID comes after after, by ID: those the daily job
// deletes 12 months after the owner deactivated them.
func DeactivatedAccountsDue(ctx context.Context, db Lister, now time.Time, after string, limit int) ([]AccountRef, error) {
	return accountRefs(ctx, db, `SELECT id, auth_uid FROM accounts
		WHERE deleting_at IS NULL AND accounts.deactivated_at + `+deactivationTerm+` <= $1 AND id > $2 ORDER BY id LIMIT $3`,
		now, from(after), limit)
}

// MarkDeactivatedDue marks the account "deleting" in tx, as MarkIdle does, only
// if its deactivation's term still ended by now, and says whether it did: an
// owner who returned it while the job chose it keeps it.
func MarkDeactivatedDue(ctx context.Context, tx pgx.Tx, accountID string, now time.Time) (bool, error) {
	var id string
	err := tx.QueryRow(ctx, `SELECT id FROM accounts WHERE id = $1 AND deleting_at IS NULL AND `+
		`accounts.deactivated_at + `+deactivationTerm+` <= $2 FOR UPDATE`, accountID, now).Scan(&id)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("store: lock the account: %w", err)
	}
	if _, err := tx.Exec(ctx, `UPDATE accounts SET deleting_at = now() WHERE id = $1`, id); err != nil {
		return false, fmt.Errorf("store: mark the account: %w", err)
	}
	return true, nil
}

// DeactivatedProfilesDue is up to limit children's profiles of accounts not
// marked whose own deactivation's term ended by now, whose ID comes after after,
// by ID: those the daily job deletes 12 months after the owner deactivated them,
// whether their account was deactivated since or not.
func DeactivatedProfilesDue(ctx context.Context, db Lister, now time.Time, after string, limit int) ([]ProfileRef, error) {
	rows, err := db.Query(ctx, `SELECT p.account_id, p.id FROM profiles p JOIN accounts a ON a.id = p.account_id
		WHERE a.deleting_at IS NULL AND p.deactivated_at + `+deactivationTerm+` <= $1 AND p.id > $2 ORDER BY p.id LIMIT $3`,
		now, from(after), limit)
	if err != nil {
		return nil, fmt.Errorf("store: choose the profiles: %w", err)
	}
	refs, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (ProfileRef, error) {
		var ref ProfileRef
		err := row.Scan(&ref.AccountID, &ref.ID)
		return ref, err
	})
	if err != nil {
		return nil, fmt.Errorf("store: choose the profiles: %w", err)
	}
	return refs, nil
}

// ProfileDeactivatedDue holds the account's profile FOR UPDATE in tx if its
// deactivation's term still ended by now, and says whether it did: one returned
// while the job chose it is kept.
func ProfileDeactivatedDue(ctx context.Context, tx pgx.Tx, accountID, profileID string, now time.Time) (bool, error) {
	var id string
	err := tx.QueryRow(ctx, `SELECT id FROM profiles WHERE id = $1 AND account_id = $2 AND `+
		`profiles.deactivated_at + `+deactivationTerm+` <= $3 FOR UPDATE`, profileID, accountID, now).Scan(&id)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("store: hold the profile: %w", err)
	}
	return true, nil
}
