package learning_test

import (
	"bytes"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/altnovatrail/engine"
	learnermodel "github.com/altnovatrail/learner-model"
	v1 "github.com/altnovatrail/spec/contracts/novatrail/api/v1"
	"github.com/altnovatrail/tutor"
	"github.com/google/uuid"

	"github.com/altnovatrail/api/internal/admission"
	"github.com/altnovatrail/api/internal/config"
	"github.com/altnovatrail/api/internal/learning"
	"github.com/altnovatrail/api/internal/packages/packagestest"
)

// posts is the test's own module of a skill whose pool runs out before it
// is mastered: seven tasks of counting for every learner and one for adults
// alone, then two of the gaps between posts, which come after counting.
const posts = "example/posts"

// turns is the test's own module of a skill after two: patterns, whose tasks a
// tap checks, and the gaps between posts, whose one task is written by hand and
// AI reads, so that a deployment that admits no AI for a child gives a child
// none of it.
const turns = "example/turns"

// ownWorld is the world of the test's own module name, of the ID id, which each
// learner's profiles connect, on the gate g, with opts.
func ownWorld(t *testing.T, name, id string, g *admission.Gate, opts ...learning.Option) *world {
	t.Helper()
	pkg := packagestest.Own(t, name)
	w := worldOn(t, packagestest.Set(t, packagestest.Entry{Pkg: pkg, Release: "v0.2.0"}), g, opts)
	w.current, w.connected = pkg, []string{id}
	return w
}

// postsWorld is the world of the module posts; no AI is admitted, and a tap
// checks every task.
func postsWorld(t *testing.T) *world {
	t.Helper()
	return ownWorld(t, "posts", posts, gate(t, "", "full"))
}

// tasksOf is how many tasks the pool of the skill holds and how many of them
// the learner solved, as its state gives them.
func tasksOf(s *v1.SkillState) [2]int32 {
	return [2]int32{s.GetPoolTasks(), s.GetSolvedTasks()}
}

// skillMapAnswer is the answer of the skill map of the module, posts when none
// is given, for the profile.
func (w *world) skillMapAnswer(t *testing.T, l learner, profile string, module ...string) *v1.GetSkillMapResponse {
	t.Helper()
	id := posts
	if len(module) > 0 {
		id = module[0]
	}
	res, err := w.progress.GetSkillMap(l.ctx, &v1.GetSkillMapRequest{ProfileId: profile, ModuleId: id, Action: v1.Action_ACTION_LEARNING})
	if err != nil {
		t.Fatal(err)
	}
	return res
}

// moduleTasksOf is how many tasks the pools of the module's skills hold
// together and how many of them the learner solved, as the skill map of the
// module, posts when none is given, gives them for the profile.
func (w *world) moduleTasksOf(t *testing.T, l learner, profile string, module ...string) [2]int32 {
	t.Helper()
	res := w.skillMapAnswer(t, l, profile, module...)
	return [2]int32{res.GetPoolTasks(), res.GetSolvedTasks()}
}

// skillMapOf is the skill map of the module, posts when none is given, for the
// profile, by the skill's local ID.
func (w *world) skillMapOf(t *testing.T, l learner, profile string, module ...string) map[string]*v1.SkillState {
	t.Helper()
	out := map[string]*v1.SkillState{}
	for _, s := range w.skillMapAnswer(t, l, profile, module...).GetSkills() {
		out[s.GetSkill()] = s
	}
	return out
}

