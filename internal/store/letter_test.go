package store_test

import (
	"errors"
	"reflect"
	"testing"
	"time"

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
