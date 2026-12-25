package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/altnovatrail/spec/types/exportv15"
	"github.com/jackc/pgx/v5"
)

// The export of the data of a profile or an account, as the database keeps it:
// the files of api.zip by spec's part export/, of whatever this database holds
// of them, read in the snapshot of one transaction. What the record of protobuf
// holds — the evidence, the state, the observation — is given as its bytes,
// which the package export writes as JSON; what the package of a module tells
// of an attempt, it adds.

// ExportFormat is the integer of export/VERSION of spec's tag.
const ExportFormat = 15

// timeOf is t in the form of the export: RFC 3339 in UTC.
func timeOf(t time.Time) exportv15.Time { return exportv15.Time(t.UTC().Format(time.RFC3339)) }

func timeOrNil(t *time.Time) *exportv15.Time {
	if t == nil {
		return nil
	}
	v := timeOf(*t)
	return &v
}

// stringOrNil is s, or nil, an absent field, when it is empty.
func stringOrNil(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func dayOf(t time.Time) exportv15.Day { return exportv15.Day(t.UTC().Format("2006-01-02")) }

// ExportAccount is the account's part of the export: its fields that are no
// secret, its deactivation, every consent of it, in full, and the IDs of its
// profiles.
func ExportAccount(ctx context.Context, tx pgx.Tx, accountID string) (exportv15.Account, error) {
	a := exportv15.Account{Format: ExportFormat, AccountID: exportv15.ID(accountID), ProfileIds: []exportv15.FileID{},
		Consents: []exportv15.Consent{}, QuotaCounters: []exportv15.QuotaCounter{}}
	var stated, lastOn time.Time
	var offset *int64
	var dayEnds, deactivatedAt, deletionDue *time.Time
	err := tx.QueryRow(ctx, `SELECT adult_stated_at, tariff, utc_offset_minutes, day_ends_at, last_request_on,
			deactivated_at, deactivated_at + `+deactivationTerm+`
		FROM accounts WHERE id = $1`, accountID).Scan(&stated, &a.Tariff, &offset, &dayEnds, &lastOn, &deactivatedAt, &deletionDue)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return exportv15.Account{}, ErrNoAccount
	case err != nil:
		return exportv15.Account{}, fmt.Errorf("store: read the account: %w", err)
	}
	a.AdultStatedAt, a.UtcOffsetMinutes, a.DayEndsAt, a.LastRequestOn = timeOf(stated), offset, timeOrNil(dayEnds), dayOf(lastOn)
	a.Deactivation = exportDeactivation(deactivation(deactivatedAt, deletionDue))
	rows, err := tx.Query(ctx, `SELECT id FROM profiles WHERE account_id = $1 ORDER BY owner DESC, created_at, id`, accountID)
	if err != nil {
		return exportv15.Account{}, fmt.Errorf("store: read the profiles: %w", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return exportv15.Account{}, fmt.Errorf("store: read the profiles: %w", err)
	}
	for _, id := range ids {
		a.ProfileIds = append(a.ProfileIds, exportv15.FileID(id))
	}
	if a.Consents, err = exportConsents(ctx, tx, `c.account_id = $1`, accountID); err != nil {
		return exportv15.Account{}, err
	}
	if a.QuotaCounters, err = exportCounters(ctx, tx, "account_quota", "account_id", accountID); err != nil {
		return exportv15.Account{}, err
	}
	return a, nil
}

// exportDeactivation is the deactivation d, none while there is none.
func exportDeactivation(d *Deactivation) *exportv15.Deactivation {
	if d == nil {
		return nil
	}
	return &exportv15.Deactivation{DeactivatedAt: timeOf(d.At), DeletionDue: timeOf(d.DeletionDue)}
}

// exportConsents is the consents the condition on c matches, in full, by when
// they were asked for: the owner's with the texts the account was created on, a
// parent's with parent-consent and the learner's with teen-consent, each by the
// version the consent names.
func exportConsents(ctx context.Context, tx pgx.Tx, cond string, args ...any) ([]exportv15.Consent, error) {
	rows, err := tx.Query(ctx, `SELECT c.id, c.giver, c.state, c.age_category, c.country,
			c.method, c.requested_at, c.confirmed_at, c.text_version, c.account_id
		FROM consents c WHERE `+cond+` ORDER BY c.requested_at, c.id`, args...)
	if err != nil {
		return nil, fmt.Errorf("store: read the consents: %w", err)
	}
	type row struct {
		c         exportv15.Consent
		version   *int32
		accountID string
	}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (row, error) {
		var out row
		var requested time.Time
		var confirmed *time.Time
		err := r.Scan(&out.c.ConsentID, &out.c.Giver, &out.c.State, &out.c.AgeCategory,
			&out.c.Country, &out.c.Method, &requested, &confirmed, &out.version, &out.accountID)
		out.c.RequestedAt, out.c.ConfirmedAt = timeOf(requested), timeOrNil(confirmed)
		return out, err
	})
	if err != nil {
		return nil, fmt.Errorf("store: read the consents: %w", err)
	}
	consents := make([]exportv15.Consent, 0, len(list))
	for _, r := range list {
		r.c.Texts = []exportv15.TextRef{}
		switch {
		case r.c.Giver == exportv15.ConsentGiverOwner:
			texts, err := tx.Query(ctx, `SELECT text_id, version FROM account_texts WHERE account_id = $1 ORDER BY text_id, version`, r.accountID)
			if err != nil {
				return nil, fmt.Errorf("store: read the texts accepted: %w", err)
			}
			refs, err := pgx.CollectRows(texts, func(t pgx.CollectableRow) (exportv15.TextRef, error) {
				var ref exportv15.TextRef
				err := t.Scan(&ref.ID, &ref.Version)
				return ref, err
			})
			if err != nil {
				return nil, fmt.Errorf("store: read the texts accepted: %w", err)
			}
			r.c.Texts = append(r.c.Texts, refs...)
		case r.version != nil && r.c.Giver == exportv15.ConsentGiverParent:
			r.c.Texts = append(r.c.Texts, exportv15.TextRef{ID: "parent-consent", Version: int64(*r.version)})
		case r.version != nil:
			r.c.Texts = append(r.c.Texts, exportv15.TextRef{ID: "teen-consent", Version: int64(*r.version)})
		}
		consents = append(consents, r.c)
	}
	return consents, nil
}