// The stand's case: a child taps the first two counting tasks and the last
// wrong at first, and every other one right. Counting is not mastered — not by
// the model, nor by its tasks, the last of them left unsolved —, yet its tasks
// are passed — each was tried, and more than half right at the first try —, so
// the map says so and the engine opens the gaps between posts, which come
// after it. The task for adults alone is no task of the child's: the map
// counts seven tasks of counting for the child and eight for the adult. A task
// is solved once an attempt of it is closed correct, however often the engine
// gives it: one answered wrong, open and then left by the next choice, is
// tried and not solved until the engine gives it again.
func TestTasksPassedOpenTheSkillAfterThemThoughItIsNotMastered(t *testing.T) {
	t.Parallel()

	w := postsWorld(t)
	l := w.learner(t)
	tried, solved := map[string]bool{}, map[string]bool{}
	for step := 0; len(tried) < 7; step++ {
		if step == 30 {
			t.Fatalf("the engine gave %d tasks of counting in %d choices, want 7", len(tried), step)
		}
		if got := w.skillMapOf(t, l, l.child)["count-objects"]; got.GetTasksPassed() || tasksOf(got) != [2]int32{7, int32(len(solved))} {
			t.Fatalf("counting = %v after %d tasks, %d of them solved, want the solved of 7 and not passed", got, len(tried), len(solved))
		}
		c, err := w.chooseNext(l, l.child)
		if err != nil {
			t.Fatal(err)
		}
		attempt := w.started(t, l, l.child, c)
		var task string
		if err := w.pool.QueryRow(t.Context(), `SELECT task_id FROM attempts WHERE id = $1`, attempt).Scan(&task); err != nil {
			t.Fatal(err)
		}
		n, ok := strings.CutPrefix(task, "count-")
		if !ok || n == "grown" {
			t.Fatalf("the engine gave %s before counting was passed", task)
		}
		key, _ := strconv.Atoi(n)
		answer := key + 1
		if !tried[task] && (len(tried) < 2 || len(tried) == 6) {
			answer++
		} else {
			solved[task] = true
		}
		tried[task] = true
		if _, err := w.submit(l, l.child, attempt, tap(1, 1, strconv.Itoa(answer))); err != nil {
			t.Fatal(err)
		}
	}

	// The next choice leaves the last task, answered wrong: tried, and not solved.
	c, err := w.chooseNext(l, l.child)
	if err != nil {
		t.Fatal(err)
	}
	var task string
	if err := w.pool.QueryRow(t.Context(), `SELECT task_id FROM engine_choices WHERE id = $1`, c.GetChoiceId()).Scan(&task); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(task, "posts-") {
		t.Errorf("the engine gave %s after counting was passed, want a task of the gaps between posts", task)
	}

	skills := w.skillMapOf(t, l, l.child)
	if got := skills["count-objects"]; !got.GetTasksPassed() || got.GetMasteryBand() != "" || tasksOf(got) != [2]int32{7, int32(len(solved))} {
		t.Errorf("counting = %v, want its 7 tasks passed, the %d closed correct solved, and not mastered", got, len(solved))
	}
	if got := skills["posts-and-gaps"]; got.GetTasksPassed() || tasksOf(got) != [2]int32{2, 0} {
		t.Errorf("the gaps between posts = %v, want their 2 tasks not passed, none solved", got)
	}
	if got := w.skillMapOf(t, l, l.adult)["count-objects"]; tasksOf(got) != [2]int32{8, 0} {
		t.Errorf("an adult's counting = %v, want 8 tasks, none solved", got)
	}
}

