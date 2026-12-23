package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/altnovatrail/api/internal/consentage"
)

// Who gives a consent: the owner of the account, of their own profile; a
// parent, by the owner's mark under parent-consent; or the learner, from the age
// of digital consent of their country.
const (
	GiverOwner   = "owner"
	GiverParent  = "parent"
	GiverLearner = "learner"
)

// How a consent was given, as its record and a child's minimal record keep it:
// by the owner's statement — of their own profile, that they are 18 or older,
// dated with the account; of a parent's consent, the mark under
// parent-consent —, or by the learner's own consent.
const (
	ConsentByOwnerStatement = "owner_statement"
	ConsentByLearner        = "own_consent"
)

// NewConsent is a consent for a child as it is asked for: the category of the
// learner, the country, the age of the country it was given by, who gives it,
// and, for a parent's, the version of parent-consent.
type NewConsent struct {
	AgeCategory string
	Country     string
	Applied     int
	Giver       string
	TextVersion *int32
}

// AskChildConsent records a consent for a child under the account, with no
// pseudonym, no other field of the profile, and not the age in years: a
// parent's confirmed at once, by the owner's statement; the learner's waiting
// for them.
func AskChildConsent(ctx context.Context, tx pgx.Tx, accountID string, c NewConsent) (ChildConsent, error) {
	out := ChildConsent{AgeCategory: c.AgeCategory, Country: c.Country, State: ConsentWaiting, Giver: c.Giver,
		Applied: c.Applied}
	if c.Giver == GiverParent {
		out.State, out.Method = ConsentConfirmed, ConsentByOwnerStatement
	}
	if err := tx.QueryRow(ctx, `INSERT INTO consents (account_id, subject, state, confirmed_at, method, age_category,
			country, giver, applied, text_version)
		VALUES ($1, 'child', $2, CASE WHEN $2 = 'confirmed' THEN now() END, nullif($3, ''), $4, $5, $6, $7, $8)
		RETURNING id`,
		accountID, out.State, out.Method, c.AgeCategory, c.Country, c.Giver, c.Applied, c.TextVersion).Scan(&out.ID); err != nil {
		return ChildConsent{}, fmt.Errorf("store: record the consent: %w", err)
	}
	return out, nil
}

// consentColumns are the columns of a Consent, in scanConsent's order.
const consentColumns = `id, age_category, country, state, profile_id, giver, coalesce(method, ''), coalesce(applied, 0),
	coalesce(text_version, 0), EXISTS (SELECT 1 FROM consent_answers a WHERE a.profile_id = consents.profile_id
		AND NOT a.consented AND a.answered_at > consents.confirmed_at)`

func scanConsent(row pgx.Row) (Consent, error) {
	var c Consent
	var profileID *string
	err := row.Scan(&c.ID, &c.AgeCategory, &c.Country, &c.State, &profileID, &c.Giver, &c.Method, &c.Applied,
		&c.TextVersion, &c.Refused)
	if profileID != nil {
		c.ProfileID = *profileID
	}
	return c, err
}

// consentOf is the one consent the query gives, held FOR UPDATE, or
// ErrNoConsent.
func consentOf(ctx context.Context, tx pgx.Tx, sql string, args ...any) (Consent, error) {
	c, err := scanConsent(tx.QueryRow(ctx, `SELECT `+consentColumns+` FROM consents WHERE `+sql+` FOR UPDATE`, args...))
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return Consent{}, ErrNoConsent
	case err != nil:
		return Consent{}, fmt.Errorf("store: hold the consent: %w", err)
	}
	return c, nil
}

// ConsentOfProfile is the consent of the account's profile, held FOR UPDATE in
// tx, or ErrNoConsent.
func ConsentOfProfile(ctx context.Context, tx pgx.Tx, accountID, profileID string) (Consent, error) {
	return consentOf(ctx, tx, `account_id = $1 AND profile_id = $2`, accountID, profileID)
}