// exportAnswers is the consents of the profile that the one in force replaced
// and the refusals of a consent asked anew, by when they were given.
func exportAnswers(ctx context.Context, tx pgx.Tx, profileID string) ([]exportv15.ConsentAnswer, error) {
	rows, err := tx.Query(ctx, `SELECT giver, text_version, consented, answered_at FROM consent_answers
		WHERE profile_id = $1 ORDER BY answered_at, id`, profileID)
	if err != nil {
		return nil, fmt.Errorf("store: read the answers: %w", err)
	}
	answers, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (exportv15.ConsentAnswer, error) {
		var giver string
		var version *int32
		var at time.Time
		a := exportv15.ConsentAnswer{Texts: []exportv15.TextRef{}}
		if err := row.Scan(&giver, &version, &a.Consented, &at); err != nil {
			return a, err
		}
		a.Giver, a.AnsweredAt = exportv15.ConsentAnswerGiver(giver), timeOf(at)
		if version != nil {
			a.Texts = append(a.Texts, exportv15.TextRef{ID: ChildConsent{Giver: giver}.TextID(), Version: int64(*version)})
		}
		return a, nil
	})
	if err != nil {
		return nil, fmt.Errorf("store: read the answers: %w", err)
	}
	if len(answers) == 0 {
		return nil, nil
	}
	return answers, nil
}

// ExportedAttempt is an attempt as the export reads it, with the rows the
// package of its module turns into what it tells: its task, its instance and
// the bytes of the answers of its submissions.
type ExportedAttempt struct {
	exportv15.Attempt
	Owed Owed
	// LeadingQuestionGiven says the task's leading question was given on
	// request, which its package words.
	LeadingQuestionGiven bool
}

// ExportedPaperAttempt is an open attempt of a task from paper as the export
// reads it, with the bytes of the answers of its submissions. The Check it
// keeps, with the model's hidden solution and answer, never reaches the
// device, and the export reads none of it.
type ExportedPaperAttempt struct {
	Attempt exportv15.PaperAttempt
	Answers [][]byte
}

// ExportedProfile is a profile's part of the export as the database holds it,
// with the bytes of its records of protobuf: each piece of evidence, by the
// order of the log, the state, and each submission's observation, by the
// attempt and the number of the submission. The stored works it names in the
// profile alone, without their bytes.
type ExportedProfile struct {
	Profile       exportv15.Profile
	Attempts      []ExportedAttempt
	PaperAttempts []ExportedPaperAttempt
	Evidence      [][]byte
	State         []byte
	Observations  map[string]map[int64][]byte
}

