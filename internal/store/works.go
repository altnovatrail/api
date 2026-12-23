package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// ErrStorageOff is a work put while the storage of the profile's works is off.
var ErrStorageOff = errors.New("store: the storage of the profile's works is off")

// ErrWorkChanged is a work put in the place of one that is not the one kept:
// another device has put its own, or the one named was erased.
var ErrWorkChanged = errors.New("store: another work of the attempt is kept, or none")

// The kinds of a stored work, by the attempt's task.
const (
	WorkHandwriting = "handwriting"
	WorkDrawing     = "drawing"
)

// Work is a stored work of a profile: the attempt whose work it is, what it is,
// its size as the contract counts it, when api kept it, where it is listed, the
// digest of the attempt's package, and, where it is read whole, its bytes — the
// contract's StoredWork in binary protobuf, which the store does not read.
type Work struct {
	AttemptID     string
	Kind          string
	SizeBytes     int64
	StoredAt      time.Time
	PackageDigest string
	Bytes         []byte
}

// Replaced is the work of the attempt a put takes the place of, as its device
// knows it: the one kept at StoredAt, or, with the zero time, none.
type Replaced struct {
	StoredAt time.Time
}

// PutWork keeps w in tx, in the place of the work kept of its attempt before,
// while the storage of the profile's works is on, and gives when it was kept:
// ErrStorageOff when it is off, ErrNoProfile when the account has no such
// profile, ErrNotFound when the attempt is not the profile's. With replaced it
// takes the place of that work alone, ErrWorkChanged when it is not the one
// kept: each is one statement on the work's row, so that of two devices that
// put at once over the same work the second is refused. An update by the time
// named, not an insert that checks it, since one would bring back a work erased
// meanwhile. When it was kept is later than the time before, whatever the
// clocks of two instances say, as the time tells one put from another. The profile's row is held FOR SHARE, which a
// switch of the storage off waits for and waits on — SetWorkStorage at its
// HoldProfile, before the consent, and SwitchWorkStorageOff at its UPDATE in
// any case: a work put before the switch is erased by it, and one after it is
// refused. FOR KEY SHARE would not do: both take FOR NO KEY UPDATE, which does
// not conflict with it.
func PutWork(ctx context.Context, tx pgx.Tx, accountID, profileID string, w Work, replaced *Replaced) (time.Time, error) {
	var on bool
	err := tx.QueryRow(ctx, `SELECT work_storage FROM profiles WHERE id = $1 AND account_id = $2 FOR SHARE`,
		profileID, accountID).Scan(&on)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return time.Time{}, ErrNoProfile
	case err != nil:
		return time.Time{}, fmt.Errorf("store: hold the profile: %w", err)
	case !on:
		return time.Time{}, ErrStorageOff
	}
	const insert = `INSERT INTO works (profile_id, attempt_id, kind, size_bytes, work, stored_at)
		VALUES ($1, $2, $3, $4, $5, $6) ON CONFLICT (profile_id, attempt_id) `
	statement, args := insert+`DO UPDATE SET kind = EXCLUDED.kind, size_bytes = EXCLUDED.size_bytes, work = EXCLUDED.work,
			stored_at = GREATEST(EXCLUDED.stored_at, works.stored_at + interval '1 microsecond')
		RETURNING stored_at`, []any{profileID, w.AttemptID, w.Kind, w.SizeBytes, w.Bytes, w.StoredAt}
	switch {
	case replaced == nil:
	case replaced.StoredAt.IsZero():
		statement = insert + `DO NOTHING RETURNING stored_at`
	default:
		statement, args = `UPDATE works SET kind = $3, size_bytes = $4, work = $5,
				stored_at = GREATEST($6, stored_at + interval '1 microsecond')
			WHERE profile_id = $1 AND attempt_id = $2 AND stored_at = $7 RETURNING stored_at`, append(args, replaced.StoredAt)
	}
	var at time.Time
	err = tx.QueryRow(ctx, statement, args...).Scan(&at)
	var pgErr *pgconn.PgError
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return time.Time{}, ErrWorkChanged
	case errors.As(err, &pgErr) && pgErr.Code == foreignKeyViolation:
		return time.Time{}, ErrNotFound
	case err != nil:
		return time.Time{}, fmt.Errorf("store: keep the work: %w", err)
	}
	return at, nil
}

