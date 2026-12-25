package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// NewChoice is an engine's choice as it is written: what it gives — a task, a
// lesson or nothing, with the outcome "not admitted" or none —, its reason
// code, the skills it handed out and the package it was made on, and the input
// a replay needs — the skill chosen on the skill map, the age category and the
// grade of the profile, whether the pool was limited to the tasks a tap checks,
// the versions, the release and the window, the number of the last stop of a
// task and that of the last evidence read, and the digests of the graphs —, with the close or the end of a run
// whose next it is, when it is one.
type NewChoice struct {
	Kind        string
	ModuleID    string
	TaskID      string
	LessonID    string
	NotAdmitted bool
	// Closed is why the AI that checks the tasks was closed, beside nothing to
	// give when it left a task out: a word of NothingCauses, with NextDay beside
	// the quota.
	Closed        string
	NextDay       *time.Time
	ReasonCode    int
	IssuedSkills  []string
	PackageDigest string
	MapSkill      string
	// ScopeModule is the module the choice was among: of its tasks alone, or the
	// module of a lesson the learner chose; empty among all the modules.
	ScopeModule   string
	AgeCategory   string
	Grade         *int
	PoolLimited   bool
	Mark          Mark
	EngineVersion string
	LastSeq       int64
	Digests       []string
	EngineDigests []string
	// AfterAttemptID and AfterLessonRunID name the close of an attempt or the end
	// of a run that gave the choice as what comes next.
	AfterAttemptID   *string
	AfterLessonRunID *string
	// GoalItem is the item of the goal a choice toward the goal leads to, as the
	// goal held it: beside the reason code 11 alone.
	GoalItem *GoalItem
	// AcrossChoices is the count of the choices across the modules the engine
	// got with a goal, AcrossChoices of the profile at the choice; none with no
	// goal, which reads no count.
	AcrossChoices *int64
}

// WriteChoice writes the profile's choice c, made at at, and gives its ID.
func WriteChoice(ctx context.Context, tx pgx.Tx, profileID string, c NewChoice, at time.Time) (string, error) {
	var id string
	err := tx.QueryRow(ctx, `INSERT INTO engine_choices (profile_id, kind, chosen_at, module_id, task_id, lesson_id,
			reason_code, issued_skills, package_digest, map_skill, age_category, grade, pool_limited, engine_version,
			learner_model_version, modules_release, format_window, last_seq, digests, engine_digests,
			after_attempt_id, after_lesson_run_id, not_admitted, nothing_cause, next_family_day, scope_module,
			goal_area, goal_skill, across_choices, stops)
		VALUES ($1, $2, $3, nullif($4, ''), nullif($5, ''), nullif($6, ''), $7, $8, nullif($9, ''), nullif($10, ''), $11, $12,
			$13, $14, $15, $16, $17, $18, $19, $20, $21, $22, $23, nullif($24, ''), $25, nullif($26, ''),
			nullif($27, ''), nullif($28, ''), $29, $30) RETURNING id`,
		profileID, c.Kind, at, c.ModuleID, c.TaskID, c.LessonID, c.ReasonCode, c.IssuedSkills, c.PackageDigest,
		c.MapSkill, c.AgeCategory, c.Grade, c.PoolLimited, c.EngineVersion, c.Mark.LearnerModel, c.Mark.Release,
		c.Mark.Window, c.LastSeq, c.Digests, c.EngineDigests, c.AfterAttemptID, c.AfterLessonRunID, c.NotAdmitted, c.Closed, c.NextDay,
		c.ScopeModule, c.GoalItem.area(), c.GoalItem.skill(), c.AcrossChoices, c.Mark.Stops).Scan(&id)
	if err != nil {
		return "", fmt.Errorf("store: write the choice: %w", err)
	}
	return id, nil
}

// MadeChoice is a choice written: its ID and kind, and, beside nothing to give,
// whether its answer said the AI was closed — and why, by a word of
// NothingCauses, with when the next family day begins beside the quota; beside
// a choice toward the goal, the item of the goal it leads to.
type MadeChoice struct {
	ID          string
	Kind        string
	NotAdmitted bool
	Closed      string
	NextDay     *time.Time
	GoalItem    *GoalItem
}

// The causes of a choice of nothing to give whose pool the closed AI narrowed.
const (
	NothingNotAdmitted   = "not_admitted"
	NothingQuota         = "quota"
	NothingPlatformLimit = "platform_limit"
)

// ChoiceAfterAttempt is the choice the close of the profile's attempt gave as
// what comes next, and whether it gave one: a repeat of the request that closed
// it gives it again.
func ChoiceAfterAttempt(ctx context.Context, db Querier, profileID, attemptID string) (MadeChoice, bool, error) {
	return madeChoice(ctx, db, `after_attempt_id`, profileID, attemptID)
}

