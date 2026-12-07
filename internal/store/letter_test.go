package store_test

import (
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/altnovatrail/spec/types/exportv11"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/altnovatrail/api/internal/store"
)

// A profile keeps one letter: the first is written once, a later one in place
// of the one its request read, and a letter written since that read stays;
// the letter is read as it was written, and a profile gone has none to write.
func TestAProfileKeepsItsLastLetter(t *testing.T) {
	t.Parallel()

	e := newE3(t)
	if _, has, err := store.LetterOf(t.Context(), e.pool, e.profileID); err != nil || has {
		t.Fatalf("a new profile's letter: %v, %v", has, err)
	}
	at := time.Date(2026, 6, 10, 12, 0, 0, 0, time.UTC)
	letter := func(written time.Time, hard string, books ...store.LetterBook) store.Letter {
		return store.Letter{Paragraphs: [][]store.LetterPiece{{{Text: "Most in "}, {Text: "Adding", Skill: "example/m/skill/adding"}},
			{{Text: "Hard in "}, {Text: "numbers", Area: "numbers"}}, {{Text: "Advice."}}},
			Books: books, HardSkill: hard, WrittenAt: written, Language: "ru-RU", TaskCount: 12, EssayCount: 1}
	}
	replace := func(basedOn *time.Time, l store.Letter) bool {
		t.Helper()
		var wrote bool
		if err := pgx.BeginFunc(t.Context(), e.pool, func(tx pgx.Tx) error {
			var err error
			wrote, err = store.ReplaceLetter(t.Context(), tx, e.profileID, basedOn, l)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return wrote
	}
	first := letter(at, "example/m/skill/adding", store.LetterBook{Module: "example/m", Title: "One", Author: "A. Example", Why: "Why."})
	if !replace(nil, first) {
		t.Fatal("the first letter was not written")
	}
	if replace(nil, letter(at.Add(time.Minute), "")) {
		t.Error("a second first letter was written over the first")
	}
	got, has, err := store.LetterOf(t.Context(), e.pool, e.profileID)
	written := got.WrittenAt
	got.WrittenAt = first.WrittenAt
	if err != nil || !has || !written.Equal(first.WrittenAt) || !reflect.DeepEqual(got, first) {
		t.Errorf("the letter = %+v, %v, %v; want %+v", got, has, err, first)
	}
	stale := at.Add(-time.Hour)
	if replace(&stale, letter(at.Add(time.Hour), "")) {
		t.Error("a letter based on another was written")
	}
	next := letter(at.AddDate(0, 0, 1), "")
	if !replace(&at, next) {
		t.Fatal("the next letter was not written")
	}
	if got, _, _ := store.LetterOf(t.Context(), e.pool, e.profileID); got.HardSkill != "" || len(got.Books) != 0 || !got.WrittenAt.Equal(next.WrittenAt) {
		t.Errorf("the next letter = %+v", got)
	}
	err = pgx.BeginFunc(t.Context(), e.pool, func(tx pgx.Tx) error {
		_, err := store.ReplaceLetter(t.Context(), tx, uuid.NewString(), nil, first)
		return err
	})
	if !errors.Is(err, store.ErrNoProfile) {
		t.Errorf("a letter of no profile: %v, want ErrNoProfile", err)
	}
}

// The tasks a letter does not rest on are the attempts closed after it was
// written that give evidence, of any module, but for one closed "unchecked".
func TestTheTasksAfterALetterAreThoseClosedAfterIt(t *testing.T) {
	t.Parallel()

	e := newE3(t)
	moment := time.Date(2026, 6, 10, 12, 0, 0, 0, time.UTC)
	ids := map[string]string{}
	for name, a := range map[string]struct {
		closed time.Time
		reason string
		wrong  int
	}{
		"before":    {moment.Add(-time.Minute), "correct", 0},
		"at":        {moment, "correct", 0},
		"after":     {moment.Add(time.Minute), "correct", 0},
		"wrong":     {moment.Add(2 * time.Minute), "left", 1},
		"left":      {moment.Add(3 * time.Minute), "left", 0},
		"unchecked": {moment.Add(4 * time.Minute), "unchecked", 0},
	} {
		started := a.closed.Add(-time.Hour)
		id, err := e.attempt(t, `choice_id, started_at, last_action_at, close_reason, closed_at, wrong_answers`,
			e.choice(t, "task"), started, a.closed, a.reason, a.closed, a.wrong)
		if err != nil {
			t.Fatal(err)
		}
		ids[name] = id
	}
	got, err := store.AnsweredAfter(t.Context(), e.pool, e.profileID, moment)
	if err != nil {
		t.Fatal(err)
	}
	var have []string
	for _, p := range got {
		have = append(have, p.ID)
		if p.Essay {
			t.Errorf("the attempt %s is an essay", p.ID)
		}
	}
	if want := []string{ids["after"], ids["wrong"]}; !reflect.DeepEqual(have, want) {
		t.Errorf("the tasks after = %v, want %v", have, want)
	}
}

// A report of a problem with the portrait's letter names no attempt and keeps
// up to 8000 characters of its words, while a report on an attempt keeps up to
// 4000, as the database holds them.
func TestAReportOfTheLetterKeepsItsBounds(t *testing.T) {
	t.Parallel()

	r := newRich(t)
	write := func(rep store.Report) error {
		rep.Kind, rep.CreatedAt = "wrong", time.Now()
		return pgx.BeginFunc(t.Context(), r.pool, func(tx pgx.Tx) error {
			_, err := store.WriteReport(t.Context(), tx, r.account, r.profile, rep)
			return err
		})
	}
	if err := write(store.Report{Reply: "portrait_letter", Words: strings.Repeat("w", 8000)}); err != nil {
		t.Errorf("a report of the letter of 8000 characters = %v", err)
	}
	var attempt *string
	if err := r.pool.QueryRow(t.Context(), `SELECT attempt_id FROM problem_reports WHERE reply = 'portrait_letter'`).Scan(&attempt); err != nil ||
		attempt != nil {
		t.Errorf("the report of the letter names the attempt %v, %v", attempt, err)
	}
	for name, bad := range map[string]store.Report{
		"of the letter, 8001 characters": {Reply: "portrait_letter", Words: strings.Repeat("w", 8001)},
		"of the letter, with an attempt": {Reply: "portrait_letter", Words: "w", AttemptID: r.attempt},
		"of an attempt, 4001 characters": {Reply: "correct_answer", Words: strings.Repeat("w", 4001), AttemptID: r.attempt},
		"of the letter, with no words":   {Reply: "portrait_letter"},
		"of an attempt, naming none":     {Reply: "correct_answer", Words: "w"},
	} {
		if err := write(bad); err == nil {
			t.Errorf("a report %s was kept", name)
		}
	}
}

// The export carries the profile's portrait's letter as it was written — its
// pieces naming a skill or an area, its books, the skill where it is hard —,
// and a report of a problem with it, which names no attempt.
func TestTheExportCarriesTheLetter(t *testing.T) {
	t.Parallel()

	r := newRich(t)
	at := time.Date(2026, 6, 10, 12, 0, 0, 0, time.UTC)
	err := pgx.BeginFunc(t.Context(), r.pool, func(tx pgx.Tx) error {
		if _, err := store.ReplaceLetter(t.Context(), tx, r.profile, nil, store.Letter{Paragraphs: [][]store.LetterPiece{
			{{Text: "Most in "}, {Text: "Adding", Skill: "example/m/skill/adding"}}, {{Text: "Hard in "}, {Text: "numbers", Area: "numbers"}},
			{{Text: "Advice."}}}, Books: []store.LetterBook{{Module: "example/m", Title: "One", Author: "A. Example", Why: "Why."}},
			HardSkill: "example/m/skill/adding", WrittenAt: at, Language: "ru-RU", TaskCount: 12, EssayCount: 1}); err != nil {
			return err
		}
		_, err := store.WriteReport(t.Context(), tx, r.account, r.profile, store.Report{Reply: "portrait_letter", Words: "The letter.",
			Kind: "wrong", CreatedAt: at})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	var p exportv11.Profile
	if err := pgx.BeginFunc(t.Context(), r.pool, func(tx pgx.Tx) error {
		e, err := store.ExportProfile(t.Context(), tx, r.account, r.profile)
		p = e.Profile
		return err
	}); err != nil {
		t.Fatal(err)
	}
	skill, area, hard := "example/m/skill/adding", "numbers", "example/m/skill/adding"
	want := &exportv11.PortraitLetter{Paragraphs: []exportv11.LetterParagraph{
		{Pieces: []exportv11.LetterPiece{{Text: "Most in "}, {Text: "Adding", Skill: &skill}}},
		{Pieces: []exportv11.LetterPiece{{Text: "Hard in "}, {Text: "numbers", Area: &area}}},
		{Pieces: []exportv11.LetterPiece{{Text: "Advice."}}},
	}, Books: []exportv11.LetterBook{{ModuleID: "example/m", Title: "One", Author: "A. Example", Why: "Why."}},
		HardSkill: &hard, WrittenAt: "2026-06-10T12:00:00Z", TaskCount: 12, EssayCount: 1, Language: "ru-RU"}
	if !reflect.DeepEqual(p.PortraitLetter, want) {
		t.Errorf("the letter exported = %+v, want %+v", p.PortraitLetter, want)
	}
	var letterReports int
	for _, report := range p.ProblemReports {
		if report.Reply == exportv11.ProblemReportReplyPortraitLetter && report.AttemptID == nil && report.Rung == nil {
			letterReports++
		}
	}
	if len(p.ProblemReports) != 2 || letterReports != 1 {
		t.Errorf("the reports = %+v, want the rung's and the letter's, of no attempt", p.ProblemReports)
	}
}