// A task answered wrong and left for another is not solved, though its attempt
// is closed and gives evidence; one solved after a hint and a wrong answer is;
// and one whose attempt is still open, answered wrong, is not. The map counts
// the module's tasks together the same way: the seven of counting and the two
// of the gaps between posts, one of them solved.
func TestATaskAnsweredWrongAndLeftIsNotSolved(t *testing.T) {
	t.Parallel()

	w := postsWorld(t)
	l := w.learner(t)
	counting := func() [2]int32 { return tasksOf(w.skillMapOf(t, l, l.child)["count-objects"]) }
	left := w.beginPosts(t, l, l.child, "count-1")
	w.wrongs(t, l, l.child, left, []*v1.TappedChoice{tap(1, 1, "3")})
	helped := w.beginPosts(t, l, l.child, "count-2")
	if got := counting(); w.closeOf(t, left) != "left" || w.evidenceOf(t, left) != 1 || got != [2]int32{7, 0} {
		t.Fatalf("counting = %v after a task answered wrong and closed %q, want none of 7 solved", got, w.closeOf(t, left))
	}
	w.hint(t, l, l.child, helped)
	w.wrongs(t, l, l.child, helped, []*v1.TappedChoice{tap(1, 1, "4")}, []*v1.TappedChoice{tap(1, 1, "3")})
	if got := counting(); w.closeOf(t, helped) != "correct" || got != [2]int32{7, 1} {
		t.Fatalf("counting = %v after a task closed %q after a hint and a wrong answer, want one of 7 solved", got, w.closeOf(t, helped))
	}
	if got := w.moduleTasksOf(t, l, l.child); got != [2]int32{9, 1} {
		t.Errorf("the module's tasks = %v, want one of 9 solved", got)
	}
	open := w.beginPosts(t, l, l.child, "count-3")
	w.wrongs(t, l, l.child, open, []*v1.TappedChoice{tap(1, 1, "5")})
	if got := counting(); w.closeOf(t, open) != "" || got != [2]int32{7, 1} {
		t.Errorf("counting = %v with a task answered wrong and still open, want one of 7 solved", got)
	}
}

// The stand's case: a deployment whose facts admit AI to read handwriting for
// an adult alone admits none for a child, so the gaps between posts, whose one
// task is written by hand, have no tasks for the child — on the map, not
// passed, none of none — and one for the adult. Once the child passes patterns, the gaps
// hold taking turns back no more, and the engine gives its task. The map counts
// the module's tasks together of the pools alone: a child's four, of patterns
// and taking turns, and an adult's five.
func TestASkillWithNoTasksHoldsNoSkillAfterIt(t *testing.T) {
	t.Parallel()

	w := ownWorld(t, "turns", turns, gate(t, adultFacts, config.RungAuthor))
	l := w.learner(t)
	child := w.skillMapOf(t, l, l.child, turns)
	if got := child["posts-and-gaps"]; !got.GetNoTasks() || got.GetTasksPassed() || tasksOf(got) != [2]int32{} {
		t.Errorf("a child's gaps = %v, want no tasks, not passed", got)
	}
	for _, skill := range []string{"patterns", "taking-turns"} {
		if got := child[skill]; got.GetNoTasks() || got.GetTasksPassed() || got.GetPoolTasks() == 0 || got.GetSolvedTasks() != 0 {
			t.Errorf("a child's %s = %v, want tasks, none solved, not passed", skill, got)
		}
	}
	if got := w.skillMapOf(t, l, l.adult, turns)["posts-and-gaps"]; got.GetNoTasks() || tasksOf(got) != [2]int32{1, 0} {
		t.Errorf("an adult's gaps = %v, want one task, not solved", got)
	}
	if child, adult := w.moduleTasksOf(t, l, l.child, turns), w.moduleTasksOf(t, l, l.adult, turns); child != [2]int32{4, 0} || adult != [2]int32{5, 0} {
		t.Errorf("the module's tasks = %v for the child and %v for the adult, want 4 and 5, none solved", child, adult)
	}

	for range 2 {
		c, err := w.chooseNext(l, l.child)
		if err != nil {
			t.Fatal(err)
		}
		attempt := w.started(t, l, l.child, c)
		var task string
		if err := w.pool.QueryRow(t.Context(), `SELECT task_id FROM attempts WHERE id = $1`, attempt).Scan(&task); err != nil {
			t.Fatal(err)
		}
		key := map[string]string{"patterns-1": "2", "patterns-2": "4"}[task]
		if key == "" {
			t.Fatalf("the engine gave %s before patterns were passed", task)
		}
		if _, err := w.submit(l, l.child, attempt, tap(1, 1, key)); err != nil {
			t.Fatal(err)
		}
	}
	if got := w.skillMapOf(t, l, l.child, turns)["patterns"]; !got.GetTasksPassed() || tasksOf(got) != [2]int32{2, 2} {
		t.Fatalf("patterns = %v, want both tasks solved and passed", got)
	}
	if got := w.moduleTasksOf(t, l, l.child, turns); got != [2]int32{4, 2} {
		t.Errorf("the module's tasks = %v, want two of 4 solved", got)
	}
	c, err := w.chooseNext(l, l.child)
	if err != nil {
		t.Fatal(err)
	}
	var task string
	if err := w.pool.QueryRow(t.Context(), `SELECT coalesce(task_id, kind) FROM engine_choices WHERE id = $1`, c.GetChoiceId()).Scan(&task); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(task, "turns-") {
		t.Errorf("the engine gave %s after patterns were passed, want a task of taking turns", task)
	}
}

