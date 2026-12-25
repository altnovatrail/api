package model_test

import (
	"bytes"
	"reflect"
	"testing"
	"time"

	"github.com/altnovatrail/api/internal/model"
	"github.com/altnovatrail/api/internal/packages/packagestest"
	"github.com/altnovatrail/api/internal/stops"
	"github.com/altnovatrail/api/internal/store"
	"github.com/altnovatrail/api/internal/store/storetest"
)

// stopped is the model m on the stops of the module choices, numbered from 1 in
// their order: each a version, a task and a reason.
func stopped(m *model.Model, stop ...[3]string) *model.Model {
	var rows []store.StoppedTask
	for i, s := range stop {
		rows = append(rows, store.StoppedTask{Number: int64(i + 1), ModuleID: "example/choices", ModuleVersion: s[0], TaskID: s[1], Reason: s[2]})
	}
	return m.With(stops.Of(rows))
}

// recomputed is the cache of the learner recomputed of the whole journal on m.
func (l learner) recomputed(t *testing.T, m *model.Model) store.SkillState {
	t.Helper()
	if _, err := l.pool.Exec(t.Context(), `UPDATE skill_states SET learner_model_version = 'v0.1.3' WHERE profile_id = $1`, l.profile); err != nil {
		t.Fatal(err)
	}
	l.settle(t, m)
	return l.cache(t)
}

// evidenceCounts is the count of the evidence of each skill of the state s.
func evidenceCounts(t *testing.T, m *model.Model, s model.Settled) map[string]int {
	t.Helper()
	read, err := m.Read(s, time.Now(), []string{"example/choices"})
	if err != nil {
		t.Fatal(err)
	}
	return counts(read)
}

// Once a task is stopped for a wrong key, the next settling leaves its evidence
// out of the state, a template's every instance and evidence owed too, and
// keeps the others' and an adult's correction: the state is that of a learner
// who never met the task, appended and recomputed alike. The journal keeps every
// piece. The task at another version keeps its evidence, and so does one stopped
// for another reason, until a stop for a wrong key follows.
func TestAStopForAWrongKeyCutsTheEvidenceOfItsTaskAlone(t *testing.T) {
	t.Parallel()

	m := base(t)
	pool := storetest.DB(t)
	at := time.Now().UTC().Truncate(time.Second).Add(-time.Hour)
	const adding, comparing = "example/choices/skill/adding", "example/choices/skill/comparing"
	leaked := stopped(m, [3]string{"1.0.0", "greater", "answer_leak"}, [3]string{"0.9.0", "greater", "wrong_key"})
	cut := stopped(m, [3]string{"1.0.0", "greater", "answer_leak"}, [3]string{"0.9.0", "greater", "wrong_key"},
		[3]string{"1.0.0", "greater", "wrong_key"})
	practise := func(l learner, greater bool) {
		for i, task := range []string{"pick", "greater", "pairs", "greater"} {
			if task == "greater" && !greater {
				continue
			}
			var instance any
			if task == "greater" {
				instance = i % 2
			}
			l.attempt(t, closed{pkg: current, task: task, instance: instance, reason: "correct", at: at.Add(time.Duration(i) * time.Minute), answers: right(task)})
			l.settle(t, m)
		}
		l.correct(t, m, current, at.Add(10*time.Minute))
	}
	l, without := newLearner(t, pool, 1), newLearner(t, pool, 1)
	practise(l, true)
	practise(without, false)
	before := l.cache(t)

	// Another reason, and a wrong key at another version, recompute the cache to
	// what it was.
	if got := evidenceCounts(t, leaked, l.settle(t, leaked)); got[adding] != 1 || got[comparing] != 3 {
		t.Errorf("the evidence after a stop for a leak = %v, want it whole", got)
	}
	if c := l.cache(t); c.Mark.Stops != 2 || !bytes.Equal(c.State, before.State) {
		t.Errorf("the cache after a stop for a leak is under the stop %d, want the same state under 2", c.Mark.Stops)
	}

	settled := l.settle(t, cut)
	if got := evidenceCounts(t, cut, settled); got[adding] != 1 || got[comparing] != 1 {
		t.Errorf("the evidence after the stop = %v, want the other tasks' alone", got)
	}
	want := without.cache(t)
	c := l.cache(t)
	if c.Mark != cut.Mark() || c.Mark.Stops != 3 || c.LastSeq != before.LastSeq || !bytes.Equal(c.State, want.State) {
		t.Errorf("the cache after the stop = %+v, want the state of a learner who never met the task", c.Mark)
	}

	// Evidence owed when the stop comes goes to the journal alone, and what is
	// appended after the stop is what a recomputing gives.
	l.attempt(t, closed{pkg: current, task: "greater", instance: 0, reason: "correct", at: at.Add(20 * time.Minute), answers: right("greater")})
	looked := l.look(t, cut)
	if s := l.settle(t, cut); s.Written != 1 || !bytes.Equal(l.cache(t).State, want.State) || !reflect.DeepEqual(looked.State, s.State) {
		t.Errorf("the settling wrote %d pieces, want the evidence owed in the journal and out of the state", s.Written)
	}
	l.attempt(t, closed{pkg: current, task: "apples", reason: "correct", at: at.Add(30 * time.Minute), answers: right("apples")})
	l.settle(t, cut)
	appended := l.cache(t)
	if again := l.recomputed(t, cut); !bytes.Equal(again.State, appended.State) || again.LastSeq != 7 {
		t.Errorf("the state recomputed differs from the state appended, at %d", again.LastSeq)
	}
	if _, entries := l.journal(t); len(entries) != 7 || entries[1].TaskID != "greater" || entries[1].ModuleVersion != "1.0.0" || entries[4].TaskID != "" {
		t.Errorf("the journal = %+v, want every piece kept, with its task and version", entries)
	}

	// The whole log, replayed, leaves out the same.
	read, err := cut.Before(l.logOf(t, cut), time.Now(), []string{"example/choices"})
	if err != nil || !reflect.DeepEqual(counts(read), map[string]int{adding: 2, comparing: 1}) {
		t.Errorf("the log replayed = %v, %v; want the task left out", counts(read), err)
	}
}

