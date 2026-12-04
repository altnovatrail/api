package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/altnovatrail/spec/types/exportv9"
	"github.com/jackc/pgx/v5"
)

// The export of the data of a profile or an account, as the database keeps it:
// the files of api.zip by spec's part export/, of whatever this database holds
// of them, read in the snapshot of one transaction. What the record of protobuf
// holds — the evidence, the state, the observation — is given as its bytes,
// which the package export writes as JSON; what the package of a module tells
// of an attempt, it adds.

// ExportFormat is the integer of export/VERSION of spec's tag.
const ExportFormat = 9

// timeOf is t in the form of the export: RFC 3339 in UTC.
func timeOf(t time.Time) exportv9.Time { return exportv9.Time(t.UTC().Format(time.RFC3339)) }

func timeOrNil(t *time.Time) *exportv9.Time {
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

func dayOf(t time.Time) exportv9.Day { return exportv9.Day(t.UTC().Format("2006-01-02")) }

// ExportAccount is the account's part of the export: its fields that are no
// secret and every consent of it, in full, and the IDs of its profiles.
func ExportAccount(ctx context.Context, tx pgx.Tx, accountID string) (exportv9.Account, error) {
	a := exportv9.Account{Format: ExportFormat, AccountID: exportv9.ID(accountID), ProfileIds: []exportv9.FileID{},
		Consents: []exportv9.Consent{}, QuotaCounters: []exportv9.QuotaCounter{}}
	var stated, lastOn time.Time
	var offset *int64
	var dayEnds *time.Time
	err := tx.QueryRow(ctx, `SELECT adult_stated_at, tariff, utc_offset_minutes, day_ends_at, last_request_on
		FROM accounts WHERE id = $1`, accountID).Scan(&stated, &a.Tariff, &offset, &dayEnds, &lastOn)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return exportv9.Account{}, ErrNoAccount
	case err != nil:
		return exportv9.Account{}, fmt.Errorf("store: read the account: %w", err)
	}
	a.AdultStatedAt, a.UtcOffsetMinutes, a.DayEndsAt, a.LastRequestOn = timeOf(stated), offset, timeOrNil(dayEnds), dayOf(lastOn)
	rows, err := tx.Query(ctx, `SELECT id FROM profiles WHERE account_id = $1 ORDER BY owner DESC, created_at, id`, accountID)
	if err != nil {
		return exportv9.Account{}, fmt.Errorf("store: read the profiles: %w", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return exportv9.Account{}, fmt.Errorf("store: read the profiles: %w", err)
	}
	for _, id := range ids {
		a.ProfileIds = append(a.ProfileIds, exportv9.FileID(id))
	}
	if a.Consents, err = exportConsents(ctx, tx, `c.account_id = $1`, accountID); err != nil {
		return exportv9.Account{}, err
	}
	if a.QuotaCounters, err = exportCounters(ctx, tx, "account_quota", "account_id", accountID); err != nil {
		return exportv9.Account{}, err
	}
	return a, nil
}

// exportConsents is the consents the condition on c matches, in full, by when
// they were asked for: the owner's with the texts the account was created on, a
// parent's with parent-consent and the learner's with teen-consent, each by the
// version the consent names.
func exportConsents(ctx context.Context, tx pgx.Tx, cond string, args ...any) ([]exportv9.Consent, error) {
	rows, err := tx.Query(ctx, `SELECT c.id, c.giver, c.state, c.request_code, c.form_state, c.age_category, c.country,
			c.method, c.requested_at, c.confirmed_at, c.text_version, c.account_id
		FROM consents c WHERE `+cond+` ORDER BY c.requested_at, c.id`, args...)
	if err != nil {
		return nil, fmt.Errorf("store: read the consents: %w", err)
	}
	type row struct {
		c         exportv9.Consent
		version   *int32
		accountID string
	}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (row, error) {
		var out row
		var requested time.Time
		var confirmed *time.Time
		var form *string
		err := r.Scan(&out.c.ConsentID, &out.c.Giver, &out.c.State, &out.c.RequestCode, &form, &out.c.AgeCategory,
			&out.c.Country, &out.c.Method, &requested, &confirmed, &out.version, &out.accountID)
		out.c.RequestedAt, out.c.ConfirmedAt = timeOf(requested), timeOrNil(confirmed)
		if form != nil {
			f := exportv9.ConsentForm(*form)
			out.c.Form = &f
		}
		return out, err
	})
	if err != nil {
		return nil, fmt.Errorf("store: read the consents: %w", err)
	}
	consents := make([]exportv9.Consent, 0, len(list))
	for _, r := range list {
		r.c.Texts = []exportv9.TextRef{}
		switch {
		case r.c.Giver == exportv9.ConsentGiverOwner:
			texts, err := tx.Query(ctx, `SELECT text_id, version FROM account_texts WHERE account_id = $1 ORDER BY text_id`, r.accountID)
			if err != nil {
				return nil, fmt.Errorf("store: read the texts accepted: %w", err)
			}
			refs, err := pgx.CollectRows(texts, func(t pgx.CollectableRow) (exportv9.TextRef, error) {
				var ref exportv9.TextRef
				err := t.Scan(&ref.ID, &ref.Version)
				return ref, err
			})
			if err != nil {
				return nil, fmt.Errorf("store: read the texts accepted: %w", err)
			}
			r.c.Texts = append(r.c.Texts, refs...)
		case r.version != nil && r.c.Giver == exportv9.ConsentGiverParent:
			r.c.Texts = append(r.c.Texts, exportv9.TextRef{ID: "parent-consent", Version: int64(*r.version)})
		case r.version != nil:
			r.c.Texts = append(r.c.Texts, exportv9.TextRef{ID: "teen-consent", Version: int64(*r.version)})
		}
		consents = append(consents, r.c)
	}
	return consents, nil
}