// ChoiceAfterRun is the choice the end of the profile's lesson run gave, and
// whether it gave one.
func ChoiceAfterRun(ctx context.Context, db Querier, profileID, runID string) (MadeChoice, bool, error) {
	return madeChoice(ctx, db, `after_lesson_run_id`, profileID, runID)
}

func madeChoice(ctx context.Context, db Querier, column, profileID, id string) (MadeChoice, bool, error) {
	var c MadeChoice
	var closed, area, skill *string
	err := db.QueryRow(ctx, `SELECT id, kind, coalesce(not_admitted, false), nothing_cause, next_family_day, goal_area, goal_skill
		FROM engine_choices WHERE profile_id = $1 AND `+column+` = $2`, profileID, id).Scan(&c.ID, &c.Kind, &c.NotAdmitted, &closed,
		&c.NextDay, &area, &skill)
	c.Closed, c.GoalItem = deref(closed), goalItemOf(area, skill)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return MadeChoice{}, false, nil
	case err != nil:
		return MadeChoice{}, false, fmt.Errorf("store: read the choice given: %w", err)
	}
	return c, true, nil
}

// Scope is what a choice was made among: the skill a choice named alone, and
// the module whose tasks alone it was among; neither when the engine led among
// all the modules.
type Scope struct {
	Skill  string
	Module string
}

// HeldScope is the scope of the choice the profile's attempt began by, or, for
// an attempt begun by none — begun again —, of the profile's last choice: the
// choice after the attempt is made in the same scope.
func HeldScope(ctx context.Context, db Querier, profileID, attemptID string) (Scope, error) {
	var skill, module *string
	err := db.QueryRow(ctx, `SELECT map_skill, scope_module FROM engine_choices c
		WHERE c.profile_id = $1 AND c.reason_code IS NOT NULL
		ORDER BY c.id = (SELECT a.choice_id FROM attempts a WHERE a.profile_id = $1 AND a.id::text = $2) IS TRUE DESC,
			c.chosen_at DESC, c.id DESC LIMIT 1`, profileID, attemptID).Scan(&skill, &module)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return Scope{}, fmt.Errorf("store: read the scope held: %w", err)
	}
	return Scope{Skill: deref(skill), Module: deref(module)}, nil
}

// Issued is when a skill was last handed out by a choice, by its full ID.
type Issued struct {
	Skill string
	At    time.Time
}

// IssuedSkills is when each skill the profile's choices handed out was last
// handed out: a lesson hands out each of its skills.
func IssuedSkills(ctx context.Context, db Lister, profileID string) ([]Issued, error) {
	rows, err := db.Query(ctx, `SELECT s, max(c.chosen_at) FROM engine_choices c, unnest(c.issued_skills) s
		WHERE c.profile_id = $1 GROUP BY s ORDER BY s`, profileID)
	if err != nil {
		return nil, fmt.Errorf("store: read the skills handed out: %w", err)
	}
	issued, err := pgx.CollectRows(rows, pgx.RowToStructByPos[Issued])
	if err != nil {
		return nil, fmt.Errorf("store: read the skills handed out: %w", err)
	}
	return issued, nil
}

// ModuleChoices is how many choices of a module the profile had, a lesson's
// counted once.
type ModuleChoices struct {
	ModuleID string
	Choices  int64
}

// ChoicesByModule is how many choices the profile had of each module.
func ChoicesByModule(ctx context.Context, db Lister, profileID string) ([]ModuleChoices, error) {
	rows, err := db.Query(ctx, `SELECT module_id, count(*) FROM engine_choices
		WHERE profile_id = $1 AND module_id IS NOT NULL GROUP BY module_id ORDER BY module_id`, profileID)
	if err != nil {
		return nil, fmt.Errorf("store: read the choices of the modules: %w", err)
	}
	counts, err := pgx.CollectRows(rows, pgx.RowToStructByPos[ModuleChoices])
	if err != nil {
		return nil, fmt.Errorf("store: read the choices of the modules: %w", err)
	}
	return counts, nil
}

// AcrossChoices is how many of the profile's choices across the modules made
// before the moment before gave a lesson or a task, a lesson once: the choices
// with a reason code that name neither a module nor a skill, of a task or a
// lesson. A lesson is counted once a run: a choice of it and the choices that
// gave the lesson of its open run again, the reason code 8, are one, though the
// run began by a lesson the learner chose; a choice of a lesson no run began by
// is one of its own. A choice with no reason code keeps no scope either, and is
// none of them.
func AcrossChoices(ctx context.Context, db Querier, profileID string, before time.Time) (int64, error) {
	var n int64
	if err := db.QueryRow(ctx, `SELECT count(DISTINCT coalesce(r.id, c.id)) FROM engine_choices c
		LEFT JOIN LATERAL (SELECT r.id FROM lesson_runs r
			WHERE c.kind = 'lesson' AND r.profile_id = c.profile_id AND (r.choice_id = c.id OR c.reason_code = 8
				AND r.lesson_id = c.module_id || '/lesson/' || c.lesson_id AND r.started_at <= c.chosen_at
				AND (r.ended_at IS NULL OR r.ended_at > c.chosen_at))
			ORDER BY r.choice_id = c.id DESC, r.started_at DESC LIMIT 1) r ON true
		WHERE c.profile_id = $1 AND c.chosen_at < $2 AND c.kind IN ('task', 'lesson') AND c.map_skill IS NULL
			AND c.scope_module IS NULL AND c.reason_code IS NOT NULL`, profileID, before).Scan(&n); err != nil {
		return 0, fmt.Errorf("store: count the choices across the modules: %w", err)
	}
	return n, nil
}