// ExportProfile is the profile's part of the export, of the account's profile,
// or ErrNoProfile.
func ExportProfile(ctx context.Context, tx pgx.Tx, accountID, profileID string) (ExportedProfile, error) {
	p, err := ProfileWithConsent(ctx, tx, accountID, profileID)
	if err != nil {
		return ExportedProfile{}, err
	}
	var activeOn, now time.Time
	if err := tx.QueryRow(ctx, `SELECT active_on, now() FROM profiles WHERE id = $1`, profileID).Scan(&activeOn, &now); err != nil {
		return ExportedProfile{}, fmt.Errorf("store: read the profile: %w", err)
	}
	out := exportv15.Profile{
		Format: ExportFormat, ProfileID: exportv15.FileID(p.ID), Owner: p.Owner, Pseudonym: p.Pseudonym, Avatar: p.Avatar,
		AgeCategory: exportv15.AgeCategory(p.AgeCategory), Country: p.Country,
		PresentationStyle: exportv15.ProfilePresentationStyle{Voicing: exportv15.ProfilePresentationStyleVoicing{
			Enabled: p.VoicingEnabled, Speed: exportv15.ProfilePresentationStyleVoicingSpeed(p.VoicingSpeed)}},
		InterfaceLanguage: p.InterfaceLanguage, Deactivation: exportDeactivation(p.Deactivation),
		HintMode: exportv15.ProfileHintMode(p.HintMode), AnswerByTap: p.AnswerByTap, ActiveOn: dayOf(activeOn),
		Goal: exportGoal(p.Goal), GoalEnds: exportGoalEnds(LiveGoalEnds(p.GoalEnds, now)), ConnectedModules: []exportv15.ConnectedModule{}, LessonRuns: []exportv15.LessonRun{}, Attempts: []exportv15.Attempt{},
		PaperAttempts: []exportv15.PaperAttempt{}, SheetAttempts: []exportv15.SheetAttempt{}, Choices: []exportv15.Choice{}, Evidence: []exportv15.EvidenceEntry{}, Works: []exportv15.WorkInfo{},
		StoppedTasks: []exportv15.StoppedTask{}, StorageConsents: []exportv15.StorageConsent{}, ProblemReports: []exportv15.ProblemReport{},
		QuotaCounters: []exportv15.QuotaCounter{},
	}
	if p.AgeStatedOn != nil {
		d := dayOf(*p.AgeStatedOn)
		out.AgeStatedOn = &d
	}
	if p.Grade != nil {
		g := int64(*p.Grade)
		out.Grade = &g
	}
	if p.Consent.Applied != 0 {
		applied := int64(p.Consent.Applied)
		out.ConsentAge = &applied
	}
	consents, err := exportConsents(ctx, tx, `c.profile_id = $1`, profileID)
	if err != nil {
		return ExportedProfile{}, err
	}
	if len(consents) == 1 {
		out.Consent = consents[0]
	}
	if out.ConsentAnswers, err = exportAnswers(ctx, tx, profileID); err != nil {
		return ExportedProfile{}, err
	}
	e := ExportedProfile{Observations: map[string]map[int64][]byte{}}
	steps := []func() error{
		func() error { return exportModules(ctx, tx, profileID, &out) },
		func() error { return exportRuns(ctx, tx, profileID, &out) },
		func() error { return exportStops(ctx, tx, &out) },
		func() error { return exportChoices(ctx, tx, profileID, &out) },
		func() error { return exportStorage(ctx, tx, profileID, &out) },
		func() error { return exportReports(ctx, tx, profileID, &out) },
		func() error { return exportLetter(ctx, tx, profileID, &out) },
		func() error { return exportAttempts(ctx, tx, profileID, &e) },
		func() error { return exportSheetAttempts(ctx, tx, profileID, &out) },
		func() error { return exportJournal(ctx, tx, profileID, &out, &e) },
		func() error { return exportWorks(ctx, tx, profileID, &out) },
		func() (err error) {
			out.QuotaCounters, err = exportCounters(ctx, tx, "profile_quota", "profile_id", profileID)
			return err
		},
	}
	for _, step := range steps {
		if err := step(); err != nil {
			return ExportedProfile{}, err
		}
	}
	e.Profile = out
	return e, nil
}

// exportGoal is the goal for the tutor in force, none while there is none.
func exportGoal(goal *Goal) *exportv15.Goal {
	if goal == nil {
		return nil
	}
	return &exportv15.Goal{Area: goal.Area, SetAt: timeOf(goal.SetAt), Until: timeOf(goal.Until)}
}

// exportGoalEnds is the ends of the goal for the tutor of the last 30 days, in
// their order, the newest first: an empty list while there are none.
func exportGoalEnds(ends []GoalEnd) []exportv15.GoalEnd {
	out := make([]exportv15.GoalEnd, len(ends))
	for i, e := range ends {
		out[i] = exportv15.GoalEnd{Area: e.Area, Reason: exportv15.GoalEndReason(e.Reason), EndedAt: timeOf(e.EndedAt)}
	}
	return out
}