// ExportedAttempt is an attempt as the export reads it, with the rows the
// package of its module turns into what it tells: its task, its instance and
// the bytes of the answers of its submissions.
type ExportedAttempt struct {
	exportv9.Attempt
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
	Attempt exportv9.PaperAttempt
	Answers [][]byte
}

// ExportedProfile is a profile's part of the export as the database holds it,
// with the bytes of its records of protobuf: each piece of evidence, by the
// order of the log, the state, and each submission's observation, by the
// attempt and the number of the submission. The stored works it names in the
// profile alone, without their bytes.
type ExportedProfile struct {
	Profile       exportv9.Profile
	Attempts      []ExportedAttempt
	PaperAttempts []ExportedPaperAttempt
	Evidence      [][]byte
	State         []byte
	Observations  map[string]map[int64][]byte
}

// noMode is the mode the version of the export asks of every profile, which no
// screen has any more and api keeps none of: the one a new profile had.
const noMode = exportv9.ProfileDefaultModeBySteps

// ExportProfile is the profile's part of the export, of the account's profile,
// or ErrNoProfile. Its mode is noMode, its "ask before showing" off, and its
// attempts name no technique given at a step: none of them is kept any more.
func ExportProfile(ctx context.Context, tx pgx.Tx, accountID, profileID string) (ExportedProfile, error) {
	p, err := ProfileWithConsent(ctx, tx, accountID, profileID)
	if err != nil {
		return ExportedProfile{}, err
	}
	var activeOn time.Time
	if err := tx.QueryRow(ctx, `SELECT active_on FROM profiles WHERE id = $1`, profileID).Scan(&activeOn); err != nil {
		return ExportedProfile{}, fmt.Errorf("store: read the profile: %w", err)
	}
	out := exportv9.Profile{
		Format: ExportFormat, ProfileID: exportv9.FileID(p.ID), Owner: p.Owner, Pseudonym: p.Pseudonym, Avatar: p.Avatar,
		AgeCategory: exportv9.AgeCategory(p.AgeCategory), Country: p.Country,
		PresentationStyle: exportv9.ProfilePresentationStyle{Voicing: exportv9.ProfilePresentationStyleVoicing{
			Enabled: p.VoicingEnabled, Speed: exportv9.ProfilePresentationStyleVoicingSpeed(p.VoicingSpeed)}},
		DefaultMode: noMode, InterfaceLanguage: p.InterfaceLanguage,
		HintMode: exportv9.ProfileHintMode(p.HintMode), ActiveOn: dayOf(activeOn), WorkStorage: p.WorkStorage,
		Goal: exportGoal(p.Goal), ConnectedModules: []exportv9.ConnectedModule{}, LessonRuns: []exportv9.LessonRun{}, Attempts: []exportv9.Attempt{},
		PaperAttempts: []exportv9.PaperAttempt{}, SheetAttempts: []exportv9.SheetAttempt{}, Choices: []exportv9.Choice{}, Evidence: []exportv9.EvidenceEntry{}, Works: []exportv9.WorkInfo{},
		StorageConsents: []exportv9.StorageConsent{}, ProblemReports: []exportv9.ProblemReport{},
		QuotaCounters: []exportv9.QuotaCounter{},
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
	e := ExportedProfile{Observations: map[string]map[int64][]byte{}}
	steps := []func() error{
		func() error { return exportModules(ctx, tx, profileID, &out) },
		func() error { return exportRuns(ctx, tx, profileID, &out) },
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

// exportGoal is the goal for the tutor in force, its items in order, each an
// area or a skill as it was set: an empty list while there is none.
func exportGoal(goal []GoalItem) []exportv9.GoalItem {
	out := make([]exportv9.GoalItem, len(goal))
	for i, item := range goal {
		if item.Area != "" {
			out[i].Area = &item.Area
		} else {
			out[i].Skill = &item.Skill
		}
	}
	return out
}

func exportModules(ctx context.Context, tx pgx.Tx, profileID string, out *exportv9.Profile) error {
	rows, err := tx.Query(ctx, `SELECT module_id, connected_at, task_skill FROM connected_modules WHERE profile_id = $1
		ORDER BY connected_at, module_id`, profileID)
	if err != nil {
		return fmt.Errorf("store: read the modules: %w", err)
	}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (exportv9.ConnectedModule, error) {
		var m exportv9.ConnectedModule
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

func exportRuns(ctx context.Context, tx pgx.Tx, profileID string, out *exportv9.Profile) error {
	rows, err := tx.Query(ctx, `SELECT id, lesson_id, module_id, module_version, package_digest, choice_id, started_at,
			last_action_at, end_reason, ended_at
		FROM lesson_runs WHERE profile_id = $1 ORDER BY started_at, id`, profileID)
	if err != nil {
		return fmt.Errorf("store: read the lesson runs: %w", err)
	}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (exportv9.LessonRun, error) {
		var run exportv9.LessonRun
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
var reasonCodes = map[int16]exportv9.ChoiceReasonCode{
	1: exportv9.ChoiceReasonCodeConsolidation, 2: exportv9.ChoiceReasonCodeNewSkill, 3: exportv9.ChoiceReasonCodeQueue,
	4: exportv9.ChoiceReasonCodeRepetition, 5: exportv9.ChoiceReasonCodeProbe, 6: exportv9.ChoiceReasonCodeSkillChosen,
	7: exportv9.ChoiceReasonCodeAuthorOrder, 8: exportv9.ChoiceReasonCodeOpenRun, 9: exportv9.ChoiceReasonCodeRotation,
	10: exportv9.ChoiceReasonCodeLessonChosen, 11: exportv9.ChoiceReasonCodeToGoal,
}

// exportChoices is the engine's choices of the profile that gave a task or a
// lesson and have their reason code: a choice of nothing is not exported, and
// one with no reason code has none to give.
func exportChoices(ctx context.Context, tx pgx.Tx, profileID string, out *exportv9.Profile) error {
	rows, err := tx.Query(ctx, `SELECT id, kind, chosen_at, module_id, task_id, lesson_id, reason_code, engine_version,
			learner_model_version, coalesce(digests, '{}'), coalesce(engine_digests, '{}'), modules_release, last_seq,
			grade, coalesce(pool_limited, false), map_skill, age_category, scope_module, goal_area, goal_skill
		FROM engine_choices WHERE profile_id = $1 AND kind IN ('task', 'lesson') AND reason_code IS NOT NULL
		ORDER BY chosen_at, id`, profileID)
	if err != nil {
		return fmt.Errorf("store: read the choices: %w", err)
	}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (exportv9.Choice, error) {
		var c exportv9.Choice
		var at time.Time
		var module, task, lesson *string
		var code int16
		var digests, engineDigests []string
		var release *string
		var lastSeq *int64
		var grade *int16
		var category, area, skill *string
		err := r.Scan(&c.ChoiceID, &c.Kind, &at, &module, &task, &lesson, &code, &c.EngineVersion, &c.LearnerModelVersion,
			&digests, &engineDigests, &release, &lastSeq, &grade, &c.PoolWithoutAi, &c.Skill, &category, &c.ModuleID, &area, &skill)
		if area != nil || skill != nil {
			c.GoalItem = &exportv9.GoalItem{Area: area, Skill: skill}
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
		c.PackageDigests = []exportv9.ChoicePackageDigest{}
		engine := map[string]bool{}
		for _, d := range engineDigests {
			engine[d] = true
		}
		for _, d := range digests {
			c.PackageDigests = append(c.PackageDigests, exportv9.ChoicePackageDigest{PackageDigest: d, EngineModule: engine[d]})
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
			c.AgeCategory = exportv9.AgeCategory(*category)
		}
		return c, err
	})
	if err != nil {
		return fmt.Errorf("store: read the choices: %w", err)
	}
	out.Choices = append(out.Choices, list...)
	return nil
}

func exportStorage(ctx context.Context, tx pgx.Tx, profileID string, out *exportv9.Profile) error {
	rows, err := tx.Query(ctx, `SELECT giver, text_version, on_at, off_at FROM work_storage_consents
		WHERE profile_id = $1 ORDER BY on_at, id`, profileID)
	if err != nil {
		return fmt.Errorf("store: read the storage of works: %w", err)
	}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (exportv9.StorageConsent, error) {
		var s exportv9.StorageConsent
		var version *int32
		var on time.Time
		var off *time.Time
		err := r.Scan(&s.Giver, &version, &on, &off)
		s.GivenAt, s.WithdrawnAt, s.Texts = timeOf(on), timeOrNil(off), []exportv9.TextRef{}
		if version != nil {
			s.Texts = append(s.Texts, exportv9.TextRef{ID: "storage-consent", Version: int64(*version)})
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
func exportWorks(ctx context.Context, tx pgx.Tx, profileID string, out *exportv9.Profile) error {
	works, err := ListWorks(ctx, tx, profileID)
	if err != nil {
		return err
	}
	for _, w := range works {
		out.Works = append(out.Works, exportv9.WorkInfo{AttemptID: exportv9.FileID(w.AttemptID),
			Kind: exportv9.WorkKind(w.Kind), StoredAt: timeOf(w.StoredAt), SizeBytes: w.SizeBytes})
	}
	return nil
}

// ReviewWithin is the term the operator reviews a problem report in.
const ReviewWithin = 3 * 24 * time.Hour

// exportReports is the profile's problem reports, by when they came: those of
// its attempts, and those of its portrait's letter, which name no attempt. A
// report of an attempt gone since has none to name, and is not exported.
func exportReports(ctx context.Context, tx pgx.Tx, profileID string, out *exportv9.Profile) error {
	rows, err := tx.Query(ctx, `SELECT id, attempt_id, reply, rung, words, kind, text, created_at, reviewed_at
		FROM problem_reports WHERE profile_id = $1 AND (attempt_id IS NOT NULL OR reply = 'portrait_letter')
		ORDER BY created_at, id`, profileID)
	if err != nil {
		return fmt.Errorf("store: read the reports: %w", err)
	}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (exportv9.ProblemReport, error) {
		var p exportv9.ProblemReport
		var rung *int16
		var at time.Time
		var reviewed *time.Time
		err := r.Scan(&p.ReportID, &p.AttemptID, &p.Reply, &rung, &p.Words, &p.Kind, &p.Text, &at, &reviewed)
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
func exportLetter(ctx context.Context, tx pgx.Tx, profileID string, out *exportv9.Profile) error {
	l, has, err := LetterOf(ctx, tx, profileID)
	if err != nil || !has {
		return err
	}
	letter := &exportv9.PortraitLetter{Paragraphs: make([]exportv9.LetterParagraph, len(l.Paragraphs)),
		Books: make([]exportv9.LetterBook, len(l.Books)), HardSkill: stringOrNil(l.HardSkill), WrittenAt: timeOf(l.WrittenAt),
		TaskCount: int64(l.TaskCount), EssayCount: int64(l.EssayCount), Language: l.Language}
	for i, paragraph := range l.Paragraphs {
		pieces := make([]exportv9.LetterPiece, len(paragraph))
		for j, p := range paragraph {
			pieces[j] = exportv9.LetterPiece{Text: p.Text, Skill: stringOrNil(p.Skill), Area: stringOrNil(p.Area)}
		}
		letter.Paragraphs[i] = exportv9.LetterParagraph{Pieces: pieces}
	}
	for i, b := range l.Books {
		letter.Books[i] = exportv9.LetterBook{ModuleID: b.Module, Title: b.Title, Author: b.Author, Why: b.Why}
	}
	out.PortraitLetter = letter
	return nil
}

// exportSheetAttempts is the profile's attempts of the tasks of modules on the
// sheet, open and closed, by when they began, each its module, its task and
// how it closed.
func exportSheetAttempts(ctx context.Context, tx pgx.Tx, profileID string, out *exportv9.Profile) error {
	rows, err := tx.Query(ctx, `SELECT id, sheet_module, sheet_task, started_at, close_reason, closed_at
		FROM attempts WHERE profile_id = $1 AND sheet_module IS NOT NULL ORDER BY started_at, id`, profileID)
	if err != nil {
		return fmt.Errorf("store: read the attempts of the sheet: %w", err)
	}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (exportv9.SheetAttempt, error) {
		var a exportv9.SheetAttempt
		var task string
		var begun time.Time
		var closed *time.Time
		var reason *string
		err := r.Scan(&a.AttemptID, &a.ModuleID, &task, &begun, &reason, &closed)
		a.Task, a.BegunAt, a.ClosedAt = a.ModuleID+"/task/"+task, timeOf(begun), timeOrNil(closed)
		if reason != nil {
			v := exportv9.SheetAttemptCloseReason(*reason)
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
			leading_question_at, correct_words_given
		FROM attempts WHERE profile_id = $1 AND kind = 'module' ORDER BY started_at, id`, profileID)
	if err != nil {
		return fmt.Errorf("store: read the attempts: %w", err)
	}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (ExportedAttempt, error) {
		var a ExportedAttempt
		var instance, segment *int
		var run *string
		var begun, last time.Time
		var closed, requestedAt, questionAt *time.Time
		var closeReason *string
		var task string
		err := r.Scan(&a.AttemptID, &a.PackageDigest, &a.ModuleID, &a.ModuleVersion, &a.ModuleFormatVersion,
			&a.ModuleKitVersion, &task, &instance, &a.ChoiceID, &run, &segment, &a.PreviousAttemptID, &begun, &last,
			&closeReason, &closed, &a.WrongAnswers, &requestedAt, &questionAt, &a.CorrectAnswerWordsGiven)
		a.Task = a.ModuleID + "/task/" + task
		a.BegunAt, a.LastActionAt, a.ClosedAt = timeOf(begun), timeOf(last), timeOrNil(closed)
		if instance != nil {
			v := int64(*instance)
			a.Instance = &v
		}
		if run != nil && segment != nil {
			a.Segment = &exportv9.AttemptSegment{LessonRunID: exportv9.ID(*run), Segment: int64(*segment)}
		}
		if closeReason != nil {
			reason := exportv9.AttemptCloseReason(*closeReason)
			a.CloseReason = &reason
			// The solution shown closes the attempt.
			if reason == exportv9.AttemptCloseReasonSolutionShown {
				a.SolutionShownAt = a.ClosedAt
			}
		}
		a.StepTechniqueIds, a.RequestedTechniqueIds, a.Traps = []string{}, []string{}, []string{}
		a.Rungs, a.Submissions = []exportv9.Rung{}, []exportv9.Submission{}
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
	at := map[exportv9.ID]attemptRows{}
	for i := range list {
		a := &list[i]
		at[a.AttemptID] = attemptRows{&a.Rungs, &a.Submissions, &a.EssaySubmissions, &a.Owed.Answers}
	}
	for i := range paper {
		p := &paper[i]
		at[p.Attempt.AttemptID] = attemptRows{&p.Attempt.Rungs, &p.Attempt.Submissions, nil, &p.Answers}
	}
	if err := exportAttemptRows(ctx, tx, profileID, at, e); err != nil {
		return err
	}
	e.Attempts, e.PaperAttempts = list, paper
	return nil
}

func exportPaperAttempts(ctx context.Context, tx pgx.Tx, profileID string) ([]ExportedPaperAttempt, error) {
	rows, err := tx.Query(ctx, `SELECT id, started_at, last_action_at, wrong_answers, correct_words_given
		FROM attempts WHERE profile_id = $1 AND kind = 'paper' AND closed_at IS NULL ORDER BY started_at, id`, profileID)
	if err != nil {
		return nil, fmt.Errorf("store: read the attempts of paper: %w", err)
	}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (ExportedPaperAttempt, error) {
		var p ExportedPaperAttempt
		var begun, last time.Time
		err := r.Scan(&p.Attempt.AttemptID, &begun, &last, &p.Attempt.WrongAnswers, &p.Attempt.CorrectAnswerWordsGiven)
		p.Attempt.BegunAt, p.Attempt.LastActionAt = timeOf(begun), timeOf(last)
		p.Attempt.Rungs, p.Attempt.Submissions = []exportv9.Rung{}, []exportv9.Submission{}
		return p, err
	})
	if err != nil {
		return nil, fmt.Errorf("store: read the attempts of paper: %w", err)
	}
	return list, nil
}

// attemptRows is where an attempt's rungs, submissions and their answers go;
// one of paper has no essay.
type attemptRows struct {
	rungs       *[]exportv9.Rung
	submissions *[]exportv9.Submission
	essays      *[]exportv9.RubricSubmission
	answers     *[][]byte
}

// exportAttemptRows reads the rungs and the submissions of the profile's
// attempts, in two queries, and gives each attempt of at its own: a submission
// of an essay among its essay_submissions, with neither an answer nor an
// observation to tell.
func exportAttemptRows(ctx context.Context, tx pgx.Tx, profileID string, at map[exportv9.ID]attemptRows, e *ExportedProfile) error {
	rows, err := tx.Query(ctx, `SELECT attempt_id, rung, source, words, explained_at IS NOT NULL, explained_source
		FROM attempt_rungs WHERE profile_id = $1 ORDER BY attempt_id, rung`, profileID)
	if err != nil {
		return fmt.Errorf("store: read the rungs: %w", err)
	}
	type rung struct {
		attempt exportv9.ID
		exportv9.Rung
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
	rows, err = tx.Query(ctx, `SELECT attempt_id, number, submitted_at, answer, observation, essay_end, marks, words_source
		FROM submissions WHERE profile_id = $1 ORDER BY attempt_id, number`, profileID)
	if err != nil {
		return fmt.Errorf("store: read the submissions: %w", err)
	}
	type submission struct {
		attempt     exportv9.ID
		number      int64
		at          time.Time
		answer      []byte
		observation []byte
		essay       *string
		marks       []string
		source      *string
	}
	subs, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (submission, error) {
		var s submission
		err := r.Scan(&s.attempt, &s.number, &s.at, &s.answer, &s.observation, &s.essay, &s.marks, &s.source)
		return s, err
	})
	if err != nil {
		return fmt.Errorf("store: read the submissions: %w", err)
	}
	for _, s := range subs {
		a, ok := at[s.attempt]
		if !ok || s.essay != nil && a.essays == nil {
			continue
		}
		if s.essay != nil {
			// A submission of an essay: how it ended, and beside feedback the marks by
			// the numbers of the criteria and the source of the words.
			e := exportv9.RubricSubmission{SubmittedAt: timeOf(s.at), End: exportv9.RubricSubmissionEnd(*s.essay)}
			for _, m := range s.marks {
				e.CriterionMarks = append(e.CriterionMarks, exportv9.RubricSubmissionCriterionMarks(m))
			}
			if s.source != nil {
				source := exportv9.RubricSubmissionFeedbackSource(*s.source)
				e.FeedbackSource = &source
			}
			*a.essays = append(*a.essays, e)
			continue
		}
		*a.submissions = append(*a.submissions, exportv9.Submission{Number: s.number, SubmittedAt: timeOf(s.at)})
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
func exportJournal(ctx context.Context, tx pgx.Tx, profileID string, out *exportv9.Profile, e *ExportedProfile) error {
	rows, err := tx.Query(ctx, `SELECT seq, attempt_id, correction_id, goal_set_id, package_digest, module_id, recorded_at, evidence
		FROM evidence WHERE profile_id = $1 ORDER BY seq`, profileID)
	if err != nil {
		return fmt.Errorf("store: read the evidence: %w", err)
	}
	type entry struct {
		exportv9.EvidenceEntry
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
	err = tx.QueryRow(ctx, `SELECT state, learner_model_version, modules_release, format_window, last_seq
		FROM skill_states WHERE profile_id = $1`, profileID).Scan(&e.State, &version, &release, &window, &out.State.LastSeq)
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
	out.State.Modules = []exportv9.StateEntryModule{}
	return nil
}

// exportCounters is every counter of the quota the table keeps of the owner of
// column, by the beginning of its day: spent and in reserve, in whole
// micro-dollars, as the database keeps them.
func exportCounters(ctx context.Context, tx pgx.Tx, table, column, id string) ([]exportv9.QuotaCounter, error) {
	rows, err := tx.Query(ctx, `SELECT day_start, spent_micro_usd, reserved_micro_usd FROM `+table+`
		WHERE `+column+` = $1 ORDER BY day_start`, id)
	if err != nil {
		return nil, fmt.Errorf("store: read the counters of the quota: %w", err)
	}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (exportv9.QuotaCounter, error) {
		var c exportv9.QuotaCounter
		var start time.Time
		err := r.Scan(&start, &c.SpentMicroUsd, &c.ReservedMicroUsd)
		c.DayStart = timeOf(start)
		return c, err
	})
	if err != nil {
		return nil, fmt.Errorf("store: read the counters of the quota: %w", err)
	}
	return append([]exportv9.QuotaCounter{}, list...), nil
}