// countObjects is the skill of the module posts with seven tasks for a child.
const countObjects = posts + "/skill/count-objects"

// countHelped solves the tasks count-<k> of the module posts on the profile,
// each after a wrong answer: by such answers the learner model masters no
// skill, and each task is solved.
func (w *world) countHelped(t *testing.T, l learner, profile string, ks ...int) {
	t.Helper()
	for _, k := range ks {
		a := w.beginPosts(t, l, profile, fmt.Sprintf("count-%d", k))
		w.wrongs(t, l, profile, a, []*v1.TappedChoice{tap(1, 1, strconv.Itoa(k+2))}, []*v1.TappedChoice{tap(1, 1, strconv.Itoa(k+1))})
		if got := w.closeOf(t, a); got != "correct" {
			t.Fatalf("count-%d closed %q, want correct", k, got)
		}
	}
}

// byTasks says whether the state is of a skill mastered by its tasks alone, at
// the band: with neither a review, due or dated, nor a cautious probability.
func byTasks(s *v1.SkillState, band string) bool {
	return s.GetMasteryBand() == band && !s.GetReviewDue() && s.ReviewDate == nil && s.CautiousProbability == nil
}

// The stand's case: a child solves every task of counting, the first after a
// wrong answer, which is too few for the model to master it. With one task of
// seven unsolved the skill is in progress; with the last solved it is mastered
// on the map, at the band of its tasks, with no review and no cautious
// probability. The engine reads it mastered and never due: it gives the tasks
// of the gaps between posts, a year later too, and no task of counting in the
// queue or as a repetition — only as the probe of a skill the model holds out
// of reach, which reads the model alone. A version that gives the child one
// more task of counting takes the mastery back.
func TestASkillWithEveryTaskDoneIsMastered(t *testing.T) {
	t.Parallel()

	seen := &inputs{}
	g := gate(t, "", config.RungFull)
	opts := []learning.Option{learning.WithChosen(seen.see)}
	w := ownWorld(t, "posts", posts, g, opts...)
	l := w.learner(t)
	w.countHelped(t, l, l.child, 1)
	for k := 2; k <= 6; k++ {
		w.countRight(t, l, l.child, k)
	}
	if got := w.skillMapOf(t, l, l.child)["count-objects"]; got.GetMasteryBand() != "" || tasksOf(got) != [2]int32{7, 6} {
		t.Fatalf("counting = %v with one task of seven unsolved, want it not mastered", got)
	}
	w.countRight(t, l, l.child, 7)
	if got := w.skillMapOf(t, l, l.child)["count-objects"]; !byTasks(got, "grade-1") || got.Estimate == nil || tasksOf(got) != [2]int32{7, 7} {
		t.Fatalf("counting = %v with its seven tasks solved, want it mastered at grade-1 with no review and no cautious probability", got)
	}
	if got := w.skillMapOf(t, l, l.adult)["count-objects"]; got.GetMasteryBand() != "" {
		t.Errorf("an adult's counting = %v, want it not mastered by the child's tasks", got)
	}

	given := 0
	for step := range 12 {
		if step == 6 {
			w.clock.move(366 * 24 * time.Hour)
		}
		c, err := w.chooseNext(l, l.child)
		if err != nil {
			t.Fatal(err)
		}
		attempt := w.started(t, l, l.child, c)
		var task string
		if err := w.pool.QueryRow(t.Context(), `SELECT task_id FROM attempts WHERE id = $1`, attempt).Scan(&task); err != nil {
			t.Fatal(err)
		}
		last := seen.last()
		if strings.HasPrefix(task, "posts-") {
			given++
		} else if last.c.Reason != engine.ReasonProbe {
			t.Fatalf("choice %d gave %s by the reason %d with counting mastered by its tasks, want a task of the gaps between posts",
				step, task, last.c.Reason)
		}
		w.wrongs(t, l, l.child, attempt, []*v1.TappedChoice{tap(1, 1, "5")})
		in := last.in
		i := slices.IndexFunc(in.Readout.Modules[0].Skills, func(sk learnermodel.SkillReadout) bool { return sk.Skill == countObjects })
		if i < 0 {
			t.Fatalf("the engine's reading has no counting: %+v", in.Readout.Modules[0].Skills)
		}
		sk := in.Readout.Modules[0].Skills[i]
		if want := (learnermodel.BandRef{Place: 1, ID: "grade-1"}); !sk.Mastered || sk.MasteryBand != want || sk.Review.Already ||
			sk.Review.At < in.Time+100*366*24*3600 {
			t.Errorf("choice %d: the engine reads counting %+v, want it mastered at %v with a review that never comes", step, sk, want)
		}
	}
	if given < 10 {
		t.Errorf("the engine gave %d tasks of the gaps between posts in 12 choices, want all but a probe or two", given)
	}

	// The task for adults alone becomes a child's too.
	next := packagestest.OwnEdited(t, "posts", "1.1.0", func(path string, data []byte) []byte {
		if path == "tasks/count-grown.yaml" {
			return bytes.Replace(data, []byte("age_categories: [adult]\n"), nil, 1)
		}
		return data
	})
	set := packagestest.Set(t, packagestest.Entry{Pkg: w.current, Release: "v0.2.0"}, packagestest.Entry{Pkg: next, Release: "v0.3.0"})
	w = w.released(t, set, g, opts)
	if got := w.skillMapOf(t, l, l.child)["count-objects"]; got.GetMasteryBand() != "" || tasksOf(got) != [2]int32{8, 7} {
		t.Errorf("counting = %v after a version with an eighth task, want seven of eight solved and not mastered", got)
	}
}