// WorkStoredAt is when the profile's work of the attempt was kept last, or the
// zero time when none is.
func WorkStoredAt(ctx context.Context, db Querier, profileID, attemptID string) (time.Time, error) {
	var at time.Time
	err := db.QueryRow(ctx, `SELECT stored_at FROM works WHERE profile_id = $1 AND attempt_id = $2`, profileID, attemptID).Scan(&at)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return time.Time{}, fmt.Errorf("store: read when the work was kept: %w", err)
	}
	return at, nil
}

// ListWorks is the profile's stored works, newest first, without their bytes,
// each with the digest of its attempt's package.
func ListWorks(ctx context.Context, db Lister, profileID string) ([]Work, error) {
	rows, err := db.Query(ctx, `SELECT w.attempt_id, w.kind, w.size_bytes, w.stored_at, coalesce(a.package_digest, '')
		FROM works w JOIN attempts a ON a.profile_id = w.profile_id AND a.id = w.attempt_id
		WHERE w.profile_id = $1 ORDER BY w.stored_at DESC, w.attempt_id`, profileID)
	if err != nil {
		return nil, fmt.Errorf("store: list the works: %w", err)
	}
	works, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Work, error) {
		var w Work
		err := r.Scan(&w.AttemptID, &w.Kind, &w.SizeBytes, &w.StoredAt, &w.PackageDigest)
		return w, err
	})
	if err != nil {
		return nil, fmt.Errorf("store: list the works: %w", err)
	}
	return works, nil
}

// GetWork is the profile's stored work of the attempt, with its bytes, or
// ErrNotFound.
func GetWork(ctx context.Context, db Querier, profileID, attemptID string) (Work, error) {
	w := Work{AttemptID: attemptID}
	err := db.QueryRow(ctx, `SELECT kind, size_bytes, stored_at, work FROM works WHERE profile_id = $1 AND attempt_id = $2`,
		profileID, attemptID).Scan(&w.Kind, &w.SizeBytes, &w.StoredAt, &w.Bytes)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return Work{}, ErrNotFound
	case err != nil:
		return Work{}, fmt.Errorf("store: read the work: %w", err)
	}
	return w, nil
}

// KeptWorkKind is the kind of the profile's stored work of the attempt, or
// ErrNotFound when none is kept.
func KeptWorkKind(ctx context.Context, db Querier, profileID, attemptID string) (string, error) {
	var kind string
	err := db.QueryRow(ctx, `SELECT kind FROM works WHERE profile_id = $1 AND attempt_id = $2`,
		profileID, attemptID).Scan(&kind)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return "", ErrNotFound
	case err != nil:
		return "", fmt.Errorf("store: read the work's kind: %w", err)
	}
	return kind, nil
}

// DeleteWork erases the profile's stored work of the attempt, when one is kept.
func DeleteWork(ctx context.Context, db Querier, profileID, attemptID string) error {
	if _, err := db.Exec(ctx, `DELETE FROM works WHERE profile_id = $1 AND attempt_id = $2`, profileID, attemptID); err != nil {
		return fmt.Errorf("store: erase the work: %w", err)
	}
	return nil
}

// WorkDecider is who gave the consent of the account's profile, and so decides
// the storage of its works, read without a lock, or ErrNoProfile: a profile has
// a consent always. A lock on the consent would wait in another order than the
// deletion of the profile, which holds the profile first.
func WorkDecider(ctx context.Context, db Querier, accountID, profileID string) (string, error) {
	var giver string
	err := db.QueryRow(ctx, `SELECT giver FROM consents WHERE profile_id = $1 AND account_id = $2`,
		profileID, accountID).Scan(&giver)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return "", ErrNoProfile
	case err != nil:
		return "", fmt.Errorf("store: read the consent's giver: %w", err)
	}
	return giver, nil
}