func exportModules(ctx context.Context, tx pgx.Tx, profileID string, out *exportv15.Profile) error {
	rows, err := tx.Query(ctx, `SELECT module_id, connected_at, task_skill FROM connected_modules WHERE profile_id = $1
		ORDER BY connected_at, module_id`, profileID)
	if err != nil {
		return fmt.Errorf("store: read the modules: %w", err)
	}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (exportv15.ConnectedModule, error) {
		var m exportv15.ConnectedModule
		var at time.Time
		err := r.Scan(&m.ModuleID, &at, &m.TaskSkill)
		m.ConnectedAt = timeOf(at)
		return m, err
	})
	if err != nil {
		return fmt.Errorf("store: read the modules: %w", err)
	}
	out.ConnectedModules = append(out.ConnectedModules, list...)
	return nil
}

func exportRuns(ctx context.Context, tx pgx.Tx, profileID string, out *exportv15.Profile) error {
	rows, err := tx.Query(ctx, `SELECT id, lesson_id, module_id, module_version, package_digest, choice_id, started_at,
			last_action_at, end_reason, ended_at
		FROM lesson_runs WHERE profile_id = $1 ORDER BY started_at, id`, profileID)
	if err != nil {
		return fmt.Errorf("store: read the lesson runs: %w", err)
	}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (exportv15.LessonRun, error) {
		var run exportv15.LessonRun
		var begun, last time.Time
		var ended *time.Time
		err := r.Scan(&run.LessonRunID, &run.Lesson, &run.ModuleID, &run.ModuleVersion, &run.PackageDigest, &run.ChoiceID,
			&begun, &last, &run.EndReason, &ended)
		run.BegunAt, run.LastActionAt, run.EndedAt = timeOf(begun), timeOf(last), timeOrNil(ended)
		return run, err
	})
	if err != nil {
		return fmt.Errorf("store: read the lesson runs: %w", err)
	}
	out.LessonRuns = append(out.LessonRuns, list...)
	return nil
}

// reasonCodes is the reason code of a choice, by its number in the contract,
// as the export names it.
var reasonCodes = map[int16]exportv15.ChoiceReasonCode{
	1: exportv15.ChoiceReasonCodeConsolidation, 2: exportv15.ChoiceReasonCodeNewSkill, 3: exportv15.ChoiceReasonCodeQueue,
	4: exportv15.ChoiceReasonCodeRepetition, 5: exportv15.ChoiceReasonCodeProbe, 6: exportv15.ChoiceReasonCodeSkillChosen,
	7: exportv15.ChoiceReasonCodeAuthorOrder, 8: exportv15.ChoiceReasonCodeOpenRun, 9: exportv15.ChoiceReasonCodeRotation,
	10: exportv15.ChoiceReasonCodeLessonChosen, 11: exportv15.ChoiceReasonCodeToGoal,
}

// exportChoices is the engine's choices of the profile that gave a task or a
// lesson and have their reason code: a choice of nothing is not exported, and
// one with no reason code has none to give.
func exportChoices(ctx context.Context, tx pgx.Tx, profileID string, out *exportv15.Profile) error {
	rows, err := tx.Query(ctx, `SELECT id, kind, chosen_at, module_id, task_id, lesson_id, reason_code, engine_version,
			learner_model_version, coalesce(digests, '{}'), coalesce(engine_digests, '{}'), modules_release, last_seq,
			grade, coalesce(pool_limited, false), map_skill, age_category, scope_module, goal_area, goal_skill, stops
		FROM engine_choices WHERE profile_id = $1 AND kind IN ('task', 'lesson') AND reason_code IS NOT NULL
		ORDER BY chosen_at, id`, profileID)
	if err != nil {
		return fmt.Errorf("store: read the choices: %w", err)
	}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (exportv15.Choice, error) {
		var c exportv15.Choice
		var at time.Time
		var module, task, lesson *string
		var code int16
		var digests, engineDigests []string
		var release *string
		var lastSeq *int64
		var grade *int16
		var category, area, skill *string
		err := r.Scan(&c.ChoiceID, &c.Kind, &at, &module, &task, &lesson, &code, &c.EngineVersion, &c.LearnerModelVersion,
			&digests, &engineDigests, &release, &lastSeq, &grade, &c.PoolWithoutAi, &c.Skill, &category, &c.ModuleID, &area, &skill,
			&c.Stops)
		if area != nil || skill != nil {
			c.GoalItem = &exportv15.GoalItem{Area: area, Skill: skill}
		}
		c.ChosenAt, c.ReasonCode = timeOf(at), reasonCodes[code]
		if module != nil && task != nil {
			full := *module + "/task/" + *task
			c.Task = &full
		}
		if module != nil && lesson != nil {
			full := *module + "/lesson/" + *lesson
			c.Lesson = &full
		}
		c.PackageDigests = []exportv15.ChoicePackageDigest{}
		engine := map[string]bool{}
		for _, d := range engineDigests {
			engine[d] = true
		}
		for _, d := range digests {
			c.PackageDigests = append(c.PackageDigests, exportv15.ChoicePackageDigest{PackageDigest: d, EngineModule: engine[d]})
		}
		if release != nil {
			c.ModulesRelease = *release
		}
		if lastSeq != nil {
			c.LastEvidenceSeq = *lastSeq
		}
		if grade != nil {
			g := int64(*grade)
			c.Grade = &g
		}
		if category != nil {
			c.AgeCategory = exportv15.AgeCategory(*category)
		}
		return c, err
	})
	if err != nil {
		return fmt.Errorf("store: read the choices: %w", err)
	}
	out.Choices = append(out.Choices, list...)
	return nil
}

