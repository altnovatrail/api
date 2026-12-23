package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// The refusals of a profile.
var (
	// ErrProfileExists is a profile there already: the owner's second, or the
	// profile of a consent that has one.
	ErrProfileExists = errors.New("store: the profile exists")
	// ErrNoProfile is a profile that is not the account's.
	ErrNoProfile = errors.New("store: no such profile")
)

// profileColumns are the columns of a Profile, in scanProfile's order: its
// goal for the tutor and the ends of its goals last, the newest first, as JSON.
const profileColumns = `id, owner, pseudonym, avatar, age_category, country, voicing_enabled,
	voicing_speed, interface_language, grade, hint_mode, answer_by_tap, work_storage, age_stated_on,
	coalesce((SELECT w.giver FROM work_storage_consents w WHERE w.profile_id = profiles.id AND w.off_at IS NULL
		ORDER BY w.on_at DESC LIMIT 1), ''),
	deactivated_at, profiles.deactivated_at + ` + deactivationTerm + `,
	(SELECT jsonb_build_object('area', g.area, 'set_at', g.set_at, 'until', g.until) FROM goals g
		WHERE g.profile_id = profiles.id),
	(SELECT jsonb_agg(jsonb_build_object('area', e.area, 'reason', e.reason, 'ended_at', e.ended_at)
		ORDER BY e.ended_at DESC) FROM goal_ends e WHERE e.profile_id = profiles.id)`

func scanProfile(row pgx.Row) (Profile, error) {
	var p Profile
	var deactivatedAt, deletionDue *time.Time
	err := row.Scan(&p.ID, &p.Owner, &p.Pseudonym, &p.Avatar, &p.AgeCategory, &p.Country, &p.VoicingEnabled,
		&p.VoicingSpeed, &p.InterfaceLanguage, &p.Grade, &p.HintMode, &p.AnswerByTap, &p.WorkStorage, &p.AgeStatedOn,
		&p.WorkStorageGiver, &deactivatedAt, &deletionDue, &p.Goal, &p.GoalEnds)
	p.Deactivation = deactivation(deactivatedAt, deletionDue)
	return p, err
}