// Old evidence is cut too, though its package left the image long ago; so is
// the reading of an attempt, by its version and its task, and a closed attempt
// is marked.
func TestAStopCutsWhatItsVersionGaveOnAPackageGone(t *testing.T) {
	t.Parallel()

	m := base(t)
	pool := storetest.DB(t)
	l := newLearner(t, pool, nil)
	at := time.Now().UTC().Truncate(time.Second).Add(-time.Hour)
	l.attempt(t, closed{pkg: current, task: "pick", reason: "correct", at: at, answers: right("pick")})
	l.attempt(t, closed{pkg: current, task: "pairs", reason: "correct", at: at.Add(time.Minute), answers: right("pairs")})
	l.settle(t, m)
	moved, _ := modelOf(t, packagestest.Entry{Pkg: major, Release: "v0.3.0"})
	leaked, cut := stopped(moved, [3]string{"1.0.0", "pick", "answer_leak"}), stopped(moved, [3]string{"1.0.0", "pick", "wrong_key"})
	const summing, comparing = "example/choices/skill/summing", "example/choices/skill/comparing"
	if got := evidenceCounts(t, leaked, l.look(t, leaked)); got[summing] != 1 || got[comparing] != 1 {
		t.Fatalf("the evidence recomputed on the version after = %v, want both", got)
	}
	if got := evidenceCounts(t, cut, l.look(t, cut)); got[summing] != 0 || got[comparing] != 1 {
		t.Errorf("the evidence after the stop = %v, want that of pairs alone", got)
	}
	attempts, err := cut.ClosedAttempts(t.Context(), pool, l.profile, "")
	if err != nil || len(attempts) != 2 || attempts[0].Cut || !attempts[1].Cut || attempts[1].ModuleVersion != "1.0.0" {
		t.Errorf("the closed attempts = %+v, %v; want pick's cut alone", attempts, err)
	}
	practice, err := store.PracticeOf(t.Context(), pool, l.profile, at.Add(-time.Hour), time.Now())
	if err != nil || len(practice) != 2 || cut.Reads(practice[0]) || !cut.Reads(practice[1]) || !moved.Reads(practice[0]) {
		t.Errorf("the attempts read = %+v, %v; want pick's left out by the stop alone", practice, err)
	}
	pool.Close()
	if _, err := cut.ClosedAttempts(t.Context(), pool, l.profile, ""); err == nil {
		t.Error("the closed attempts of a database that is down were read")
	}
}

