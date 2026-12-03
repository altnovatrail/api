package store_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/altnovatrail/api/internal/store"
)

// The row of the cache is made when a profile has none, held and written; the
// attempts that owe evidence are those of the packages named that close with
// evidence and have none yet, in the order they closed; the journal is numbered
// one after another; the progress pages the attempts newest first.
func TestTheModelsRowsAreWrittenAndRead(t *testing.T) {
	t.Parallel()

	e := newE3(t)
	ctx := t.Context()
	at := time.Now().UTC().Truncate(time.Microsecond).Add(-time.Hour)
	// The profile of the image before has no row of the cache.
	if _, err := e.pool.Exec(ctx, `DELETE FROM skill_states WHERE profile_id = $1`, e.profileID); err != nil {
		t.Fatal(err)
	}
	owes, err := e.attempt(t, "choice_id, close_reason, closed_at, wrong_answers", e.choice(t, "task"), "left", at, 1)
	if err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]any{{"left", at, 0}, {"done", at, 0}} {
		if _, err := e.attempt(t, "choice_id, close_reason, closed_at, wrong_answers", append([]any{e.choice(t, "task")}, args...)...); err != nil {
			t.Fatal(err)
		}
	}
	// Read as it is, a profile with no row has the cache never written, and no row is made.
	if read, err := store.SkillStateOf(ctx, e.pool, e.profileID); err != nil || read.State != nil || read.Mark != (store.Mark{}) || read.LastSeq != 0 {
		t.Errorf("SkillStateOf of a profile with no row = %+v, %v", read, err)
	}
	var rows int
	if err := e.pool.QueryRow(ctx, `SELECT count(*) FROM skill_states WHERE profile_id = $1`, e.profileID).Scan(&rows); err != nil || rows != 0 {
		t.Errorf("SkillStateOf made %d rows, %v", rows, err)
	}
	err = pgx.BeginFunc(ctx, e.pool, func(tx pgx.Tx) error {
		held, err := store.HoldSkillState(ctx, tx, e.profileID)
		if err != nil || held.LastSeq != 0 || held.State != nil || held.Mark != (store.Mark{}) {
			t.Errorf("HoldSkillState of a profile with no row = %+v, %v", held, err)
		}
		if none, err := store.OwedAttempts(ctx, tx, e.profileID, []string{"sha256:" + "b"}); err != nil || len(none) != 0 {
			t.Errorf("OwedAttempts of other packages = %+v, %v", none, err)
		}
		owed, err := store.OwedAttempts(ctx, tx, e.profileID, []string{digest})
		if err != nil || len(owed) != 1 || owed[0].ID != owes || owed[0].WrongAnswers != 1 || owed[0].CloseReason != "left" {
			t.Fatalf("OwedAttempts = %+v, %v; want the one left with a wrong answer", owed, err)
		}
		if seq, err := store.AppendEvidence(ctx, tx, e.profileID, owed[0], []byte{1}, at); err != nil || seq != 1 {
			t.Errorf("AppendEvidence = %d, %v", seq, err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	// One attempt, one piece of evidence.
	err = pgx.BeginFunc(ctx, e.pool, func(tx pgx.Tx) error {
		_, err := store.AppendEvidence(ctx, tx, e.profileID, store.Owed{ID: owes, PackageDigest: digest, ModuleID: "example/m"}, []byte{1}, at)
		return err
	})
	if sqlstate(err) != "23505" {
		t.Errorf("a second piece of evidence of the attempt = %v, want a unique violation", err)
	}
	err = pgx.BeginFunc(ctx, e.pool, func(tx pgx.Tx) error {
		journal, err := store.Journal(ctx, tx, e.profileID, 0)
		if err != nil || len(journal) != 1 || journal[0].AttemptID != owes || !journal[0].ClosedAt.Equal(at) {
			t.Errorf("Journal = %+v, %v", journal, err)
		}
		if modules, err := store.JournalModules(ctx, tx, e.profileID); err != nil || len(modules) != 1 || modules[0] != "example/m" {
			t.Errorf("JournalModules = %v, %v", modules, err)
		}
		mark := store.Mark{LearnerModel: "v0.1.4", Release: "v0.1.0", Window: "0.4"}
		if err := store.WriteSkillState(ctx, tx, e.profileID, store.SkillState{State: []byte{2}, Mark: mark, LastSeq: 1}); err != nil {
			return err
		}
		held, err := store.HoldSkillState(ctx, tx, e.profileID)
		if err != nil || held.LastSeq != 1 || held.Mark != mark || len(held.State) != 1 {
			t.Errorf("the cache written = %+v, %v", held, err)
		}
		if read, err := store.SkillStateOf(ctx, tx, e.profileID); err != nil || read.LastSeq != 1 || read.Mark != mark || len(read.State) != 1 {
			t.Errorf("SkillStateOf of the cache written = %+v, %v", read, err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	if ids, err := store.ProfilesOwingEvidence(ctx, e.pool, []string{digest}, "", 10); err != nil || len(ids) != 0 {
		t.Errorf("ProfilesOwingEvidence once the evidence is in = %v, %v; want none", ids, err)
	}
	if grade, err := store.ProfileGrade(ctx, e.pool, e.profileID); err != nil || grade != nil {
		t.Errorf("ProfileGrade = %v, %v; want none", grade, err)
	}
	if _, err := store.ProfileGrade(ctx, e.pool, "00000000-0000-0000-0000-000000000000"); !errors.Is(err, store.ErrNoProfile) {
		t.Errorf("ProfileGrade of none = %v, want ErrNoProfile", err)
	}
	if created, err := store.ProfileCreated(ctx, e.pool, e.profileID); err != nil || time.Since(created) > time.Hour || time.Since(created) < 0 {
		t.Errorf("ProfileCreated = %v, %v; want a moment ago", created, err)
	}
	if _, err := store.ProfileCreated(ctx, e.pool, "00000000-0000-0000-0000-000000000000"); !errors.Is(err, store.ErrNoProfile) {
		t.Errorf("ProfileCreated of none = %v, want ErrNoProfile", err)
	}
	err = pgx.BeginFunc(ctx, e.pool, func(tx pgx.Tx) error {
		_, err := store.HoldSkillState(ctx, tx, "00000000-0000-0000-0000-000000000000")
		return err
	})
	if !errors.Is(err, store.ErrNoProfile) {
		t.Errorf("HoldSkillState of no profile = %v, want ErrNoProfile", err)
	}
	gone, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := store.SkillStateOf(gone, e.pool, e.profileID); !errors.Is(err, context.Canceled) {
		t.Errorf("SkillStateOf on a request gone = %v, want its failure", err)
	}

	page, err := store.ProgressPage(ctx, e.pool, e.profileID, nil, 2)
	if err != nil || len(page) != 2 || page[0].StartedAt.Before(page[1].StartedAt) ||
		page[0].PackageDigest != digest || page[1].PackageDigest != digest {
		t.Fatalf("ProgressPage = %+v, %v", page, err)
	}
	rest, err := store.ProgressPage(ctx, e.pool, e.profileID, &store.Cursor{StartedAt: page[1].StartedAt, ID: page[1].ID}, 2)
	if err != nil || len(rest) != 1 || rest[0].ID == page[0].ID || rest[0].ID == page[1].ID {
		t.Errorf("the page after = %+v, %v", rest, err)
	}
}

// A profile owes evidence while an attempt of it does, and the profiles go by ID,
// a page at a time.
func TestTheProfilesThatOweEvidenceGoByID(t *testing.T) {
	t.Parallel()

	e := newE3(t)
	if _, err := e.attempt(t, "choice_id, close_reason, closed_at", e.choice(t, "task"), "correct", time.Now()); err != nil {
		t.Fatal(err)
	}
	ids, err := store.ProfilesOwingEvidence(t.Context(), e.pool, []string{digest}, "", 10)
	if err != nil || len(ids) != 1 || ids[0] != e.profileID {
		t.Errorf("ProfilesOwingEvidence = %v, %v", ids, err)
	}
	if after, err := store.ProfilesOwingEvidence(t.Context(), e.pool, []string{digest}, e.profileID, 10); err != nil || len(after) != 0 {
		t.Errorf("the page after = %v, %v", after, err)
	}
}

// The statements of the model that fail are their failures.
func TestTheStatementsOfTheModelFail(t *testing.T) {
	t.Parallel()

	e := newE3(t)
	ctx := t.Context()
	for failOn, call := range map[string]func(tx pgx.Tx) error{
		"FOR KEY SHARE": func(tx pgx.Tx) error {
			_, err := store.HoldSkillState(ctx, tx, e.profileID)
			return err
		},
		"INSERT INTO skill_states": func(tx pgx.Tx) error {
			_, err := store.HoldSkillState(ctx, tx, e.profileID)
			return err
		},
		"FROM skill_states WHERE": func(tx pgx.Tx) error {
			_, err := store.HoldSkillState(ctx, tx, e.profileID)
			return err
		},
		"UPDATE skill_states": func(tx pgx.Tx) error {
			return store.WriteSkillState(ctx, tx, e.profileID, store.SkillState{})
		},
		"FROM attempts a WHERE a.profile_id = $1": func(tx pgx.Tx) error {
			_, err := store.OwedAttempts(ctx, tx, e.profileID, nil)
			return err
		},
		"FROM evidence e LEFT JOIN": func(tx pgx.Tx) error {
			_, err := store.Journal(ctx, tx, e.profileID, 0)
			return err
		},
		"DISTINCT module_id": func(tx pgx.Tx) error {
			_, err := store.JournalModules(ctx, tx, e.profileID)
			return err
		},
		"INSERT INTO evidence": func(tx pgx.Tx) error {
			_, err := store.AppendEvidence(ctx, tx, e.profileID, store.Owed{}, nil, time.Now())
			return err
		},
		"INSERT INTO evidence (profile_id, seq, correction_id": func(tx pgx.Tx) error {
			_, err := store.AppendCorrection(ctx, tx, e.profileID, digest, "example/m", nil, time.Now())
			return err
		},
		"INSERT INTO evidence (profile_id, seq, goal_set_id": func(tx pgx.Tx) error {
			_, err := store.AppendGoalSet(ctx, tx, e.profileID, nil, time.Now())
			return err
		},
		"correction_id IS NOT NULL AND": func(tx pgx.Tx) error {
			_, err := store.Corrections(ctx, tx, e.profileID, "")
			return err
		},
		"SELECT grade": func(tx pgx.Tx) error {
			_, err := store.ProfileGrade(ctx, tx, e.profileID)
			return err
		},
		"SELECT created_at FROM profiles": func(tx pgx.Tx) error {
			_, err := store.ProfileCreated(ctx, tx, e.profileID)
			return err
		},
		"DISTINCT a.profile_id": func(tx pgx.Tx) error {
			_, err := store.ProfilesOwingEvidence(ctx, tx, nil, "", 1)
			return err
		},
		"ORDER BY a.started_at DESC": func(tx pgx.Tx) error {
			_, err := store.ProgressPage(ctx, tx, e.profileID, nil, 1)
			return err
		},
	} {
		tx, err := (&flaky{Pool: e.pool, failOn: failOn}).Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err := call(tx); !errors.Is(err, errDown) {
			t.Errorf("on %q: %v, want the failure", failOn, err)
		}
		_ = tx.Rollback(ctx)
	}
}

// An adult's correction of a level is a row of the journal of no attempt, under
// an ID of its own and the next number, read by module, in the order of the
// modules' IDs byte by byte and of the journal; it goes with its profile, and a
// row of both an attempt and a correction, or of neither, is refused.
func TestACorrectionIsARowOfTheJournal(t *testing.T) {
	t.Parallel()

	e := newE3(t)
	ctx := t.Context()
	at := time.Now().UTC().Truncate(time.Second)
	err := pgx.BeginFunc(ctx, e.pool, func(tx pgx.Tx) error {
		for i, c := range []store.Correction{{"example/m", []byte{1}}, {"Example/b", []byte{2}}, {"example/m", []byte{3}}} {
			if seq, err := store.AppendCorrection(ctx, tx, e.profileID, digest, c.ModuleID, c.Evidence, at); err != nil || seq != int64(i+1) {
				t.Errorf("AppendCorrection %d = %d, %v", i, seq, err)
			}
		}
		journal, err := store.Journal(ctx, tx, e.profileID, 1)
		if err != nil || len(journal) != 2 || journal[0].AttemptID != "" || !journal[0].ClosedAt.IsZero() ||
			journal[0].ModuleID != "Example/b" || journal[0].PackageDigest != digest {
			t.Errorf("Journal of corrections = %+v, %v", journal, err)
		}
		all, err := store.Corrections(ctx, tx, e.profileID, "")
		if err != nil || len(all) != 3 || all[0].ModuleID != "Example/b" || all[1].Evidence[0] != 1 || all[2].Evidence[0] != 3 {
			t.Errorf("Corrections = %+v, %v; want Example/b, then example/m in the order of the journal", all, err)
		}
		if one, err := store.Corrections(ctx, tx, e.profileID, "Example/b"); err != nil || len(one) != 1 || one[0].Evidence[0] != 2 {
			t.Errorf("Corrections of Example/b = %+v, %v", one, err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	owes, err := e.attempt(t, "choice_id, close_reason, closed_at, wrong_answers", e.choice(t, "task"), "left", at, 1)
	if err != nil {
		t.Fatal(err)
	}
	for _, values := range []string{"$2::uuid, gen_random_uuid()", "nullif($2::uuid, $2::uuid), NULL"} {
		_, err := e.pool.Exec(ctx, `INSERT INTO evidence (profile_id, seq, attempt_id, correction_id, package_digest, module_id, evidence)
			VALUES ($1, 9, `+values+`, $3, 'example/m', '\x01')`, e.profileID, owes, digest)
		if sqlstate(err) != "23514" {
			t.Errorf("a row of %s = %v, want a check violation", values, err)
		}
	}
	if _, err := e.pool.Exec(ctx, `DELETE FROM profiles WHERE id = $1`, e.profileID); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := e.pool.QueryRow(ctx, `SELECT count(*) FROM evidence WHERE profile_id = $1`, e.profileID).Scan(&n); err != nil || n != 0 {
		t.Errorf("the journal of a profile deleted holds %d rows, %v", n, err)
	}
}

// A goal set is a row of the journal of no attempt, no correction, no module and
// no package, under an ID of its own and the next number: the journal gives it
// with the three empty, the modules of the journal and the corrections leave it
// out, it is only added to and goes with its profile. A goal set that names a
// module or a package, a row of no module that is no goal set, and a row of a
// goal set and an attempt or a correction are refused.
func TestAGoalSetIsARowOfNoModule(t *testing.T) {
	t.Parallel()

	e := newE3(t)
	ctx := t.Context()
	at := time.Now().UTC().Truncate(time.Second)
	err := pgx.BeginFunc(ctx, e.pool, func(tx pgx.Tx) error {
		if seq, err := store.AppendCorrection(ctx, tx, e.profileID, digest, "example/m", []byte{1}, at); err != nil || seq != 1 {
			t.Errorf("AppendCorrection = %d, %v", seq, err)
		}
		if seq, err := store.AppendGoalSet(ctx, tx, e.profileID, []byte{2}, at); err != nil || seq != 2 {
			t.Errorf("AppendGoalSet = %d, %v", seq, err)
		}
		journal, err := store.Journal(ctx, tx, e.profileID, 0)
		if err != nil || len(journal) != 2 || journal[0].GoalSet || !journal[1].GoalSet || journal[1].AttemptID != "" ||
			journal[1].ModuleID != "" || journal[1].PackageDigest != "" || !journal[1].ClosedAt.IsZero() || journal[1].Evidence[0] != 2 {
			t.Errorf("Journal = %+v, %v; want the correction, then the goal set of no module", journal, err)
		}
		if modules, err := store.JournalModules(ctx, tx, e.profileID); err != nil || len(modules) != 1 || modules[0] != "example/m" {
			t.Errorf("JournalModules = %q, %v; want example/m alone", modules, err)
		}
		if all, err := store.Corrections(ctx, tx, e.profileID, ""); err != nil || len(all) != 1 || all[0].Evidence[0] != 1 {
			t.Errorf("Corrections = %+v, %v; want the correction alone", all, err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	owes, err := e.attempt(t, "choice_id, close_reason, closed_at, wrong_answers", e.choice(t, "task"), "left", at, 1)
	if err != nil {
		t.Fatal(err)
	}
	for _, values := range []string{
		"NULL, NULL, gen_random_uuid(), $3, 'example/m'",
		"NULL, NULL, gen_random_uuid(), NULL, 'example/m'",
		"NULL, NULL, gen_random_uuid(), $3, NULL",
		"$2::uuid, NULL, NULL, NULL, NULL",
		"NULL, gen_random_uuid(), NULL, $3, NULL",
		"$2::uuid, NULL, gen_random_uuid(), NULL, NULL",
		"NULL, gen_random_uuid(), gen_random_uuid(), NULL, NULL",
	} {
		_, err := e.pool.Exec(ctx, `INSERT INTO evidence (profile_id, seq, attempt_id, correction_id, goal_set_id, package_digest, module_id, evidence)
			VALUES ($1, 9, `+strings.NewReplacer("$2", "'"+owes+"'", "$3", "'"+digest+"'").Replace(values)+`, '\x01')`,
			e.profileID)
		if sqlstate(err) != "23514" {
			t.Errorf("a row of %s = %v, want a check violation", values, err)
		}
	}
	if _, err := e.pool.Exec(ctx, `UPDATE evidence SET evidence = '\x03' WHERE profile_id = $1 AND goal_set_id IS NOT NULL`, e.profileID); sqlstate(err) != "23001" {
		t.Errorf("a goal set changed = %v, want it refused", err)
	}
	if _, err := e.pool.Exec(ctx, `DELETE FROM profiles WHERE id = $1`, e.profileID); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := e.pool.QueryRow(ctx, `SELECT count(*) FROM evidence WHERE profile_id = $1`, e.profileID).Scan(&n); err != nil || n != 0 {
		t.Errorf("the journal of a profile deleted holds %d rows, %v", n, err)
	}
}