// A skill mastered by its tasks is mastered from the moment the last of them
// was solved, in every read: the history gives it not mastered in the week
// before and mastered from the week of the last task on; the indicators count
// it at the end of each period from then on, and never as due for review,
// months later too; the start of the window names it once the window begins
// after that moment; and the profile of abilities counts it among the skills
// mastered.
func TestASkillIsMasteredByItsTasksFromTheMomentTheLastWasSolved(t *testing.T) {
	t.Parallel()

	w := postsWorld(t)
	l := w.learner(t)
	first := mondayBefore(time.Now(), time.UTC, 8).Add(time.Hour)
	w.exec(t, `UPDATE profiles SET created_at = $2 WHERE id = $1`, l.child, first.AddDate(0, 0, -40))
	w.clock.set(first)
	w.countHelped(t, l, l.child, 1, 2, 3, 4, 5, 6)
	w.clock.set(first.AddDate(0, 0, 7))
	w.countHelped(t, l, l.child, 7)

	// A week after the last task, the window began before the first.
	w.clock.set(first.AddDate(0, 0, 14))
	got, err := w.indicators(l, l.child, v1.Action_ACTION_LEARNING, "UTC")
	if err != nil {
		t.Fatal(err)
	}
	weeks := got.GetWeeks()
	if got.GetCurrent().GetMastered() != 1 || got.GetPrevious().GetMastered() != 0 || weeks[len(weeks)-3].GetMastered() != 0 ||
		weeks[len(weeks)-2].GetMastered() != 1 || weeks[len(weeks)-1].GetMastered() != 1 {
		t.Errorf("mastered now %d, before the window %d, and in the last three weeks %d, %d and %d; want 1, 0 and 0, 1, 1",
			got.GetCurrent().GetMastered(), got.GetPrevious().GetMastered(), weeks[len(weeks)-3].GetMastered(),
			weeks[len(weeks)-2].GetMastered(), weeks[len(weeks)-1].GetMastered())
	}
	m, err := w.cognitiveMap(l, l.child, v1.Action_ACTION_LEARNING, "UTC")
	if err != nil {
		t.Fatal(err)
	}
	if start := m.GetWindowStart(); start == nil || len(start.GetMasteredSkills()) != 0 {
		t.Errorf("the start of a window that began before the last task = %v, want no skill mastered then", start)
	}
	if a := w.abilitiesOf(t, l, l.child)["numbers "+posts]; a.GetSkillCount() != 2 || a.GetMasteredSkills() != 1 {
		t.Errorf("the ability = %v, want counting mastered of its two skills", a)
	}

	// Two months after it, the window began after the last task.
	w.clock.set(first.AddDate(0, 0, 67))
	later, err := w.indicators(l, l.child, v1.Action_ACTION_ADULT, "UTC")
	if err != nil {
		t.Fatal(err)
	}
	if later.GetCurrent().GetMastered() != 1 || later.GetPrevious().GetMastered() != 1 || later.GetLongestDuePracticedAt() != nil {
		t.Errorf("two months later %d are mastered now and %d before the window, the longest due practised %v; want 1, 1 and none due",
			later.GetCurrent().GetMastered(), later.GetPrevious().GetMastered(), later.GetLongestDuePracticedAt())
	}
	for i, c := range append(later.GetWeeks(), later.GetCurrent(), later.GetPrevious()) {
		if c.GetDueForReview() != 0 {
			t.Errorf("period %d has %d due for review, want none: a skill mastered by its tasks is never due", i, c.GetDueForReview())
		}
	}
	m, err = w.cognitiveMap(l, l.child, v1.Action_ACTION_ADULT, "UTC")
	if err != nil {
		t.Fatal(err)
	}
	if got := m.GetWindowStart().GetMasteredSkills(); !slices.Equal(got, []string{countObjects}) {
		t.Errorf("the start of a window that began after the last task = %v, want counting", got)
	}
	if got := m.GetModules()[0].GetSkills()[0]; !byTasks(got, "grade-1") {
		t.Errorf("the map's counting = %v, want it mastered by its tasks", got)
	}
	h, err := w.history(l, l.child, v1.Action_ACTION_ADULT, "UTC")
	if err != nil {
		t.Fatal(err)
	}
	last := mondayBefore(first.AddDate(0, 0, 7), time.UTC, 0)
	for i, week := range h.GetWeeks() {
		state, mastered := week.GetModules()[0].GetSkills()[0], int32(0)
		if !week.GetBeginsAt().AsTime().Before(last) {
			mastered = 1
		}
		if state.GetSkill() != "count-objects" || mastered == 0 && state.GetMasteryBand() != "" || mastered == 1 && !byTasks(state, "grade-1") {
			t.Errorf("week %d, from %v: counting = %v; want it mastered by its tasks from the week of %v on", i,
				week.GetBeginsAt().AsTime(), state, last)
		}
		if later.GetWeeks()[i].GetMastered() != mastered {
			t.Errorf("week %d has %d mastered by the indicators, want %d", i, later.GetWeeks()[i].GetMastered(), mastered)
		}
	}
}

