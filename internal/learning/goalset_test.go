package learning_test

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	learnermodel "github.com/altnovatrail/learner-model"
	v1 "github.com/altnovatrail/spec/contracts/novatrail/api/v1"
	"github.com/jackc/pgx/v5"

	"github.com/altnovatrail/api/internal/store"
)

// goalSet appends a goal set of the evidence given to the profile's journal, as
// the setting of the goal does, under the lock of the profile's row of the
// cache.
func (w *world) goalSet(t *testing.T, profile string, evidence []byte) {
	t.Helper()
	if err := pgx.BeginFunc(t.Context(), w.pool, func(tx pgx.Tx) error {
		if _, err := store.HoldSkillState(t.Context(), tx, profile); err != nil {
			return err
		}
		_, err := store.AppendGoalSet(t.Context(), tx, profile, evidence, w.clock.now())
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

// aGoal is a goal set of two items, now.
func aGoal(t *testing.T) []byte {
	t.Helper()
	data, err := learnermodel.EncodeEvidence(learnermodel.GoalSet(
		[]learnermodel.GoalItem{{Skill: module + "/skill/adding"}, {Area: "numbers"}}, time.Now().Unix()))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// readings is what the profile's readings give that a goal set could change:
// the progress — its attempts, the traps that repeat and the levels set —, the
// skill map of the module — its level and each skill's evidence, mastery and
// tasks passed —, the closed attempts the engine reads, and the engine's choice
// — what it gives, its reason and the skills it issues —, made last, so that it
// reads all the rest.
func (w *world) readings(t *testing.T, l learner, profile, moduleID string) string {
	t.Helper()
	var out strings.Builder
	progress, err := w.progress.GetProgress(l.ctx, &v1.GetProgressRequest{ProfileId: profile})
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range progress.GetAttempts() {
		fmt.Fprintf(&out, "attempt %s %s %v %d %q\n", a.GetTask(), a.GetLesson(), a.GetCloseReason(), a.GetWrongAnswers(), a.GetSkillTitles())
	}
	for _, trap := range progress.GetRepeatingTraps() {
		fmt.Fprintf(&out, "trap %s %d\n", trap.GetTrap(), trap.GetAttemptCount())
	}
	for _, s := range progress.GetLevelSettings() {
		fmt.Fprintf(&out, "level set %s %s\n", s.GetModuleId(), s.GetBand())
	}
	skillMap, err := w.progress.GetSkillMap(l.ctx, &v1.GetSkillMapRequest{ProfileId: profile, ModuleId: moduleID, Action: v1.Action_ACTION_LEARNING})
	if err != nil {
		t.Fatal(err)
	}
	fmt.Fprintf(&out, "level %s\n", skillMap.GetLevelBand())
	for _, s := range skillMap.GetSkills() {
		fmt.Fprintf(&out, "skill %s %d %s %t\n", s.GetSkill(), s.GetEvidenceCount(), s.GetMasteryBand(), s.GetTasksPassed())
	}
	// The closed attempts as the engine reads them, each with its own evidence:
	// a goal set is of no attempt.
	closed, err := store.ClosedAttempts(t.Context(), w.pool, profile, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range closed {
		fmt.Fprintf(&out, "closed %s %s %t\n", c.TaskID, c.CloseReason, c.Evidence != nil)
	}
	choice, err := w.chooseNext(l, profile)
	if err != nil {
		t.Fatal(err)
	}
	var kind string
	var task, lesson, reason *string
	var issued []string
	if err := w.pool.QueryRow(t.Context(), `SELECT kind, task_id, lesson_id, reason_code::text, issued_skills FROM engine_choices WHERE id = $1`,
		choice.GetChoiceId()).Scan(&kind, &task, &lesson, &reason, &issued); err != nil {
		t.Fatal(err)
	}
	fmt.Fprintf(&out, "choice %s %v %v %v %q\n", kind, deref(task), deref(lesson), deref(reason), issued)
	return out.String()
}

// A goal set changes no reading of the journal: a journal with one at its
// start, in its middle or at its end gives the progress, the traps that repeat,
// the levels, the tasks passed and the engine's choice that the journal without
// it gives.
func TestAGoalSetChangesNoReading(t *testing.T) {
	t.Parallel()

	w := bandedWorld(t)
	const steps = 4
	journalOf := func(goalAt int) string {
		l := w.learner(t)
		w.exec(t, `UPDATE profiles SET grade = 3 WHERE id = $1`, l.child)
		for i := 0; i <= steps; i++ {
			if i == goalAt {
				w.goalSet(t, l.child, aGoal(t))
			}
			switch i {
			case 1, 2:
				w.solve(t, l, l.child, "five")
			case 0:
				if _, err := w.progress.SetModuleLevel(l.ctx, &v1.SetModuleLevelRequest{ProfileId: l.child, ModuleId: module, Band: "grades-3-4"}); err != nil {
					t.Fatal(err)
				}
			case 3:
				w.compare(t, l, l.child)
			}
		}
		return w.readings(t, l, l.child, module)
	}
	without := journalOf(-1)
	if !strings.Contains(without, "trap "+module+"/trap/first-seen 2") || !strings.Contains(without, "level set "+module+" grades-3-4") {
		t.Fatalf("the readings without a goal set lack a trap or a level:\n%s", without)
	}
	for _, goalAt := range []int{0, 2, steps} {
		if got := journalOf(goalAt); got != without {
			t.Errorf("a goal set at step %d gives\n%s\nwant\n%s", goalAt, got, without)
		}
	}
}

// The tasks passed and the choices the engine makes by them are the same with
// a goal set at the start, in the middle or at the end of the journal: a child
// taps counting tasks, the first three wrong at first, until each was tried and
// its tasks are passed, which opens the skill after it.
func TestAGoalSetChangesNoTaskPassed(t *testing.T) {
	t.Parallel()

	w := postsWorld(t)
	// end is past the last step: the goal set after every attempt.
	const tasks, end = 7, 100
	journalOf := func(goalAt int) string {
		l := w.learner(t)
		tried := map[string]bool{}
		var given []string
		for step := 0; len(tried) < tasks; step++ {
			if step == 30 {
				t.Fatalf("the engine gave %d tasks of counting in %d choices, want %d", len(tried), step, tasks)
			}
			if step == goalAt {
				w.goalSet(t, l.child, aGoal(t))
			}
			attempt := w.started(t, l, l.child, must(w.chooseNext(l, l.child))(t))
			var task string
			if err := w.pool.QueryRow(t.Context(), `SELECT task_id FROM attempts WHERE id = $1`, attempt).Scan(&task); err != nil {
				t.Fatal(err)
			}
			given = append(given, task)
			n, _ := strings.CutPrefix(task, "count-")
			key, _ := strconv.Atoi(n)
			answer := key + 1
			if !tried[task] && len(tried) < 3 {
				answer++
			}
			tried[task] = true
			if _, err := w.submit(l, l.child, attempt, tap(1, 1, strconv.Itoa(answer))); err != nil {
				t.Fatal(err)
			}
		}
		if goalAt == end {
			w.goalSet(t, l.child, aGoal(t))
		}
		return fmt.Sprintf("given %q\n", given) + w.readings(t, l, l.child, posts)
	}
	without := journalOf(-1)
	if !strings.Contains(without, "skill count-objects ") || !strings.Contains(without, " true\n") {
		t.Fatalf("the readings without a goal set lack a task passed:\n%s", without)
	}
	for _, goalAt := range []int{0, 4, end} {
		if got := journalOf(goalAt); got != without {
			t.Errorf("a goal set at step %d gives\n%s\nwant\n%s", goalAt, got, without)
		}
	}
}

// must is the value of a call that gives an error too, the test failing on it.
func must[T any](v T, err error) func(t *testing.T) T {
	return func(t *testing.T) T {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
}

// A row of the journal that this version of learner-model cannot read — one a
// later version wrote — is left out by every reading of the journal: the
// progress, its traps and levels, the skill map and the choice give what they
// give without it.
func TestARowThatCannotBeReadIsLeftOut(t *testing.T) {
	t.Parallel()

	w := bandedWorld(t)
	journalOf := func(unread bool) string {
		l := w.learner(t)
		w.solve(t, l, l.child, "five")
		if unread {
			w.exec(t, `INSERT INTO evidence (profile_id, seq, correction_id, package_digest, module_id, evidence)
				SELECT $1, max(seq) + 1, gen_random_uuid(), $2, $3, '\xff' FROM evidence WHERE profile_id = $1`,
				l.child, string(w.current.Digest), module)
			w.goalSet(t, l.child, []byte{0xff})
		}
		w.solve(t, l, l.child, "five")
		return w.readings(t, l, l.child, module)
	}
	without := journalOf(false)
	if got := journalOf(true); got != without {
		t.Errorf("a journal with rows that cannot be read gives\n%s\nwant\n%s", got, without)
	}
	if !slices.Contains(strings.Split(without, "\n"), "trap "+module+"/trap/first-seen 2") {
		t.Errorf("the readings lack the trap that repeats:\n%s", without)
	}
}

// deref is the string p points to, or "-".
func deref(p *string) string {
	if p == nil {
		return "-"
	}
	return *p
}
