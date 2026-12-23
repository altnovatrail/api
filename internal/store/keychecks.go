package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
)

// The limit of the checks of a key: no more than MaxKeyChecks on the account in
// any KeyCheckWindow, across the edge of a window too, so that neither
// CheckOwnKey nor a call of AI on an own key is a way to try keys one after
// another.
const (
	MaxKeyChecks   = 10
	KeyCheckWindow = time.Hour
)

// KeyChecksError is a check of an own key, or a call on one, that MaxKeyChecks
// of the last KeyCheckWindow leave no room for: Next is when the next one fits.
type KeyChecksError struct{ Next time.Time }

func (e *KeyChecksError) Error() string { return "store: the checks of an own key are exhausted" }

// TakeKeyCheck counts a check of an own key on the account in tx and gives the
// time it is kept by, or a KeyChecksError, with nothing counted. The time is the
// clock's once the row is held: a check that waited for another is counted after
// it.
func TakeKeyCheck(ctx context.Context, tx pgx.Tx, accountID string, clock func() time.Time) (time.Time, error) {
	checked, err := HoldKeyChecks(ctx, tx, accountID)
	if err != nil {
		return time.Time{}, err
	}
	now := clock().UTC().Truncate(time.Microsecond)
	recent := checked[:0:0]
	for _, at := range checked {
		if now.Before(at.Add(KeyCheckWindow)) {
			recent = append(recent, at)
		}
	}
	// The clocks of two instances may differ: the times are sorted before the
	// oldest of those that leave no room is read.
	slices.SortFunc(recent, time.Time.Compare)
	if len(recent) >= MaxKeyChecks {
		return time.Time{}, &KeyChecksError{Next: recent[len(recent)-MaxKeyChecks].Add(KeyCheckWindow)}
	}
	return now, WriteKeyChecks(ctx, tx, accountID, append(recent, now))
}

// DropKeyCheck counts no more a check of an own key that TakeKeyCheck kept by at
// on the account, one of those kept by that time: a call on a key its provider did
// not refuse. A check no longer kept drops nothing.
func DropKeyCheck(ctx context.Context, db Querier, accountID string, at time.Time) error {
	if _, err := db.Exec(ctx, `UPDATE accounts SET
			key_checked_at = key_checked_at[:array_position(key_checked_at, $2) - 1] || key_checked_at[array_position(key_checked_at, $2) + 1:]
		WHERE id = $1 AND $2 = ANY(key_checked_at)`, accountID, at); err != nil {
		return fmt.Errorf("store: drop the check of a key: %w", err)
	}
	return nil
}

// HoldKeyChecks takes the account's row FOR NO KEY UPDATE and reads when each
// check of an own key it keeps was made, in the order they were counted; it may
// hold checks older than the window, which no longer count. The lock conflicts
// with itself and not with FOR KEY SHARE: the checks of one account — from two
// devices, or two tabs — are counted one after the other, and none is lost,
// while the other writes under the account do not wait for them.
func HoldKeyChecks(ctx context.Context, tx pgx.Tx, accountID string) ([]time.Time, error) {
	var checked []time.Time
	err := tx.QueryRow(ctx, `SELECT key_checked_at FROM accounts WHERE id = $1 FOR NO KEY UPDATE`, accountID).Scan(&checked)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil, ErrNoAccount
	case err != nil:
		return nil, fmt.Errorf("store: hold the checks of a key: %w", err)
	}
	return checked, nil
}

// WriteKeyChecks writes when each check of an own key the account keeps was
// made, after HoldKeyChecks held its row.
func WriteKeyChecks(ctx context.Context, tx pgx.Tx, accountID string, checked []time.Time) error {
	if _, err := tx.Exec(ctx, `UPDATE accounts SET key_checked_at = $2 WHERE id = $1`, accountID, checked); err != nil {
		return fmt.Errorf("store: write the checks of a key: %w", err)
	}
	return nil
}