// The letter counts a skill mastered by its tasks as the indicators do:
// mastered in the window, not due, and its state in the request "mastered",
// mastered in the window when the window began before its last task.
func TestTheLetterCountsASkillMasteredByItsTasks(t *testing.T) {
	t.Parallel()

	ls := &letters{}
	w := ownWorld(t, "posts", posts, gate(t, "", config.RungFull), letterOptions(ls, expected)...)
	w.clock.set(letterDay)
	l := w.learner(t)
	w.exec(t, `UPDATE profiles SET created_at = $2 WHERE id = $1`, l.child, letterDay.AddDate(0, 0, -100))
	w.clock.set(letterDay.AddDate(0, 0, -3))
	w.countHelped(t, l, l.child, 1, 2, 3, 4, 5, 6, 7, 1, 2, 3)
	w.clock.set(letterDay)
	if got, err := w.writeLetter(l, l.child, v1.LetterOccasion_LETTER_OCCASION_MONTH, uuid.NewString()); err != nil || got.GetLetter() == nil {
		t.Fatalf("the month's letter = %v, %v", got, err)
	}
	r := ls.last()
	if r.Window.Mastered != 1 || r.Window.DueForReview != 0 || r.Previous == nil || r.Previous.Mastered != 0 {
		t.Errorf("the letter's counts = %+v, before the window %+v; want counting mastered in the window, none due and none before", r.Window, r.Previous)
	}
	if len(r.Skills) != 1 || r.Skills[0].ID != countObjects || r.Skills[0].State != tutor.SkillMastered || !r.Skills[0].MasteredInWindow {
		t.Errorf("the letter's skills = %+v, want counting mastered, in the window", r.Skills)
	}
}