// CancelChildConsent takes back the account's consent for a child with no
// profile, and says whether there was one: one that waits is erased; one
// confirmed leaves its minimal record for its term. Neither counts toward the
// limit after.
func CancelChildConsent(ctx context.Context, tx pgx.Tx, accountID, consentID string) (bool, error) {
	if _, err := tx.Exec(ctx, fmt.Sprintf(minimalRecords, `id = $1 AND account_id = $2 AND profile_id IS NULL`),
		consentID, accountID); err != nil {
		return false, fmt.Errorf("store: keep the consent's record: %w", err)
	}
	tag, err := tx.Exec(ctx, `DELETE FROM consents WHERE id = $1 AND account_id = $2 AND subject = 'child'
		AND profile_id IS NULL`, consentID, accountID)
	if err != nil {
		return false, fmt.Errorf("store: take back the consent: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

// AwaitsOwn says whether the consent is a parent's that stands for a learner
// who reached the age of digital consent of their country: their profile waits
// for their own consent, which takes its place, or for its withdrawal, which
// deletes the profile. No other consent of a parent is of that category.
func (c ChildConsent) AwaitsOwn() bool {
	return c.Giver == GiverParent && c.State == ConsentConfirmed && c.AgeCategory == consentage.FromConsentTo18
}

// GiveOwnConsent gives the learner's own consent of the profile c is the
// consent of, held, to the version of teen-consent, and says whether the
// profile waited for it: the learner's consent that waits is confirmed; a
// parent's that awaits the learner's own gives way to it, a consent of its own
// confirmed at once, as RestateAge replaces one.
func GiveOwnConsent(ctx context.Context, tx pgx.Tx, c Consent, textVersion *int32) (bool, error) {
	if c.AwaitsOwn() {
		err := replaceConsent(ctx, tx, c, Restated{AgeCategory: c.AgeCategory, Country: c.Country, Applied: c.Applied,
			Giver: GiverLearner, TextVersion: textVersion}, ConsentConfirmed, ConsentByLearner)
		return err == nil, err
	}
	tag, err := tx.Exec(ctx, `UPDATE consents SET state = 'confirmed', confirmed_at = now(), method = $2, text_version = $3
		WHERE id = $1 AND giver = 'learner' AND state = 'waiting'`, c.ID, ConsentByLearner, textVersion)
	if err != nil {
		return false, fmt.Errorf("store: give the consent: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

// Restated is what a profile's age given again sets: the category and the
// country, the age of the country it was given by, and the consent it needs
// after — the one it has, kept, or a new one: the learner's, which waits, or a
// parent's, given at once by the owner's statement or waiting for it.
type Restated struct {
	AgeCategory string
	Country     string
	Applied     int
	// Giver is who gives the consent the profile needs after; empty keeps the
	// one it has.
	Giver string
	// Stated is a parent's consent given at once, by the owner's mark.
	Stated      bool
	TextVersion *int32
}

// RestateAge writes the age given again of the profile c is the consent of,
// held: its category, country and the day the age was given, today; and, when
// r names a new giver, a new consent in the place of c.
func RestateAge(ctx context.Context, tx pgx.Tx, c Consent, r Restated) error {
	if _, err := tx.Exec(ctx, `UPDATE profiles SET age_category = $2, country = $3,
		age_stated_on = (now() AT TIME ZONE 'UTC')::date WHERE id = $1`, c.ProfileID, r.AgeCategory, r.Country); err != nil {
		return fmt.Errorf("store: give the age again: %w", err)
	}
	if r.Giver == "" {
		if _, err := tx.Exec(ctx, `UPDATE consents SET age_category = $2, country = $3, applied = nullif($4, 0) WHERE id = $1`,
			c.ID, r.AgeCategory, r.Country, r.Applied); err != nil {
			return fmt.Errorf("store: write the consent: %w", err)
		}
		return nil
	}
	state, method := ConsentWaiting, ""
	if r.Giver == GiverParent && r.Stated {
		state, method = ConsentConfirmed, ConsentByOwnerStatement
	}
	return replaceConsent(ctx, tx, c, r, state, method)
}

// replaceConsent puts in the place of the profile's consent c a new one of r's
// giver, category, country and text, in the state and by the method given.
func replaceConsent(ctx context.Context, tx pgx.Tx, c Consent, r Restated, state, method string) error {
	// The consent before goes as a deletion takes it: its minimal record, when it
	// was confirmed. The new one is a consent of its own, with an ID of its own,
	// that its minimal record is kept by. While the profile lives, the one before
	// stays with its version among its answers.
	if _, err := tx.Exec(ctx, fmt.Sprintf(minimalRecords, `id = $1`), c.ID); err != nil {
		return fmt.Errorf("store: keep the consent's record: %w", err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO consent_answers (profile_id, giver, text_version, consented, answered_at)
		SELECT profile_id, giver, text_version, true, confirmed_at FROM consents
		WHERE id = $1 AND state = 'confirmed' AND profile_id IS NOT NULL`, c.ID); err != nil {
		return fmt.Errorf("store: keep the consent before: %w", err)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM consents WHERE id = $1`, c.ID); err != nil {
		return fmt.Errorf("store: take the consent before away: %w", err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO consents (account_id, profile_id, subject, state, confirmed_at, method,
			age_category, country, giver, applied, text_version)
		SELECT account_id, id, 'child', $6, CASE WHEN $6 = 'confirmed' THEN now() END, nullif($7, ''), $2, $3, $5,
			nullif($4, 0), $8
		FROM profiles WHERE id = $1`,
		c.ProfileID, r.AgeCategory, r.Country, r.Applied, r.Giver, state, method, r.TextVersion); err != nil {
		return fmt.Errorf("store: ask the new consent: %w", err)
	}
	return nil
}

// RenewConsent puts in the place of the profile's consent c, given and held, a
// new one of the same giver to the version of its text, given now.
func RenewConsent(ctx context.Context, tx pgx.Tx, c Consent, textVersion int32) error {
	method := ConsentByOwnerStatement
	if c.Giver == GiverLearner {
		method = ConsentByLearner
	}
	return replaceConsent(ctx, tx, c, Restated{AgeCategory: c.AgeCategory, Country: c.Country, Applied: c.Applied,
		Giver: c.Giver, TextVersion: &textVersion}, ConsentConfirmed, method)
}

// RefuseConsent records the parent's refusal, now, of the version of the text
// that the consent c, held, was asked anew for.
func RefuseConsent(ctx context.Context, tx pgx.Tx, c Consent, textVersion int32) error {
	if _, err := tx.Exec(ctx, `INSERT INTO consent_answers (profile_id, giver, text_version, consented, answered_at)
		VALUES ($1, $2, $3, false, now())`, c.ProfileID, c.Giver, textVersion); err != nil {
		return fmt.Errorf("store: record the refusal: %w", err)
	}
	return nil
}

// ConsentText is the text the profile's consent stands on and the version it
// was given to, 0 for none; empty for the owner's, and with no consent.
func ConsentText(ctx context.Context, db Querier, profileID string) (TextRef, error) {
	var giver string
	var ref TextRef
	err := db.QueryRow(ctx, `SELECT giver, coalesce(text_version, 0) FROM consents WHERE profile_id = $1`, profileID).
		Scan(&giver, &ref.Version)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return TextRef{}, nil
	case err != nil:
		return TextRef{}, fmt.Errorf("store: read the text of the consent: %w", err)
	}
	ref.ID = ChildConsent{Giver: giver}.TextID()
	return ref, nil
}

// OnSheet says whether the attempt is of the tasks of a module solved on the
// sheet, whose page is the module's and no photo.
func OnSheet(ctx context.Context, db Querier, profileID, attemptID string) (bool, error) {
	var sheet bool
	if err := db.QueryRow(ctx, `SELECT sheet_module IS NOT NULL FROM attempts WHERE id = $1 AND profile_id = $2`,
		attemptID, profileID).Scan(&sheet); err != nil {
		return false, fmt.Errorf("store: read the attempt's page: %w", err)
	}
	return sheet, nil
}

// WorkStorageOn is the open record of the storage of the profile's works: who
// gave its consent, and whether it is on.
func WorkStorageOn(ctx context.Context, tx pgx.Tx, profileID string) (giver string, on bool, err error) {
	err = tx.QueryRow(ctx, `SELECT giver FROM work_storage_consents WHERE profile_id = $1 AND off_at IS NULL
		ORDER BY on_at DESC LIMIT 1`, profileID).Scan(&giver)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return "", false, nil
	case err != nil:
		return "", false, fmt.Errorf("store: read the storage of works: %w", err)
	}
	return giver, true, nil
}

// SwitchWorkStorageOn switches the storage of the profile's works on at at, by
// the consent of giver to the version of storage-consent: a record of its own,
// in the place of an open one of another giver.
func SwitchWorkStorageOn(ctx context.Context, tx pgx.Tx, profileID, giver string, textVersion *int32, at time.Time) error {
	if _, err := tx.Exec(ctx, `UPDATE work_storage_consents SET off_at = $2 WHERE profile_id = $1 AND off_at IS NULL`,
		profileID, at); err != nil {
		return fmt.Errorf("store: close the record of the storage: %w", err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO work_storage_consents (profile_id, giver, text_version, on_at)
		VALUES ($1, $2, $3, $4)`, profileID, giver, textVersion, at); err != nil {
		return fmt.Errorf("store: record the storage: %w", err)
	}
	if _, err := tx.Exec(ctx, `UPDATE profiles SET work_storage = true WHERE id = $1`, profileID); err != nil {
		return fmt.Errorf("store: switch the storage on: %w", err)
	}
	return nil
}

// SwitchWorkStorageOff switches the storage of the profile's works off at at,
// records when, and erases every work the server keeps of the profile, in tx:
// one step. The works go after the profile's row is updated, which waits for a
// PutWork holding it FOR SHARE, unless tx waited for it before, at HoldProfile:
// the DELETE then sees the work that PutWork kept. In the other order the
// DELETE would lock the rows that PutWork waits to update while the UPDATE
// waits for PutWork.
func SwitchWorkStorageOff(ctx context.Context, tx pgx.Tx, profileID string, at time.Time) error {
	if _, err := tx.Exec(ctx, `UPDATE work_storage_consents SET off_at = $2 WHERE profile_id = $1 AND off_at IS NULL`,
		profileID, at); err != nil {
		return fmt.Errorf("store: record the storage off: %w", err)
	}
	if _, err := tx.Exec(ctx, `UPDATE profiles SET work_storage = false WHERE id = $1`, profileID); err != nil {
		return fmt.Errorf("store: switch the storage off: %w", err)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM works WHERE profile_id = $1`, profileID); err != nil {
		return fmt.Errorf("store: erase the works: %w", err)
	}
	return nil
}

// TextRef is a version of a legal text.
type TextRef struct {
	ID      string
	Version int32
}

// AcceptTexts records the texts the owner accepted, at at: with the account,
// and each new version after. A version accepted already keeps its time.
func AcceptTexts(ctx context.Context, tx pgx.Tx, accountID string, texts []TextRef, at time.Time) error {
	for _, t := range texts {
		if _, err := tx.Exec(ctx, `INSERT INTO account_texts (account_id, text_id, version, accepted_at)
			VALUES ($1, $2, $3, $4) ON CONFLICT DO NOTHING`, accountID, t.ID, t.Version, at); err != nil {
			return fmt.Errorf("store: record the texts accepted: %w", err)
		}
	}
	return nil
}

// Report is a problem report of an adult on a reply of the tutor: on an
// attempt, or, with the reply portrait_letter and no AttemptID, on the
// portrait's letter.
type Report struct {
	ID        string
	AttemptID string
	Reply     string
	Rung      *int16
	Words     string
	Kind      string
	Text      string
	CreatedAt time.Time
}

// WriteReport records the report of the account's profile, at its CreatedAt, and
// gives its ID.
func WriteReport(ctx context.Context, tx pgx.Tx, accountID, profileID string, r Report) (string, error) {
	var id string
	attemptID := &r.AttemptID
	if r.Reply == "portrait_letter" && r.AttemptID == "" {
		attemptID = nil
	}
	if err := tx.QueryRow(ctx, `INSERT INTO problem_reports (account_id, profile_id, attempt_id, reply, rung, words,
			kind, text, created_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9) RETURNING id`,
		accountID, profileID, attemptID, r.Reply, r.Rung, r.Words, r.Kind, r.Text, r.CreatedAt).Scan(&id); err != nil {
		return "", fmt.Errorf("store: record the report: %w", err)
	}
	return id, nil
}

// AttemptOfProfile says whether the attempt, open or closed, is the profile's.
func AttemptOfProfile(ctx context.Context, db Querier, profileID, attemptID string) (bool, error) {
	var there bool
	if err := db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM attempts WHERE id = $1 AND profile_id = $2)`,
		attemptID, profileID).Scan(&there); err != nil {
		return false, fmt.Errorf("store: find the attempt: %w", err)
	}
	return there, nil
}