// Solution is when the solution of a task of a module last went to the
// profile's device: an attempt of it closed correct or with the solution shown.
type Solution struct {
	ModuleID string
	TaskID   string
	At       time.Time
}

// SolutionsSent is when the solution of each of the profile's tasks last went
// to its device.
func SolutionsSent(ctx context.Context, db Lister, profileID string) ([]Solution, error) {
	rows, err := db.Query(ctx, `SELECT module_id, task_id, max(closed_at) FROM attempts
		WHERE profile_id = $1 AND kind = 'module' AND close_reason IN ('correct', 'solution_shown')
		GROUP BY module_id, task_id ORDER BY module_id, task_id`, profileID)
	if err != nil {
		return nil, fmt.Errorf("store: read the solutions sent: %w", err)
	}
	solutions, err := pgx.CollectRows(rows, pgx.RowToStructByPos[Solution])
	if err != nil {
		return nil, fmt.Errorf("store: read the solutions sent: %w", err)
	}
	return solutions, nil
}

// ClosedAttempt is a closed attempt of the profile as the engine's input reads
// it: what it was of, how and when it closed, the full ID of the lesson of its
// run, the reason code of the choice that began it — of its run's, for a
// segment; none for an attempt begun again or by a choice with no reason code
// —, and its evidence, when the journal has it. Cut, which the database does not
// say, is whether its verdicts are by a wrong key, so that it counts for nothing:
// the learner model marks it (model.ClosedAttempts).
type ClosedAttempt struct {
	ID            string
	PackageDigest string
	ModuleID      string
	ModuleVersion string
	TaskID        string
	CloseReason   string
	ClosedAt      time.Time
	LessonID      *string
	ReasonCode    *int
	Evidence      []byte
	Cut           bool `db:"-"`
}

// ClosedAttempts is the profile's closed attempts of modules, the last closed first: of the
// module of the ID module alone, when it names one.
func ClosedAttempts(ctx context.Context, db Lister, profileID, module string) ([]ClosedAttempt, error) {
	rows, err := db.Query(ctx, `SELECT a.id, a.package_digest, a.module_id, a.module_version, a.task_id, a.close_reason, a.closed_at,
			r.lesson_id, c.reason_code, e.evidence
		FROM attempts a
		LEFT JOIN lesson_runs r ON r.profile_id = a.profile_id AND r.id = a.lesson_run_id
		LEFT JOIN engine_choices c ON c.profile_id = a.profile_id AND c.id = coalesce(a.choice_id, r.choice_id)
		LEFT JOIN evidence e ON e.profile_id = a.profile_id AND e.attempt_id = a.id
		WHERE a.profile_id = $1 AND a.kind = 'module' AND a.closed_at IS NOT NULL AND ($2 = '' OR a.module_id = $2)
		ORDER BY a.closed_at DESC, a.id DESC`, profileID, module)
	if err != nil {
		return nil, fmt.Errorf("store: read the closed attempts: %w", err)
	}
	closed, err := pgx.CollectRows(rows, pgx.RowToStructByPos[ClosedAttempt])
	if err != nil {
		return nil, fmt.Errorf("store: read the closed attempts: %w", err)
	}
	return closed, nil
}

// Run is a lesson run of the profile as the engine's input reads it: its ID, its
// lesson, its package, and how and when it ended, while it has.
type Run struct {
	ID            string
	LessonID      string
	ModuleID      string
	PackageDigest string
	EndReason     *string
	EndedAt       *time.Time
}

// ProfileRuns is the profile's lesson runs, in the order they began.
func ProfileRuns(ctx context.Context, db Lister, profileID string) ([]Run, error) {
	rows, err := db.Query(ctx, `SELECT id, lesson_id, module_id, package_digest, end_reason, ended_at FROM lesson_runs
		WHERE profile_id = $1 ORDER BY started_at, id`, profileID)
	if err != nil {
		return nil, fmt.Errorf("store: read the lesson runs: %w", err)
	}
	runs, err := pgx.CollectRows(rows, pgx.RowToStructByPos[Run])
	if err != nil {
		return nil, fmt.Errorf("store: read the lesson runs: %w", err)
	}
	return runs, nil
}
