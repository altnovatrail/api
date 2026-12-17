package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/altnovatrail/api/internal/consentage"
)

// foreignKeyViolation is the SQLSTATE of a row that refers to one that is gone.
const foreignKeyViolation = "23503"

// ConnectedModule is a module connected to a profile: its ID and when it was
// connected, with no version, its task skill, empty while the tutor chooses,
// and, of a module solved on the sheet, the local IDs of the tasks the learner
// has solved, an attempt of each closed correct, on any version, in the order
// of their bytes.
type ConnectedModule struct {
	ModuleID    string
	ConnectedAt time.Time
	TaskSkill   string
	SheetSolved []string
}

// Learner is what a learning request reads of its profile, in one query: the
// age category, by which a module's audience suits it, and whether its consent
// is confirmed and awaits no other: a profile has one consent at most, which a
// learner who consents themselves, or whose age was given again, waits for, and
// a parent's awaits the learner's own once they reached the age of digital
// consent of their country.
type Learner struct {
	AgeCategory string
	Consented   bool
	// Country and Applied are the country of the learner and the age of digital
	// consent their category was given by, by which their age may be asked again.
	Country string
	Applied int
}

// LearnerOf is the learner of the account's profile; ErrNoProfile when the
// account has no such profile.
func LearnerOf(ctx context.Context, db Querier, accountID, profileID string) (Learner, error) {
	var l Learner
	err := db.QueryRow(ctx, `SELECT p.age_category, p.country,
			coalesce(c.state = 'confirmed' AND NOT (c.giver = $3 AND c.age_category = $4), false), coalesce(c.applied, 0)
		FROM profiles p LEFT JOIN consents c ON c.profile_id = p.id
		WHERE p.id = $1 AND p.account_id = $2`, profileID, accountID, GiverParent, consentage.FromConsentTo18).Scan(&l.AgeCategory, &l.Country, &l.Consented, &l.Applied)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return Learner{}, ErrNoProfile
	case err != nil:
		return Learner{}, fmt.Errorf("store: read the learner: %w", err)
	}
	return l, nil
}

// ConnectModule connects the module to the profile, now; a module connected
// already keeps the time it was connected. A profile that is gone is
// ErrNoProfile: the row refers to it.
func ConnectModule(ctx context.Context, db Querier, profileID, moduleID string) error {
	_, err := db.Exec(ctx, `INSERT INTO connected_modules (profile_id, module_id) VALUES ($1, $2)
		ON CONFLICT DO NOTHING`, profileID, moduleID)
	var pgErr *pgconn.PgError
	switch {
	case errors.As(err, &pgErr) && pgErr.Code == foreignKeyViolation:
		return ErrNoProfile
	case err != nil:
		return fmt.Errorf("store: connect the module: %w", err)
	}
	return nil
}

// DisconnectModule disconnects the module from the profile; a module not
// connected changes nothing.
func DisconnectModule(ctx context.Context, db Querier, profileID, moduleID string) error {
	if _, err := db.Exec(ctx, `DELETE FROM connected_modules WHERE profile_id = $1 AND module_id = $2`,
		profileID, moduleID); err != nil {
		return fmt.Errorf("store: disconnect the module: %w", err)
	}
	return nil
}

// ConnectedModules is the modules connected to the profile, in the order they
// were connected, and by ID among those connected at one time.
func ConnectedModules(ctx context.Context, db Lister, profileID string) ([]ConnectedModule, error) {
	rows, err := db.Query(ctx, `SELECT c.module_id, c.connected_at, coalesce(c.task_skill, ''),
			ARRAY(SELECT DISTINCT a.sheet_task COLLATE "C" FROM attempts a WHERE a.profile_id = c.profile_id
				AND a.sheet_module = c.module_id AND a.close_reason = 'correct' ORDER BY 1)
		FROM connected_modules c WHERE c.profile_id = $1 ORDER BY c.connected_at, c.module_id COLLATE "C"`, profileID)
	if err != nil {
		return nil, fmt.Errorf("store: read the connected modules: %w", err)
	}
	modules, err := pgx.CollectRows(rows, pgx.RowToStructByPos[ConnectedModule])
	if err != nil {
		return nil, fmt.Errorf("store: read the connected modules: %w", err)
	}
	return modules, nil
}

// SetTaskSkill sets the task skill of the module connected to the profile,
// empty to give the choice back to the tutor; a module not connected is
// ErrNotFound.
func SetTaskSkill(ctx context.Context, db Querier, profileID, moduleID, skill string) error {
	tag, err := db.Exec(ctx, `UPDATE connected_modules SET task_skill = nullif($3, '') WHERE profile_id = $1 AND module_id = $2`,
		profileID, moduleID, skill)
	switch {
	case err != nil:
		return fmt.Errorf("store: set the task skill: %w", err)
	case tag.RowsAffected() == 0:
		return ErrNotFound
	}
	return nil
}

// ModuleConnected says whether the module is connected to the profile.
func ModuleConnected(ctx context.Context, db Querier, profileID, moduleID string) (bool, error) {
	var connected bool
	err := db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM connected_modules WHERE profile_id = $1 AND module_id = $2)`,
		profileID, moduleID).Scan(&connected)
	if err != nil {
		return false, fmt.Errorf("store: read the connection of the module: %w", err)
	}
	return connected, nil
}