func exportStorage(ctx context.Context, tx pgx.Tx, profileID string, out *exportv15.Profile) error {
	rows, err := tx.Query(ctx, `SELECT giver, text_version, on_at, off_at FROM work_storage_consents
		WHERE profile_id = $1 ORDER BY on_at, id`, profileID)
	if err != nil {
		return fmt.Errorf("store: read the storage of works: %w", err)
	}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (exportv15.StorageConsent, error) {
		var s exportv15.StorageConsent
		var version *int32
		var on time.Time
		var off *time.Time
		err := r.Scan(&s.Giver, &version, &on, &off)
		s.GivenAt, s.WithdrawnAt, s.Texts = timeOf(on), timeOrNil(off), []exportv15.TextRef{}
		if version != nil {
			s.Texts = append(s.Texts, exportv15.TextRef{ID: "storage-consent", Version: int64(*version)})
		}
		return s, err
	})
	if err != nil {
		return fmt.Errorf("store: read the storage of works: %w", err)
	}
	out.StorageConsents = append(out.StorageConsents, list...)
	return nil
}

// exportWorks names the profile's stored works by ListWorks, newest first and
// without their bytes: each is a file of its own beside api.zip, which app
// reads by GetWork. There are none while the storage is off.
func exportWorks(ctx context.Context, tx pgx.Tx, profileID string, out *exportv15.Profile) error {
	works, err := ListWorks(ctx, tx, profileID)
	if err != nil {
		return err
	}
	for _, w := range works {
		out.Works = append(out.Works, exportv15.WorkInfo{AttemptID: exportv15.FileID(w.AttemptID),
			Kind: exportv15.WorkKind(w.Kind), StoredAt: timeOf(w.StoredAt), SizeBytes: w.SizeBytes})
	}
	return nil
}

// ReviewWithin is the term the operator reviews a problem report in.
const ReviewWithin = 3 * 24 * time.Hour

// exportReports is the profile's problem reports, by when they came: those of
// its attempts, on the tutor's words or on the task itself, and those of its
// portrait's letter, which name no attempt. A report of an attempt gone since
// has none to name, and is not exported.
func exportReports(ctx context.Context, tx pgx.Tx, profileID string, out *exportv15.Profile) error {
	rows, err := tx.Query(ctx, `SELECT id, attempt_id, reply, rung, module_version, module_id || '/task/' || task_id,
			nullif(words, ''), kind, text, created_at, reviewed_at
		FROM problem_reports WHERE profile_id = $1 AND (attempt_id IS NOT NULL OR reply = 'portrait_letter')
		ORDER BY created_at, id`, profileID)
	if err != nil {
		return fmt.Errorf("store: read the reports: %w", err)
	}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (exportv15.ProblemReport, error) {
		var p exportv15.ProblemReport
		var rung *int16
		var at time.Time
		var reviewed *time.Time
		err := r.Scan(&p.ReportID, &p.AttemptID, &p.Reply, &rung, &p.ModuleVersion, &p.Task, &p.Words, &p.Kind, &p.Text, &at,
			&reviewed)
		p.ReportedAt, p.ReviewBy, p.ReviewedAt = timeOf(at), timeOf(at.Add(ReviewWithin)), timeOrNil(reviewed)
		if rung != nil {
			v := int64(*rung)
			p.Rung = &v
		}
		return p, err
	})
	if err != nil {
		return fmt.Errorf("store: read the reports: %w", err)
	}
	out.ProblemReports = append(out.ProblemReports, list...)
	return nil
}

