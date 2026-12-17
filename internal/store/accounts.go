package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Querier is what a read runs on: a pool, a connection or a transaction.
type Querier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// Account is what a request knows of the account of its token.
type Account struct {
	// ID is the account's own ID, the subject of the rights.
	ID string
	// Deleting says the account is marked "deleting".
	Deleting bool
	// LastRequestOn is the date, by UTC, of the account's last request; zero if
	// none was written yet.
	LastRequestOn time.Time
	// DebugModels says the account has the right of the debug mode.
	DebugModels bool
	// Deactivated says the owner deactivated the account.
	Deactivated bool
}

// TouchedOn says whether the date of the last request is already the date of
// now by UTC, so that TouchAccount would write nothing.
func (a Account) TouchedOn(now time.Time) bool { return TodayByUTC(a.LastRequestOn, now) }

// AccountByUID is the account of the sign-in service's UID, or ErrNoAccount.
func AccountByUID(ctx context.Context, db Querier, uid string) (Account, error) {
	var account Account
	var deleting, lastRequest *time.Time
	err := db.QueryRow(ctx, `SELECT id, deleting_at, last_request_on, debug_models, deactivated_at IS NOT NULL
		FROM accounts WHERE auth_uid = $1`, uid).
		Scan(&account.ID, &deleting, &lastRequest, &account.DebugModels, &account.Deactivated)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return Account{}, ErrNoAccount
	case err != nil:
		return Account{}, fmt.Errorf("store: find the account: %w", err)
	}
	account.Deleting = deleting != nil
	if lastRequest != nil {
		account.LastRequestOn = *lastRequest
	}
	return account, nil
}

// SetDebugModels gives the account of the sign-in service's UID the right of
// the debug mode, or takes it. An account marked "deleting", whose fields are
// cleared, is none — ErrNoAccount, as is a UID with no account.
func SetDebugModels(ctx context.Context, db Querier, uid string, right bool) error {
	tag, err := db.Exec(ctx, `UPDATE accounts SET debug_models = $2 WHERE auth_uid = $1 AND deleting_at IS NULL`, uid, right)
	switch {
	case err != nil:
		return fmt.Errorf("store: set the right of the debug mode: %w", err)
	case tag.RowsAffected() == 0:
		return ErrNoAccount
	}
	return nil
}

// TouchAccount writes today, by UTC, as the date of the account's last request,
// once a day at most: the date the account is deleted by after 12 months with
// no request. A plain UPDATE takes FOR NO KEY UPDATE, which the writes under
// the account, by FOR KEY SHARE, do not wait for.
func TouchAccount(ctx context.Context, db Querier, accountID string) error {
	_, err := db.Exec(ctx, `UPDATE accounts SET last_request_on = (now() AT TIME ZONE 'UTC')::date
		WHERE id = $1 AND last_request_on IS DISTINCT FROM (now() AT TIME ZONE 'UTC')::date`, accountID)
	if err != nil {
		return fmt.Errorf("store: touch the account: %w", err)
	}
	return nil
}

// ProfileMark is what the checks read of a profile a request names.
type ProfileMark struct {
	// There says the account has the profile.
	There bool
	// ActiveOn is the date of the profile's last activity.
	ActiveOn time.Time
	// Deactivated says the owner deactivated the profile on its own.
	Deactivated bool
}

// ProfileOf is what the checks read of the account's profile. It is read after
// the right to the profile, never before: a tuple whose profile is gone —
// dangling — gives a right to nothing.
func ProfileOf(ctx context.Context, db Querier, accountID, profileID string) (ProfileMark, error) {
	mark := ProfileMark{There: true}
	err := db.QueryRow(ctx, `SELECT active_on, deactivated_at IS NOT NULL FROM profiles WHERE id = $1 AND account_id = $2`,
		profileID, accountID).Scan(&mark.ActiveOn, &mark.Deactivated)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return ProfileMark{}, nil
	case err != nil:
		return ProfileMark{}, fmt.Errorf("store: find the profile: %w", err)
	}
	return mark, nil
}

// TodayByUTC says whether on is the date of now by UTC: the date written once a
// day, of an account or a profile, that needs no writing again.
func TodayByUTC(on, now time.Time) bool {
	year, month, day := now.UTC().Date()
	onYear, onMonth, onDay := on.Date()
	return !on.IsZero() && year == onYear && month == onMonth && day == onDay
}
