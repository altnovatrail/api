package store_test

import (
	"strings"
	"testing"
	"time"

	"github.com/altnovatrail/spec/types/exportv10"
	"github.com/jackc/pgx/v5"

	"github.com/altnovatrail/api/internal/store"
)

// A choice toward the goal keeps the item of the goal it leads to, an area or a
// skill, and gives it back after the close it came after; the schema refuses an
// item beside any other reason code or none, the code 11 with no item, an item
// of both an area and a skill, and a code past 11 (migration 0037).
func TestAChoiceTowardTheGoalKeepsItsItem(t *testing.T) {
	t.Parallel()

	e := newE3(t)
	ctx := t.Context()
	at := time.Now().UTC().Truncate(time.Microsecond)
	mark := store.Mark{LearnerModel: "v0.1.23", Release: "v0.1.0", Window: "0.6"}
	choice := func(code int, item *store.GoalItem) store.NewChoice {
		return store.NewChoice{Kind: "task", ModuleID: "example/m", TaskID: "t1", ReasonCode: code, PackageDigest: digest,
			AgeCategory: "under_13", Mark: mark, EngineVersion: "v0.1.24", GoalItem: item}
	}
	counted := func(n int64) store.NewChoice {
		c := choice(3, nil)
		c.AcrossChoices = &n
		return c
	}
	write := func(c store.NewChoice) error {
		return pgx.BeginFunc(ctx, e.pool, func(tx pgx.Tx) error {
			_, err := store.WriteChoice(ctx, tx, e.profileID, c, at)
			return err
		})
	}
	for _, item := range []store.GoalItem{{Skill: "example/m/skill/a"}, {Area: "numbers"}} {
		closed, err := e.attempt(t, "choice_id, close_reason, closed_at", e.choice(t, "task"), "correct", at)
		if err != nil {
			t.Fatal(err)
		}
		c := choice(11, &item)
		c.AfterAttemptID = &closed
		if err := write(c); err != nil {
			t.Fatalf("a choice toward %+v: %v", item, err)
		}
		got, found, err := store.ChoiceAfterAttempt(ctx, e.pool, e.profileID, closed)
		if err != nil || !found || got.GoalItem == nil || *got.GoalItem != item {
			t.Errorf("the choice toward %+v read back = %+v, %v, %v", item, got, found, err)
		}
	}
	for name, c := range map[string]store.NewChoice{
		"code 11 with no item":    choice(11, nil),
		"an item beside code 5":   choice(5, &store.GoalItem{Area: "numbers"}),
		"an item of both":         choice(11, &store.GoalItem{Area: "numbers", Skill: "example/m/skill/a"}),
		"a code past the list":    choice(12, nil),
		"an item of nothing":      choice(0, &store.GoalItem{Skill: "example/m/skill/a"}),
		"an area longer than 64":  choice(11, &store.GoalItem{Area: strings.Repeat("a", 65)}),
		"code 11 of a short item": choice(11, &store.GoalItem{}),
		"a count below zero":      counted(-1),
	} {
		if err := write(c); sqlstate(err) != "23514" {
			t.Errorf("%s = %v, want a check violation", name, err)
		}
	}
	if err := write(choice(5, nil)); err != nil {
		t.Errorf("a choice of code 5 with no item = %v", err)
	}
	if err := write(counted(4)); err != nil {
		t.Errorf("a choice with its count = %v", err)
	}

	// The export names the item beside the code to_goal alone.
	var exported store.ExportedProfile
	if err := pgx.BeginFunc(ctx, e.pool, func(tx pgx.Tx) (err error) {
		exported, err = store.ExportProfile(ctx, tx, e.accountID, e.profileID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	items := map[exportv10.ChoiceReasonCode]int{}
	for _, c := range exported.Profile.Choices {
		switch {
		case c.ReasonCode == exportv10.ChoiceReasonCodeToGoal && c.GoalItem != nil && (c.GoalItem.Area == nil) != (c.GoalItem.Skill == nil):
			items[c.ReasonCode]++
		case c.ReasonCode != exportv10.ChoiceReasonCodeToGoal && c.GoalItem == nil:
			items[c.ReasonCode]++
		default:
			t.Errorf("the exported choice %+v", c)
		}
	}
	if items[exportv10.ChoiceReasonCodeToGoal] != 2 || items[exportv10.ChoiceReasonCodeProbe] != 1 || items[exportv10.ChoiceReasonCodeQueue] != 1 {
		t.Errorf("the exported choices by their codes = %v, want two toward the goal, one probe and one of the queue", items)
	}
}

// The count of the choices across the modules takes, before its moment, those
// of a task or a lesson that name neither a module nor a skill — toward the
// goal or not —, a lesson once a run, and none of nothing to give, of a
// module's tasks or a lesson the learner chose, on a skill of the map, or with
// no reason code; nor one made at its moment or after.
func TestTheChoicesAcrossTheModulesAreCounted(t *testing.T) {
	t.Parallel()

	e := newE3(t)
	ctx := t.Context()
	at := time.Now().UTC().Truncate(time.Microsecond).Add(-time.Hour)
	if n, err := store.AcrossChoices(ctx, e.pool, e.profileID, at); err != nil || n != 0 {
		t.Fatalf("AcrossChoices of none = %d, %v", n, err)
	}
	mark := store.Mark{LearnerModel: "v0.1.23", Release: "v0.1.0", Window: "0.6"}
	task := func(code int) store.NewChoice {
		return store.NewChoice{Kind: "task", ModuleID: "example/m", TaskID: "t1", ReasonCode: code, PackageDigest: digest,
			AgeCategory: "under_13", Mark: mark, EngineVersion: "v0.1.24"}
	}
	lesson := func(code int, local string) store.NewChoice {
		c := task(code)
		c.Kind, c.TaskID, c.LessonID = "lesson", "", local
		return c
	}
	toGoal := task(11)
	toGoal.GoalItem = &store.GoalItem{Area: "numbers"}
	onMap, ofModule, chosen := task(6), task(6), lesson(10, "l1")
	onMap.MapSkill, ofModule.ScopeModule, chosen.ScopeModule = "example/m/skill/a", "example/m", "example/m"
	// Each choice at its second after at, and whether it adds to the count.
	choices := []struct {
		c     store.NewChoice
		count bool
	}{
		{task(3), true}, {task(1), true}, {toGoal, true},
		{store.NewChoice{Kind: "nothing", AgeCategory: "under_13", Mark: mark, EngineVersion: "v0.1.24"}, false},
		{onMap, false}, {ofModule, false},
		// A lesson the learner chose, its run open from 6 s to 12 s: the lesson of
		// the run given again across the modules counts once.
		{chosen, false}, {lesson(8, "l1"), true}, {lesson(8, "l1"), false},
		// A lesson across the modules, its run open from 10 s: given again, it is
		// still the one.
		{lesson(2, "l2"), true}, {lesson(4, "l3"), true}, {lesson(8, "l2"), false},
		// A lesson no run began by, and the lesson l1 given again once its run has
		// ended: a lesson each.
		{lesson(2, "l1"), true}, {lesson(8, "l1"), true},
	}
	var ids []string
	err := pgx.BeginFunc(ctx, e.pool, func(tx pgx.Tx) error {
		for i, c := range choices {
			id, err := store.WriteChoice(ctx, tx, e.profileID, c.c, at.Add(time.Duration(i)*time.Second))
			if err != nil {
				return err
			}
			ids = append(ids, id)
		}
		// At the moment of the count, and after it.
		for _, d := range []time.Duration{time.Hour, 2 * time.Hour} {
			if _, err := store.WriteChoice(ctx, tx, e.profileID, task(3), at.Add(d)); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range []struct {
		lesson, choice string
		from, to       int
	}{{"example/m/lesson/l1", ids[6], 6, 12}, {"example/m/lesson/l2", ids[9], 10, 0}} {
		ended := any(nil)
		if r.to > 0 {
			ended = at.Add(time.Duration(r.to) * time.Second)
		}
		if _, err := e.pool.Exec(ctx, `INSERT INTO lesson_runs (profile_id, lesson_id, module_id, module_version, package_digest,
				choice_id, started_at, last_action_at, end_reason, ended_at)
			VALUES ($1, $2, 'example/m', '0.1.0', $3, $4, $5, $5, CASE WHEN $6::timestamptz IS NOT NULL THEN 'abandoned' END, $6)`,
			e.profileID, r.lesson, digest, r.choice, at.Add(time.Duration(r.from)*time.Second+time.Millisecond), ended); err != nil {
			t.Fatal(err)
		}
	}
	// A choice of the tests', with no reason code.
	e.choice(t, "task")
	want := int64(0)
	for i, c := range choices {
		if c.count {
			want++
		}
		if n, err := store.AcrossChoices(ctx, e.pool, e.profileID, at.Add(time.Duration(i)*time.Second+time.Millisecond)); err != nil || n != want {
			t.Errorf("AcrossChoices after choice %d = %d, %v; want %d", i+1, n, err, want)
		}
	}
	if n, err := store.AcrossChoices(ctx, e.pool, e.profileID, at.Add(time.Hour)); err != nil || n != want {
		t.Errorf("AcrossChoices at the moment of a choice = %d, %v; want %d", n, err, want)
	}
	if n, err := store.AcrossChoices(ctx, e.pool, e.profileID, at.Add(3*time.Hour)); err != nil || n != want+2 {
		t.Errorf("AcrossChoices after every choice = %d, %v; want %d", n, err, want+2)
	}
	tx, err := (&flaky{Pool: e.pool, failOn: "count(DISTINCT"}).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := store.AcrossChoices(ctx, tx, e.profileID, at); err == nil {
		t.Error("AcrossChoices on a database that fails = nil, want its failure")
	}
}