// exportLetter is the profile's portrait's letter, its last, as api keeps it:
// none while it has none.
func exportLetter(ctx context.Context, tx pgx.Tx, profileID string, out *exportv15.Profile) error {
	l, has, err := LetterOf(ctx, tx, profileID)
	if err != nil || !has {
		return err
	}
	letter := &exportv15.PortraitLetter{Paragraphs: make([]exportv15.LetterParagraph, len(l.Paragraphs)),
		Books: make([]exportv15.LetterBook, len(l.Books)), HardSkill: stringOrNil(l.HardSkill), WrittenAt: timeOf(l.WrittenAt),
		TaskCount: int64(l.TaskCount), Language: l.Language}
	for i, paragraph := range l.Paragraphs {
		pieces := make([]exportv15.LetterPiece, len(paragraph))
		for j, p := range paragraph {
			pieces[j] = exportv15.LetterPiece{Text: p.Text, Skill: stringOrNil(p.Skill), Area: stringOrNil(p.Area)}
		}
		letter.Paragraphs[i] = exportv15.LetterParagraph{Pieces: pieces}
	}
	for i, b := range l.Books {
		letter.Books[i] = exportv15.LetterBook{ModuleID: b.Module, Title: b.Title, Author: b.Author, Why: b.Why}
	}
	out.PortraitLetter = letter
	return nil
}

// exportSheetAttempts is the profile's attempts of the tasks of modules on the
// sheet, open and closed, by when they began, each its module, its task and
// how it closed.
func exportSheetAttempts(ctx context.Context, tx pgx.Tx, profileID string, out *exportv15.Profile) error {
	rows, err := tx.Query(ctx, `SELECT id, sheet_module, sheet_task, started_at, close_reason, closed_at
		FROM attempts WHERE profile_id = $1 AND sheet_module IS NOT NULL ORDER BY started_at, id`, profileID)
	if err != nil {
		return fmt.Errorf("store: read the attempts of the sheet: %w", err)
	}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (exportv15.SheetAttempt, error) {
		var a exportv15.SheetAttempt
		var task string
		var begun time.Time
		var closed *time.Time
		var reason *string
		err := r.Scan(&a.AttemptID, &a.ModuleID, &task, &begun, &reason, &closed)
		a.Task, a.BegunAt, a.ClosedAt = a.ModuleID+"/task/"+task, timeOf(begun), timeOrNil(closed)
		if reason != nil {
			v := exportv15.SheetAttemptCloseReason(*reason)
			a.CloseReason = &v
		}
		return a, err
	})
	if err != nil {
		return fmt.Errorf("store: read the attempts of the sheet: %w", err)
	}
	out.SheetAttempts = append(out.SheetAttempts, list...)
	return nil
}

// exportAttempts is the profile's attempts of modules, without the seed, each
// with its rungs and submissions, and the rows its package turns into what it
// tells; and its open attempts of tasks from paper, those of one page: api
// keeps nothing of one once it ends.
func exportAttempts(ctx context.Context, tx pgx.Tx, profileID string, e *ExportedProfile) error {
	rows, err := tx.Query(ctx, `SELECT id, package_digest, module_id, module_version, module_format_version,
			module_kit_version, task_id, instance, choice_id, lesson_run_id, segment, previous_attempt_id, started_at,
			last_action_at, close_reason, closed_at, wrong_answers, requested_techniques_at,
			leading_question_at, correct_words_given, grown_up_at, rungs_raised
		FROM attempts WHERE profile_id = $1 AND kind = 'module' ORDER BY started_at, id`, profileID)
	if err != nil {
		return fmt.Errorf("store: read the attempts: %w", err)
	}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (ExportedAttempt, error) {
		var a ExportedAttempt
		var instance, segment *int
		var run *string
		var begun, last time.Time
		var closed, requestedAt, questionAt, grownUp *time.Time
		var closeReason *string
		var task string
		err := r.Scan(&a.AttemptID, &a.PackageDigest, &a.ModuleID, &a.ModuleVersion, &a.ModuleFormatVersion,
			&a.ModuleKitVersion, &task, &instance, &a.ChoiceID, &run, &segment, &a.PreviousAttemptID, &begun, &last,
			&closeReason, &closed, &a.WrongAnswers, &requestedAt, &questionAt, &a.CorrectAnswerWordsGiven, &grownUp, &a.RungsRaised)
		a.Task = a.ModuleID + "/task/" + task
		a.BegunAt, a.LastActionAt, a.ClosedAt, a.GrownUpAt = timeOf(begun), timeOf(last), timeOrNil(closed), timeOrNil(grownUp)
		if instance != nil {
			v := int64(*instance)
			a.Instance = &v
		}
		if run != nil && segment != nil {
			a.Segment = &exportv15.AttemptSegment{LessonRunID: exportv15.ID(*run), Segment: int64(*segment)}
		}
		if closeReason != nil {
			reason := exportv15.AttemptCloseReason(*closeReason)
			a.CloseReason = &reason
		}
		a.RequestedTechniqueIds, a.Traps = []string{}, []string{}
		a.Rungs, a.Submissions = []exportv15.Rung{}, []exportv15.Submission{}
		a.Owed = Owed{ID: string(a.AttemptID), PackageDigest: a.PackageDigest, ModuleID: a.ModuleID, TaskID: task,
			Instance: instance, WrongAnswers: int(a.WrongAnswers), LastActionAt: last,
			RequestedTechniques: requestedAt != nil}
		if closeReason != nil {
			a.Owed.CloseReason = *closeReason
		}
		a.LeadingQuestionGiven = questionAt != nil
		return a, err
	})
	if err != nil {
		return fmt.Errorf("store: read the attempts: %w", err)
	}
	paper, err := exportPaperAttempts(ctx, tx, profileID)
	if err != nil {
		return err
	}
	at := map[exportv15.ID]attemptRows{}
	for i := range list {
		a := &list[i]
		at[a.AttemptID] = attemptRows{&a.Rungs, &a.Submissions, &a.Owed.Answers}
	}
	for i := range paper {
		p := &paper[i]
		at[p.Attempt.AttemptID] = attemptRows{&p.Attempt.Rungs, &p.Attempt.Submissions, &p.Answers}
	}
	if err := exportAttemptRows(ctx, tx, profileID, at, e); err != nil {
		return err
	}
	e.Attempts, e.PaperAttempts = list, paper
	return nil
}

