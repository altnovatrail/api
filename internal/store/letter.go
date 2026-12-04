package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// Letter is a profile's portrait's letter as api keeps it: its three
// paragraphs, each of pieces; its books, none to three; the full ID of the
// skill where it is hard, empty when it names none; when it was written; the
// language it is written in; and the tasks and the essays of the window it
// rests on.
type Letter struct {
	Paragraphs [][]LetterPiece
	Books      []LetterBook
	HardSkill  string
	WrittenAt  time.Time
	Language   string
	TaskCount  int
	EssayCount int
}

// LetterPiece is a piece of a paragraph of a letter: words, or the name of a
// skill by its full ID or of an area by its code, with the words written for
// it.
type LetterPiece struct {
	Text  string `json:"text"`
	Skill string `json:"skill,omitempty"`
	Area  string `json:"area,omitempty"`
}

// LetterBook is a book a letter offers: its module, its title and author as
// the module's reading list writes them, and why.
type LetterBook struct {
	Module string `json:"module"`
	Title  string `json:"title"`
	Author string `json:"author"`
	Why    string `json:"why"`
}

// LetterOf is the profile's letter, read as it is, and whether it has one.
func LetterOf(ctx context.Context, db Querier, profileID string) (Letter, bool, error) {
	var l Letter
	var paragraphs, books []byte
	var hard *string
	err := db.QueryRow(ctx, `SELECT paragraphs, books, hard_skill, written_at, language, task_count, essay_count
		FROM portrait_letters WHERE profile_id = $1`, profileID).
		Scan(&paragraphs, &books, &hard, &l.WrittenAt, &l.Language, &l.TaskCount, &l.EssayCount)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return Letter{}, false, nil
	case err != nil:
		return Letter{}, false, fmt.Errorf("store: read the portrait's letter: %w", err)
	}
	if err := errors.Join(json.Unmarshal(paragraphs, &l.Paragraphs), json.Unmarshal(books, &l.Books)); err != nil {
		return Letter{}, false, fmt.Errorf("store: read the portrait's letter: %w", err)
	}
	l.HardSkill = deref(hard)
	return l, true, nil
}

// ReplaceLetter writes the profile's letter l in place of the one written at
// basedOn, which the request that wrote l read, or as its first when basedOn is
// nil, and says whether it wrote it: a letter written since by another request
// stays, and l is not written. A profile gone is ErrNoProfile.
func ReplaceLetter(ctx context.Context, tx pgx.Tx, profileID string, basedOn *time.Time, l Letter) (bool, error) {
	paragraphs, err := json.Marshal(l.Paragraphs)
	if err != nil {
		return false, fmt.Errorf("store: write the portrait's letter: %w", err)
	}
	books := []byte("[]")
	if len(l.Books) > 0 {
		if books, err = json.Marshal(l.Books); err != nil {
			return false, fmt.Errorf("store: write the portrait's letter: %w", err)
		}
	}
	var hard *string
	if l.HardSkill != "" {
		hard = &l.HardSkill
	}
	var id string
	err = tx.QueryRow(ctx, `SELECT id FROM profiles WHERE id = $1 FOR KEY SHARE`, profileID).Scan(&id)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return false, ErrNoProfile
	case err != nil:
		return false, fmt.Errorf("store: hold the profile: %w", err)
	}
	tag, err := tx.Exec(ctx, `INSERT INTO portrait_letters (profile_id, paragraphs, books, hard_skill, written_at, language,
			task_count, essay_count)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
		ON CONFLICT (profile_id) DO UPDATE SET paragraphs = EXCLUDED.paragraphs, books = EXCLUDED.books,
			hard_skill = EXCLUDED.hard_skill, written_at = EXCLUDED.written_at, language = EXCLUDED.language,
			task_count = EXCLUDED.task_count, essay_count = EXCLUDED.essay_count
		WHERE portrait_letters.written_at = $9`,
		profileID, paragraphs, books, hard, l.WrittenAt, l.Language, l.TaskCount, l.EssayCount, basedOn)
	if err != nil {
		return false, fmt.Errorf("store: write the portrait's letter: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}