// A cache of a later stop is not written over by a request that read the stops
// before it, which answers by what it read; the next request takes the cache as
// it is.
func TestACacheOfALaterStopStays(t *testing.T) {
	t.Parallel()

	m := base(t)
	pool := storetest.DB(t)
	l := newLearner(t, pool, nil)
	at := time.Now().UTC().Truncate(time.Second).Add(-48 * time.Hour)
	l.attempt(t, closed{pkg: current, task: "pick", reason: "correct", at: at, answers: right("pick")})
	l.attempt(t, closed{pkg: current, task: "pairs", reason: "correct", at: at.Add(time.Minute), answers: right("pairs")})
	l.settle(t, m)
	ends := []time.Time{at.Add(time.Hour)}
	l.keep(t, m, l.history(t, m, ends))
	const adding, comparing = "example/choices/skill/adding", "example/choices/skill/comparing"

	cut := stopped(m, [3]string{"1.0.0", "pick", "wrong_key"})
	replayed := l.history(t, cut, ends)
	if got := weekCounts(t, cut, replayed, ends)[0]; !replayed.Keeps() || !reflect.DeepEqual(got, map[string]int{comparing: 1}) {
		t.Errorf("the past week after the stop = %v, kept %v; want it replayed without the task", got, replayed.Keeps())
	}
	l.settle(t, cut)
	l.keep(t, cut, replayed)
	state, history := l.cache(t), l.cachedHistory(t)
	if state.Mark != cut.Mark() || history.Mark != cut.Mark() {
		t.Fatalf("the caches are under %+v and %+v, want %+v", state.Mark, history.Mark, cut.Mark())
	}

	stale := l.history(t, m, ends)
	if got := evidenceCounts(t, m, l.settle(t, m)); got[adding] != 1 || stale.Keeps() {
		t.Errorf("the request before the stop reads %v, keeps %v; want what it read, kept nowhere", got, stale.Keeps())
	}
	if c := l.cache(t); c.Mark != state.Mark || !bytes.Equal(c.State, state.State) {
		t.Errorf("the cache = %+v, want it as the request after the stop wrote it", c.Mark)
	}
	if hit := l.history(t, cut, ends); hit.Keeps() || !reflect.DeepEqual(weekCounts(t, cut, hit, ends)[0], map[string]int{comparing: 1}) {
		t.Error("the history after the stop is not taken from its cache")
	}
}

// A trap that an attempt of a task stopped for a wrong key found repeats for
// nobody.
func TestATrapOfAStoppedTaskCountsNone(t *testing.T) {
	t.Parallel()

	m := base(t)
	l := newLearner(t, storetest.DB(t), nil)
	at := time.Now().UTC().Truncate(time.Second).Add(-time.Hour)
	wrong := [][]byte{answer(1, []slot{{"not_yet", "", "five"}}), answer(1, []slot{{"correct", "", "three and four"}})}
	for i := range 2 {
		l.attempt(t, closed{pkg: current, task: "pick", reason: "correct", wrong: 1, at: at.Add(time.Duration(i) * time.Minute), answers: wrong})
	}
	l.settle(t, m)
	_, journal := l.journal(t)
	for reason, want := range map[string]int{"unsuitable_content": 1, "wrong_key": 0} {
		traps, err := stopped(m, [3]string{"1.0.0", "pick", reason}).RepeatingTraps(journal, "")
		if err != nil || len(traps) != want {
			t.Errorf("the traps after a stop for %s = %+v, %v; want %d", reason, traps, err, want)
		}
	}
}