func exportPaperAttempts(ctx context.Context, tx pgx.Tx, profileID string) ([]ExportedPaperAttempt, error) {
	rows, err := tx.Query(ctx, `SELECT id, started_at, last_action_at, wrong_answers, correct_words_given, rungs_raised
		FROM attempts WHERE profile_id = $1 AND kind = 'paper' AND closed_at IS NULL ORDER BY started_at, id`, profileID)
	if err != nil {
		return nil, fmt.Errorf("store: read the attempts of paper: %w", err)
	}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (ExportedPaperAttempt, error) {
		var p ExportedPaperAttempt
		var begun, last time.Time
		err := r.Scan(&p.Attempt.AttemptID, &begun, &last, &p.Attempt.WrongAnswers, &p.Attempt.CorrectAnswerWordsGiven, &p.Attempt.RungsRaised)
		p.Attempt.BegunAt, p.Attempt.LastActionAt = timeOf(begun), timeOf(last)
		p.Attempt.Rungs, p.Attempt.Submissions = []exportv15.Rung{}, []exportv15.Submission{}
		return p, err
	})
	if err != nil {
		return nil, fmt.Errorf("store: read the attempts of paper: %w", err)
	}
	return list, nil
}

// attemptRows is where an attempt's rungs, submissions and their answers go.
type attemptRows struct {
	rungs       *[]exportv15.Rung
	submissions *[]exportv15.Submission
	answers     *[][]byte
}

// exportAttemptRows reads the rungs and the submissions of the profile's
// attempts, in two queries, and gives each attempt of at its own.
func exportAttemptRows(ctx context.Context, tx pgx.Tx, profileID string, at map[exportv15.ID]attemptRows, e *ExportedProfile) error {
	rows, err := tx.Query(ctx, `SELECT attempt_id, rung, source, words, explained_at IS NOT NULL, explained_source
		FROM attempt_rungs WHERE profile_id = $1 ORDER BY attempt_id, rung`, profileID)
	if err != nil {
		return fmt.Errorf("store: read the rungs: %w", err)
	}
	type rung struct {
		attempt exportv15.ID
		exportv15.Rung
	}
	rungs, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (rung, error) {
		var x rung
		err := r.Scan(&x.attempt, &x.Rung.Rung, &x.Source, &x.Words, &x.ExplainedDifferently, &x.ExplainedDifferentlySource)
		return x, err
	})
	if err != nil {
		return fmt.Errorf("store: read the rungs: %w", err)
	}
	for _, x := range rungs {
		if a, ok := at[x.attempt]; ok {
			*a.rungs = append(*a.rungs, x.Rung)
		}
	}
	rows, err = tx.Query(ctx, `SELECT attempt_id, number, submitted_at, answer, observation, text_language
		FROM submissions WHERE profile_id = $1 ORDER BY attempt_id, number`, profileID)
	if err != nil {
		return fmt.Errorf("store: read the submissions: %w", err)
	}
	type submission struct {
		attempt     exportv15.ID
		number      int64
		at          time.Time
		answer      []byte
		observation []byte
		language    *string
	}
	subs, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (submission, error) {
		var s submission
		err := r.Scan(&s.attempt, &s.number, &s.at, &s.answer, &s.observation, &s.language)
		return s, err
	})
	if err != nil {
		return fmt.Errorf("store: read the submissions: %w", err)
	}
	for _, s := range subs {
		a, ok := at[s.attempt]
		if !ok {
			continue
		}
		*a.submissions = append(*a.submissions, exportv15.Submission{Number: s.number, SubmittedAt: timeOf(s.at), TextLanguage: s.language})
		*a.answers = append(*a.answers, s.answer)
		if s.observation != nil {
			if e.Observations[string(s.attempt)] == nil {
				e.Observations[string(s.attempt)] = map[int64][]byte{}
			}
			e.Observations[string(s.attempt)][s.number] = s.observation
		}
	}
	return nil
}