// The model's own mastery stays the model's when the skill's tasks are all
// done too: its band, its cautious probability and its review. And a skill
// mastered by its tasks alone has the highest band of its tasks that suit the
// learner, the band of one only AI checks among them, which the deployment
// gives no child.
func TestTheModelsOwnMasteryStaysAndTheTasksGiveTheirHighestBand(t *testing.T) {
	t.Parallel()

	w := editedWorld(t, func(path string, data []byte) []byte {
		if path == "tasks/apples.yaml" {
			data = bytes.Replace(data, []byte("band: grades-1-2"), []byte("band: grades-5-6"), 1)
		}
		return packagestest.Written(path, threeBands(path, data))
	})
	l := w.learner(t)
	w.masterComparing(t, l, l.child)
	own := w.skillMapOf(t, l, l.child, module)["comparing"]
	if own.GetMasteryBand() == "" || own.CautiousProbability == nil || tasksOf(own) != [2]int32{2, 1} {
		t.Fatalf("comparing = %v, want it mastered by the model with one of its two tasks solved", own)
	}
	pairs := w.begin(t, l, l.child, "pairs").GetAttemptId()
	if res, err := w.submit(l, l.child, pairs, tap(1, 1, "21"), tap(2, 1, "30")); err != nil || res.GetSolved() == nil {
		t.Fatalf("pairs = %v, %v", res, err)
	}
	skills := w.skillMapOf(t, l, l.child, module)
	if got := skills["comparing"]; tasksOf(got) != [2]int32{2, 2} || got.GetMasteryBand() == "" || got.CautiousProbability == nil ||
		got.ReviewDate == nil && !got.GetReviewDue() {
		t.Errorf("comparing = %v with both its tasks solved, want the model's band, cautious probability and review", got)
	}
	if got := skills["adding"]; got.GetMasteryBand() != "" {
		t.Fatalf("adding = %v with no task solved, want it not mastered", got)
	}
	w.solve(t, l, l.child, "five")
	if got := w.skillMapOf(t, l, l.child, module)["adding"]; !byTasks(got, "grades-5-6") || tasksOf(got) != [2]int32{1, 1} {
		t.Errorf("adding = %v with its one task solved, want it mastered by its tasks at grades-5-6, the band of apples", got)
	}
}
