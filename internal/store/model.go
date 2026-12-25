package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// Mark is what the cache of a profile's skill state was computed on: the
// version of learner-model, the release of modules, the window of the format's
// versions, and the number of the last stop of a task, 0 before any. An empty
// field but the last is a cache never written.
type Mark struct {
	LearnerModel string
	Release      string
	Window       string
	Stops        int64
}

// SkillState is a profile's row of the cache of the skill state: the state as
// learner-model's codec gives it, empty while it was never written, its mark,
// and the number of the last evidence it holds.
type SkillState struct {
	State   []byte
	Mark    Mark
	LastSeq int64
}

// HoldSkillState holds the profile's row of the cache FOR UPDATE in tx, so that
// the evidence of one profile is numbered and folded one piece after another.
// The profile's own row is held FOR KEY SHARE first, as the rows of the journal
// that the caller then adds refer to it: a deletion of the profile, which takes
// it FOR UPDATE before its cascade reaches the cache, waits, rather than
// locking the two rows in the other order. A profile may have no row of the
// cache, so the row is made first, empty, when it is not there; a profile gone
// is ErrNoProfile.
func HoldSkillState(ctx context.Context, tx pgx.Tx, profileID string) (SkillState, error) {
	var id string
	err := tx.QueryRow(ctx, `SELECT id FROM profiles WHERE id = $1 FOR KEY SHARE`, profileID).Scan(&id)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return SkillState{}, ErrNoProfile
	case err != nil:
		return SkillState{}, fmt.Errorf("store: hold the profile: %w", err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO skill_states (profile_id) VALUES ($1) ON CONFLICT DO NOTHING`, profileID); err != nil {
		return SkillState{}, fmt.Errorf("store: start the skill state: %w", err)
	}
	s, err := scanSkillState(tx.QueryRow(ctx, `SELECT state, learner_model_version, modules_release, format_window, stops, last_seq
		FROM skill_states WHERE profile_id = $1 FOR UPDATE`, profileID))
	if err != nil {
		return SkillState{}, fmt.Errorf("store: hold the skill state: %w", err)
	}
	return s, nil
}

// SkillStateOf reads the profile's row of the cache as it is, with no lock and
// no row made: a profile with none has the cache never written. A look that
// writes nothing reads it so, in a snapshot.
func SkillStateOf(ctx context.Context, db Querier, profileID string) (SkillState, error) {
	s, err := scanSkillState(db.QueryRow(ctx, `SELECT state, learner_model_version, modules_release, format_window, stops, last_seq
		FROM skill_states WHERE profile_id = $1`, profileID))
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return SkillState{}, nil
	case err != nil:
		return SkillState{}, fmt.Errorf("store: read the skill state: %w", err)
	}
	return s, nil
}

func scanSkillState(row pgx.Row) (SkillState, error) {
	var s SkillState
	var learnerModel, release, window *string
	if err := row.Scan(&s.State, &learnerModel, &release, &window, &s.Mark.Stops, &s.LastSeq); err != nil {
		return SkillState{}, err
	}
	s.Mark.LearnerModel, s.Mark.Release, s.Mark.Window = deref(learnerModel), deref(release), deref(window)
	return s, nil
}

// WriteSkillState writes the profile's cache: its state, the mark it was
// computed on and the number of the last evidence it holds.
func WriteSkillState(ctx context.Context, tx pgx.Tx, profileID string, s SkillState) error {
	if _, err := tx.Exec(ctx, `UPDATE skill_states SET state = $2, learner_model_version = $3, modules_release = $4,
		format_window = $5, stops = $6, last_seq = $7 WHERE profile_id = $1`,
		profileID, s.State, s.Mark.LearnerModel, s.Mark.Release, s.Mark.Window, s.Mark.Stops, s.LastSeq); err != nil {
		return fmt.Errorf("store: write the skill state: %w", err)
	}
	return nil
}

// Owed is a closed attempt whose evidence is not in the journal yet, with what
// its evidence is built of: what it was of, how it closed, its last action, the
// techniques given on request, whether a hint asked for gave the
// task's leading question, how many times "explain differently" was asked for,
// how many rungs "More hint" raised,
// whether the solution of its task reached the device before it began, and its
// submissions, in order.
type Owed struct {
	ID                  string
	PackageDigest       string
	ModuleID            string
	ModuleVersion       string
	TaskID              string
	Instance            *int
	CloseReason         string
	WrongAnswers        int
	LastActionAt        time.Time
	RequestedTechniques bool
	LeadingQuestion     bool
	ExplainedAgain      int
	RungsRaised         int
	SolutionSeenBefore  bool
	// Answers is the answers of the submissions, and Observed says of each whether
	// it keeps an observation of what AI read.
	Answers  [][]byte
	Observed []bool
}

// givesEvidence is the attempts a of a module that give evidence: closed
// correct, with the solution shown, unchecked or with its answers used up; or left, abandoned or not
// suitable with wrong answers, since one with none gives no evidence. Nor does
// an attempt that grown-up mode acted on, whose work may be the grown-up's.
const givesEvidence = `a.closed_at IS NOT NULL AND a.grown_up_at IS NULL
	AND (a.close_reason IN ('correct', 'solution_shown', 'unchecked', 'answers_used_up')
		OR (a.close_reason IN ('left', 'abandoned', 'not_suitable') AND a.wrong_answers > 0))`

// owedWhere is the closed attempts that owe their evidence, on the packages of
// the parameter digests: those that give evidence and have none in the journal.
func owedWhere(digests string) string {
	return givesEvidence + ` AND a.package_digest = ANY(` + digests + `::text[])
	AND NOT EXISTS (SELECT 1 FROM evidence e WHERE e.attempt_id = a.id)`
}

// OwedAttempts is the profile's attempts that owe their evidence, on the
// packages digests names — those the image holds: one whose package left the
// image gives none, as its evidence is built from the package —, in the order
// they closed.
func OwedAttempts(ctx context.Context, tx pgx.Tx, profileID string, digests []string) ([]Owed, error) {
	rows, err := tx.Query(ctx, `SELECT a.id, a.package_digest, a.module_id, a.module_version, a.task_id, a.instance, a.close_reason,
			a.wrong_answers, a.last_action_at, a.requested_techniques_at IS NOT NULL,
			a.leading_question_at IS NOT NULL,
			(SELECT count(*) FROM attempt_rungs r WHERE r.profile_id = a.profile_id AND r.attempt_id = a.id
				AND r.explained_at IS NOT NULL),
			a.rungs_raised,
			EXISTS (SELECT 1 FROM attempts p WHERE p.profile_id = a.profile_id AND p.module_id = a.module_id
				AND p.task_id = a.task_id AND p.close_reason IN ('correct', 'solution_shown')
				AND p.closed_at <= a.started_at),
			ARRAY(SELECT s.answer FROM submissions s WHERE s.profile_id = a.profile_id AND s.attempt_id = a.id
				ORDER BY s.number),
			ARRAY(SELECT s.observation IS NOT NULL FROM submissions s WHERE s.profile_id = a.profile_id
				AND s.attempt_id = a.id ORDER BY s.number)
		FROM attempts a WHERE a.profile_id = $1 AND `+owedWhere("$2")+` ORDER BY a.closed_at, a.id`, profileID, digests)
	if err != nil {
		return nil, fmt.Errorf("store: read the attempts that owe evidence: %w", err)
	}
	owed, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Owed, error) {
		var o Owed
		err := row.Scan(&o.ID, &o.PackageDigest, &o.ModuleID, &o.ModuleVersion, &o.TaskID, &o.Instance, &o.CloseReason, &o.WrongAnswers,
			&o.LastActionAt, &o.RequestedTechniques, &o.LeadingQuestion, &o.ExplainedAgain, &o.RungsRaised, &o.SolutionSeenBefore,
			&o.Answers, &o.Observed)
		return o, err
	})
	if err != nil {
		return nil, fmt.Errorf("store: read the attempts that owe evidence: %w", err)
	}
	return owed, nil
}

// ProfilesOwingEvidence is up to n of the profiles with an attempt that owes its
// evidence, on the packages digests names, by ID after the ID after, for the
// daily job.
func ProfilesOwingEvidence(ctx context.Context, db Lister, digests []string, after string, n int) ([]string, error) {
	// By the uuid itself, as the index of the attempts of a profile orders them.
	rows, err := db.Query(ctx, `SELECT DISTINCT a.profile_id FROM attempts a
		WHERE ($2 = '' OR a.profile_id > $2::uuid) AND `+owedWhere("$1")+` ORDER BY a.profile_id LIMIT $3`,
		digests, after, n)
	if err != nil {
		return nil, fmt.Errorf("store: read the profiles that owe evidence: %w", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("store: read the profiles that owe evidence: %w", err)
	}
	return ids, nil
}

// Entry is a row of a profile's journal of evidence: its number, its attempt,
// the package and the module of the attempt, the module's version and the task
// by its local ID, when the attempt closed, whether it is a goal set, and the
// evidence as learner-model's codec gives it. A row of an adult's correction of
// a module's level has no attempt, AttemptID, ModuleVersion and TaskID empty and
// ClosedAt zero, and its package is that of the module's current version when
// the level was set. A goal set has no attempt, no package and no module, all
// empty, and GoalSet true.
type Entry struct {
	Seq           int64
	AttemptID     string
	PackageDigest string
	ModuleID      string
	ModuleVersion string
	TaskID        string
	ClosedAt      time.Time
	GoalSet       bool
	Evidence      []byte
}

// Journal is the profile's journal of evidence after the number after, in order.
func Journal(ctx context.Context, db Lister, profileID string, after int64) ([]Entry, error) {
	rows, err := db.Query(ctx, `SELECT e.seq, coalesce(e.attempt_id::text, ''), coalesce(e.package_digest, ''),
			coalesce(e.module_id, ''), coalesce(a.module_version, ''), coalesce(a.task_id, ''), a.closed_at, e.goal_set_id IS NOT NULL, e.evidence
		FROM evidence e LEFT JOIN attempts a ON a.profile_id = e.profile_id AND a.id = e.attempt_id
		WHERE e.profile_id = $1 AND e.seq > $2 ORDER BY e.seq`, profileID, after)
	if err != nil {
		return nil, fmt.Errorf("store: read the journal: %w", err)
	}
	entries, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Entry, error) {
		var e Entry
		var closed *time.Time
		err := row.Scan(&e.Seq, &e.AttemptID, &e.PackageDigest, &e.ModuleID, &e.ModuleVersion, &e.TaskID, &closed, &e.GoalSet, &e.Evidence)
		if closed != nil {
			e.ClosedAt = *closed
		}
		return e, err
	})
	if err != nil {
		return nil, fmt.Errorf("store: read the journal: %w", err)
	}
	return entries, nil
}

// JournalModules is the modules of the profile's journal, by ID; a goal set is
// of none.
func JournalModules(ctx context.Context, tx pgx.Tx, profileID string) ([]string, error) {
	rows, err := tx.Query(ctx, `SELECT DISTINCT module_id FROM evidence WHERE profile_id = $1 AND module_id IS NOT NULL
		ORDER BY module_id`, profileID)
	if err != nil {
		return nil, fmt.Errorf("store: read the modules of the journal: %w", err)
	}
	modules, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("store: read the modules of the journal: %w", err)
	}
	return modules, nil
}

// AppendEvidence adds the evidence of the profile's attempt to its journal at
// at, under the number after the journal's last, and gives the number. The
// caller holds the profile's row of the cache, which orders the numbers.
func AppendEvidence(ctx context.Context, tx pgx.Tx, profileID string, o Owed, evidence []byte, at time.Time) (int64, error) {
	var seq int64
	if err := tx.QueryRow(ctx, `INSERT INTO evidence (profile_id, seq, attempt_id, package_digest, module_id, recorded_at, evidence)
		SELECT $1, coalesce(max(seq), 0) + 1, $2, $3, $4, $5, $6 FROM evidence WHERE profile_id = $1
		RETURNING seq`, profileID, o.ID, o.PackageDigest, o.ModuleID, at, evidence).Scan(&seq); err != nil {
		return 0, fmt.Errorf("store: append the evidence: %w", err)
	}
	return seq, nil
}

// AppendCorrection adds an adult's correction of the level of the profile's
// module to its journal at at, under an ID of its own and the number after the
// journal's last, and gives the number: evidence, as learner-model's codec
// gives it, of no attempt, on the package of the module's current version. The
// caller holds the profile's row of the cache, as for AppendEvidence.
func AppendCorrection(ctx context.Context, tx pgx.Tx, profileID, packageDigest, moduleID string, evidence []byte, at time.Time) (int64, error) {
	var seq int64
	if err := tx.QueryRow(ctx, `INSERT INTO evidence (profile_id, seq, correction_id, package_digest, module_id, recorded_at, evidence)
		SELECT $1, coalesce(max(seq), 0) + 1, gen_random_uuid(), $2, $3, $4, $5 FROM evidence WHERE profile_id = $1
		RETURNING seq`, profileID, packageDigest, moduleID, at, evidence).Scan(&seq); err != nil {
		return 0, fmt.Errorf("store: append the correction: %w", err)
	}
	return seq, nil
}

// AppendGoalSet adds a goal for the tutor set to the profile's journal at at,
// under an ID of its own and the number after the journal's last, and gives the
// number: evidence, as learner-model's codec gives its GoalSet, of no attempt,
// no module and no package. The caller holds the profile's row of the cache, as
// for AppendEvidence.
func AppendGoalSet(ctx context.Context, tx pgx.Tx, profileID string, evidence []byte, at time.Time) (int64, error) {
	var seq int64
	if err := tx.QueryRow(ctx, `INSERT INTO evidence (profile_id, seq, goal_set_id, recorded_at, evidence)
		SELECT $1, coalesce(max(seq), 0) + 1, gen_random_uuid(), $2, $3 FROM evidence WHERE profile_id = $1
		RETURNING seq`, profileID, at, evidence).Scan(&seq); err != nil {
		return 0, fmt.Errorf("store: append the goal set: %w", err)
	}
	return seq, nil
}

// Correction is a correction of a module's level in a profile's journal: the
// module and the evidence, as learner-model's codec gives it.
type Correction struct {
	ModuleID string
	Evidence []byte
}

// Corrections is the corrections of the level of the module of the profile's
// journal, or with module empty of every module, connected or not since, in the
// order of the modules' IDs byte by byte and of the journal.
func Corrections(ctx context.Context, db Lister, profileID, module string) ([]Correction, error) {
	rows, err := db.Query(ctx, `SELECT module_id, evidence FROM evidence
		WHERE profile_id = $1 AND correction_id IS NOT NULL AND ($2 = '' OR module_id = $2)
		ORDER BY module_id COLLATE "C", seq`, profileID, module)
	if err != nil {
		return nil, fmt.Errorf("store: read the corrections: %w", err)
	}
	out, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Correction, error) {
		var c Correction
		err := row.Scan(&c.ModuleID, &c.Evidence)
		return c, err
	})
	if err != nil {
		return nil, fmt.Errorf("store: read the corrections: %w", err)
	}
	return out, nil
}

// ProfileGrade is the profile's school grade, nil when it names none.
func ProfileGrade(ctx context.Context, db Querier, profileID string) (*int, error) {
	var grade *int
	err := db.QueryRow(ctx, `SELECT grade FROM profiles WHERE id = $1`, profileID).Scan(&grade)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil, ErrNoProfile
	case err != nil:
		return nil, fmt.Errorf("store: read the grade: %w", err)
	}
	return grade, nil
}

// ProfileCreated is when the profile was created.
func ProfileCreated(ctx context.Context, db Querier, profileID string) (time.Time, error) {
	var at time.Time
	err := db.QueryRow(ctx, `SELECT created_at FROM profiles WHERE id = $1`, profileID).Scan(&at)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return time.Time{}, ErrNoProfile
	case err != nil:
		return time.Time{}, fmt.Errorf("store: read when the profile was created: %w", err)
	}
	return at, nil
}