// exportJournal is the profile's log of evidence, in its order, and its state
// with the mark it was computed on. An entry is of an attempt, of an adult's
// correction of a module's level, whose evidence has level_set_by_adult, or of a
// goal for the tutor set, which names no module and no package.
func exportJournal(ctx context.Context, tx pgx.Tx, profileID string, out *exportv15.Profile, e *ExportedProfile) error {
	rows, err := tx.Query(ctx, `SELECT seq, attempt_id, correction_id, goal_set_id, package_digest, module_id, recorded_at, evidence
		FROM evidence WHERE profile_id = $1 ORDER BY seq`, profileID)
	if err != nil {
		return fmt.Errorf("store: read the evidence: %w", err)
	}
	type entry struct {
		exportv15.EvidenceEntry
		bytes []byte
	}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (entry, error) {
		var x entry
		var at time.Time
		err := r.Scan(&x.Seq, &x.AttemptID, &x.CorrectionID, &x.GoalSetID, &x.PackageDigest, &x.ModuleID, &at, &x.bytes)
		x.RecordedAt = timeOf(at)
		return x, err
	})
	if err != nil {
		return fmt.Errorf("store: read the evidence: %w", err)
	}
	for _, x := range list {
		out.Evidence = append(out.Evidence, x.EvidenceEntry)
		e.Evidence = append(e.Evidence, x.bytes)
	}
	var release, window, version *string
	err = tx.QueryRow(ctx, `SELECT state, learner_model_version, modules_release, format_window, last_seq, stops
		FROM skill_states WHERE profile_id = $1`, profileID).Scan(&e.State, &version, &release, &window, &out.State.LastSeq, &out.State.Stops)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
	case err != nil:
		return fmt.Errorf("store: read the state: %w", err)
	}
	for _, s := range []struct {
		from *string
		into *string
	}{{version, &out.State.LearnerModelVersion}, {release, &out.State.ModulesRelease}, {window, &out.State.FormatWindow}} {
		if s.from != nil {
			*s.into = *s.from
		}
	}
	out.State.Modules = []exportv15.StateEntryModule{}
	return nil
}

// exportStops is every stop of a task there is, in the order of their numbers: a
// reader leaves out by them the evidence the state and a choice were made
// without, and a choice was made among more modules than the profile has.
func exportStops(ctx context.Context, tx pgx.Tx, out *exportv15.Profile) error {
	list, err := StoppedTasks(ctx, tx)
	if err != nil {
		return err
	}
	for _, s := range list {
		out.StoppedTasks = append(out.StoppedTasks, exportv15.StoppedTask{Number: s.Number, ModuleID: s.ModuleID,
			ModuleVersion: s.ModuleVersion, Task: s.ModuleID + "/task/" + s.TaskID, Reason: exportv15.StoppedTaskReason(s.Reason), StoppedAt: timeOf(s.StoppedAt)})
	}
	return nil
}

// exportCounters is every counter of the quota the table keeps of the owner of
// column, by the beginning of its day: spent and in reserve, in whole
// micro-dollars, as the database keeps them.
func exportCounters(ctx context.Context, tx pgx.Tx, table, column, id string) ([]exportv15.QuotaCounter, error) {
	rows, err := tx.Query(ctx, `SELECT day_start, spent_micro_usd, reserved_micro_usd FROM `+table+`
		WHERE `+column+` = $1 ORDER BY day_start`, id)
	if err != nil {
		return nil, fmt.Errorf("store: read the counters of the quota: %w", err)
	}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (exportv15.QuotaCounter, error) {
		var c exportv15.QuotaCounter
		var start time.Time
		err := r.Scan(&start, &c.SpentMicroUsd, &c.ReservedMicroUsd)
		c.DayStart = timeOf(start)
		return c, err
	})
	if err != nil {
		return nil, fmt.Errorf("store: read the counters of the quota: %w", err)
	}
	return append([]exportv15.QuotaCounter{}, list...), nil
}