// CreateOwnerProfile makes the owner's profile in tx, of the category adult by
// the owner's statement, with its consent: confirmed now, given by that
// statement, and the row of its skill state. The date the age was given is the
// date of the statement, and every date is by UTC, as TouchProfile writes it.
// The account has one owner's profile: a second is ErrProfileExists.
func CreateOwnerProfile(ctx context.Context, tx pgx.Tx, accountID string, p Profile) (Profile, error) {
	p.Owner, p.AgeCategory = true, "adult"
	created, err := scanProfile(tx.QueryRow(ctx, `INSERT INTO profiles (account_id, owner, pseudonym, avatar,
			age_category, country, age_stated_on, voicing_enabled, voicing_speed, interface_language, grade, hint_mode,
			answer_by_tap, active_on)
		SELECT $1, true, $2, $3, 'adult', $4, (adult_stated_at AT TIME ZONE 'UTC')::date, $5, $6, $7, $8, $9, $10,
			(now() AT TIME ZONE 'UTC')::date
		FROM accounts WHERE id = $1
		RETURNING `+profileColumns,
		accountID, p.Pseudonym, p.Avatar, p.Country, p.VoicingEnabled, p.VoicingSpeed,
		p.InterfaceLanguage, p.Grade, hintModeOr(p.HintMode), p.AnswerByTap))
	var pgErr *pgconn.PgError
	switch {
	case errors.As(err, &pgErr) && pgErr.Code == uniqueViolation && pgErr.ConstraintName == "profiles_one_owner":
		return Profile{}, ErrProfileExists
	case errors.Is(err, pgx.ErrNoRows):
		return Profile{}, ErrNoAccount
	case err != nil:
		return Profile{}, fmt.Errorf("store: create the owner's profile: %w", err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO consents (account_id, profile_id, subject, state, age_category, country,
			method, confirmed_at, giver)
		VALUES ($1, $2, 'adult', 'confirmed', 'adult', $3, $4, now(), 'owner')`,
		accountID, created.ID, created.Country, ConsentByOwnerStatement); err != nil {
		return Profile{}, fmt.Errorf("store: record the owner's consent: %w", err)
	}
	if err := startSkillState(ctx, tx, created.ID); err != nil {
		return Profile{}, err
	}
	return created, nil
}

// startSkillState makes the row of the profile's cache of the skill state, with
// the profile: empty and at number 0, so that the first evidence of the profile
// has a row to lock.
func startSkillState(ctx context.Context, tx pgx.Tx, profileID string) error {
	if _, err := tx.Exec(ctx, `INSERT INTO skill_states (profile_id) VALUES ($1)`, profileID); err != nil {
		return fmt.Errorf("store: start the skill state: %w", err)
	}
	return nil
}

// ProfileFor is the account's profile, held FOR UPDATE in tx for a change, or
// ErrNoProfile.
func ProfileFor(ctx context.Context, tx pgx.Tx, accountID, profileID string) (Profile, error) {
	p, err := scanProfile(tx.QueryRow(ctx, `SELECT `+profileColumns+` FROM profiles
		WHERE id = $1 AND account_id = $2 FOR UPDATE`, profileID, accountID))
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return Profile{}, ErrNoProfile
	case err != nil:
		return Profile{}, fmt.Errorf("store: hold the profile: %w", err)
	}
	return p, nil
}

// HoldProfile holds the account's profile FOR NO KEY UPDATE in tx, or is
// ErrNoProfile: what a write takes before the profile's consent, so that it
// holds the two rows in the order of the deletion of a profile, which takes the
// profile FOR UPDATE and reaches the consent by the cascade, and the two wait
// rather than deadlock. NO KEY UPDATE is the lock an UPDATE of the row takes
// anyway, and it lets a row that references the profile be written.
func HoldProfile(ctx context.Context, tx pgx.Tx, accountID, profileID string) error {
	var id string
	err := tx.QueryRow(ctx, `SELECT id FROM profiles WHERE id = $1 AND account_id = $2 FOR NO KEY UPDATE`,
		profileID, accountID).Scan(&id)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return ErrNoProfile
	case err != nil:
		return fmt.Errorf("store: hold the profile: %w", err)
	}
	return nil
}

// HintModeShowWhere is the hint mode of a new profile.
const HintModeShowWhere = "show_where"

// hintModeOr is a hint mode to write, "Show where" when none is set.
func hintModeOr(mode string) string {
	if mode == "" {
		return HintModeShowWhere
	}
	return mode
}

// WriteProfile writes the settings of p, the profile ProfileFor held: what an
// adult changes, and nothing the profile was created with.
func WriteProfile(ctx context.Context, tx pgx.Tx, p Profile) error {
	_, err := tx.Exec(ctx, `UPDATE profiles SET pseudonym = $2, avatar = $3, voicing_enabled = $4, voicing_speed = $5,
			interface_language = $6, grade = $7, hint_mode = $8, answer_by_tap = $9
		WHERE id = $1`,
		p.ID, p.Pseudonym, p.Avatar, p.VoicingEnabled, p.VoicingSpeed, p.InterfaceLanguage, p.Grade, p.HintMode,
		p.AnswerByTap)
	if err != nil {
		return fmt.Errorf("store: write the profile: %w", err)
	}
	return nil
}

// TouchProfile writes today, by UTC, as the date of the profile's last
// activity, once a day at most: the date a profile is deleted by after 12 months
// with none (П-9), as TouchAccount writes the account's.
func TouchProfile(ctx context.Context, db Querier, profileID string) error {
	_, err := db.Exec(ctx, `UPDATE profiles SET active_on = (now() AT TIME ZONE 'UTC')::date
		WHERE id = $1 AND active_on IS DISTINCT FROM (now() AT TIME ZONE 'UTC')::date`, profileID)
	if err != nil {
		return fmt.Errorf("store: touch the profile: %w", err)
	}
	return nil
}

// HasOwnerProfile says whether the account has the owner's profile.
func HasOwnerProfile(ctx context.Context, tx pgx.Tx, accountID string) (bool, error) {
	var has bool
	err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM profiles WHERE account_id = $1 AND owner)`, accountID).Scan(&has)
	if err != nil {
		return false, fmt.Errorf("store: find the owner's profile: %w", err)
	}
	return has, nil
}
