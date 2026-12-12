package learning_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/altnovatrail/module-kit/modulepackage"
	v1 "github.com/altnovatrail/spec/contracts/novatrail/api/v1"
	"github.com/altnovatrail/spec/types/formatv0"
	"github.com/altnovatrail/tutor"
	"github.com/google/uuid"

	"github.com/altnovatrail/api/internal/config"
	"github.com/altnovatrail/api/internal/debug"
	"github.com/altnovatrail/api/internal/learning"
	"github.com/altnovatrail/api/internal/packages/packagestest"
	"github.com/altnovatrail/api/internal/quota"
	"github.com/altnovatrail/api/internal/store"
	"github.com/altnovatrail/api/internal/tutorstub"
)

// letters is the writer of the portrait's letters of a test: whether it is
// closed, to all or to the learners of one age category, what it gives, and the
// requests it was given.
type letters struct {
	mu     sync.Mutex
	closed bool
	shut   formatv0.AgeCategory
	next   func(ctx context.Context, r tutor.LetterRequest) tutor.LetterAnswer
	given  []tutor.LetterRequest
}

func (ls *letters) admits(category formatv0.AgeCategory, _ string) bool {
	ls.mu.Lock()
	defer ls.mu.Unlock()
	return !ls.closed && category != ls.shut
}

// shutTo closes the writer to the learners of category alone, and with none
// opens it to all again.
func (ls *letters) shutTo(category formatv0.AgeCategory) {
	ls.mu.Lock()
	defer ls.mu.Unlock()
	ls.shut = category
}

func (ls *letters) write(ctx context.Context, r tutor.LetterRequest) tutor.LetterAnswer {
	ls.mu.Lock()
	ls.given = append(ls.given, r)
	next := ls.next
	ls.mu.Unlock()
	if next == nil {
		return letterFrom(r)
	}
	return next(ctx, r)
}

func (ls *letters) count() int {
	ls.mu.Lock()
	defer ls.mu.Unlock()
	return len(ls.given)
}

func (ls *letters) last() tutor.LetterRequest {
	ls.mu.Lock()
	defer ls.mu.Unlock()
	return ls.given[len(ls.given)-1]
}

func (ls *letters) give(next func(ctx context.Context, r tutor.LetterRequest) tutor.LetterAnswer) {
	ls.mu.Lock()
	defer ls.mu.Unlock()
	ls.next = next
}

// letterFrom is a letter of r: three paragraphs, the first naming its first
// skill, the second the skill where it is hard, its first book, and a usage
// that costs the price the world expects.
func letterFrom(r tutor.LetterRequest) tutor.LetterAnswer {
	a := tutor.LetterAnswer{Paragraphs: [][]tutor.LetterPiece{
		{{Text: "Most went well in "}, {Text: r.Skills[0].Title, Skill: r.Skills[0].ID}, {Text: "."}},
		{{Text: "Nothing stood out."}},
		{{Text: "Keep a few tasks a day."}},
	}, HardSkill: r.Hard, Outcome: tutor.Outcome{Kind: tutor.Answered,
		Usage: []tutor.Usage{{Provider: "anthropic", Model: "claude-haiku-5-5", Billed: true, Priced: true, USD: expected.Dollars()}}}}
	if r.Hard != "" {
		a.Paragraphs[1] = []tutor.LetterPiece{{Text: "It was hard in "}, {Text: "hard", Skill: r.Hard}, {Text: "."}}
	}
	if len(r.Books) > 0 {
		b := r.Books[0]
		a.Books = []tutor.LetterBook{{Module: b.Module, Title: b.Title, Author: b.Author, Why: "It serves the letter."}}
	}
	return a
}

// letterDay is the moment the letter worlds stand at: a Wednesday, mid-June.
var letterDay = time.Date(2026, 6, 10, 12, 0, 0, 0, time.UTC)

// newLetterWorld is the world whose letters ls writes, where every call costs
// price, at the moment at.
func newLetterWorld(t *testing.T, ls *letters, price quota.Micro, at time.Time) *world {
	t.Helper()
	w := worldOf(t, gate(t, adultFacts, config.RungAuthor), letterOptions(ls, price))
	w.clock.set(at)
	return w
}

// letterOptions are the options of a world whose letters ls writes, where
// every call costs price.
func letterOptions(ls *letters, price quota.Micro) []learning.Option {
	return []learning.Option{learning.WithLetters(ls.admits, ls.write),
		learning.WithPrice(func(tutor.Call, tutor.Route) tutor.CallPrice {
			return tutor.CallPrice{ExpectedUSD: price.Dollars(), Expected: true}
		})}
}

// The module choices for a learner of every age the letter tests take, one of
// 13 to 17 too, whom the module as written does not name: built once.
var (
	everyAgeOnce sync.Once
	everyAge     *modulepackage.Package
)

// newEveryAgeLetterWorld is newLetterWorld at letterDay, at the price the
// world expects, on the module choices for a learner of 13 to 17 too.
func newEveryAgeLetterWorld(t *testing.T, ls *letters) *world {
	t.Helper()
	everyAgeOnce.Do(func() {
		everyAge = packagestest.OwnEdited(t, "choices", "1.0.0", packagestest.As(module, "[under_13, from_consent_to_18, adult]"))
	})
	set := packagestest.Set(t, packagestest.Entry{Pkg: everyAge, Release: "v0.2.0"})
	w := worldOn(t, set, gate(t, adultFacts, config.RungAuthor), letterOptions(ls, expected))
	w.current, w.connected = everyAge, []string{module}
	w.clock.set(letterDay)
	return w
}

// portrait makes the profile a portrait at the world's moment: created 100
// days before it, with tasks attempts of pick answered in its 28 days, on the
// five days before the day of the moment, the first two after the wrong answer
// of the trap first-seen.
func (w *world) portrait(t *testing.T, l learner, profile string, tasks int) {
	t.Helper()
	now := w.clock.now()
	w.exec(t, `UPDATE profiles SET created_at = $2 WHERE id = $1`, profile, now.AddDate(0, 0, -100))
	for i := range tasks {
		var wrong []string
		if i < 2 {
			wrong = []string{"five"}
		}
		w.clock.set(now.AddDate(0, 0, -1-i%5))
		w.solve(t, l, profile, wrong...)
	}
	w.clock.set(now)
}

// answerAt answers an attempt of pick on the profile at the moment, and sets
// the world's clock to then.
func (w *world) answerAt(t *testing.T, l learner, profile string, at, then time.Time) {
	t.Helper()
	w.clock.set(at)
	w.solve(t, l, profile)
	w.clock.set(then)
}

// readLetter is GetPortraitLetter of the profile by the action, in the zone.
func (w *world) readLetter(l learner, profile string, action v1.Action, zone string) (*v1.GetPortraitLetterResponse, error) {
	return w.progress.GetPortraitLetter(l.ctx, &v1.GetPortraitLetterRequest{ProfileId: profile, Action: action, TimeZone: zone})
}

// writeLetter is WritePortraitLetter of the profile by an adult's action in
// UTC, for the occasion, under key.
func (w *world) writeLetter(l learner, profile string, occasion v1.LetterOccasion, key string) (*v1.WritePortraitLetterResponse, error) {
	return w.progress.WritePortraitLetter(l.ctx, &v1.WritePortraitLetterRequest{ProfileId: profile, Action: v1.Action_ACTION_ADULT,
		TimeZone: "UTC", IdempotencyKey: key, Occasion: occasion})
}

// closedOf is the closed cause and the due of a reading of the letter.
func closedOf(t *testing.T, w *world, l learner, profile string) (v1.Cause, bool) {
	t.Helper()
	got, err := w.readLetter(l, profile, v1.Action_ACTION_ADULT, "UTC")
	if err != nil {
		t.Fatal(err)
	}
	return got.GetClosed(), got.GetDue()
}

// The reading names the first reason that holds: no portrait — the profile
// younger than the window, or fewer than ten tasks in it —; the AI closed;
// then, beside a letter of the month, no new task and a letter written today.
// With none, the month's letter is due while it has none, and "Refresh" is
// open the next day once a task closed after it. The reading writes nothing.
func TestTheReadingNamesWhyNoLetterMayBeWritten(t *testing.T) {
	t.Parallel()

	ls := &letters{}
	w := newLetterWorld(t, ls, expected, letterDay)
	l := w.learner(t)
	if c, due := closedOf(t, w, l, l.adult); c != v1.Cause_CAUSE_NO_PORTRAIT || due {
		t.Errorf("a new profile: %v, due %v; want no portrait", c, due)
	}
	w.portrait(t, l, l.adult, 9)
	if c, _ := closedOf(t, w, l, l.adult); c != v1.Cause_CAUSE_NO_PORTRAIT {
		t.Errorf("nine tasks: %v, want no portrait", c)
	}
	w.answerAt(t, l, l.adult, letterDay.Add(-time.Hour), letterDay)
	if c, due := closedOf(t, w, l, l.adult); c != v1.Cause_CAUSE_UNSPECIFIED || !due {
		t.Errorf("ten tasks: %v, due %v; want the letter due", c, due)
	}
	ls.mu.Lock()
	ls.closed = true
	ls.mu.Unlock()
	if c, due := closedOf(t, w, l, l.adult); c != v1.Cause_CAUSE_NOT_ADMITTED || due {
		t.Errorf("not admitted: %v, due %v", c, due)
	}
	ls.mu.Lock()
	ls.closed = false
	ls.mu.Unlock()
	if _, err := store.ClosePlatformAI(t.Context(), w.pool, letterDay); err != nil {
		t.Fatal(err)
	}
	if c, _ := closedOf(t, w, l, l.adult); c != v1.Cause_CAUSE_PLATFORM_LIMIT {
		t.Errorf("the platform's limit: %v", c)
	}
	w.exec(t, `UPDATE platform_ai SET closed_at = NULL`)
	if ls.count() != 0 {
		t.Fatalf("the reading wrote %d letters", ls.count())
	}
	if got, err := w.writeLetter(l, l.adult, v1.LetterOccasion_LETTER_OCCASION_MONTH, uuid.NewString()); err != nil || got.GetLetter() == nil {
		t.Fatalf("the month's letter = %v, %v", got, err)
	}
	if c, due := closedOf(t, w, l, l.adult); c != v1.Cause_CAUSE_NO_NEW_TASKS || due {
		t.Errorf("a letter and no task since: %v, due %v", c, due)
	}
	w.answerAt(t, l, l.adult, letterDay.Add(30*time.Minute), letterDay.Add(time.Hour))
	if c, _ := closedOf(t, w, l, l.adult); c != v1.Cause_CAUSE_LETTER_TODAY {
		t.Errorf("a task since, the same day: %v", c)
	}
	w.clock.set(letterDay.AddDate(0, 0, 1))
	if c, due := closedOf(t, w, l, l.adult); c != v1.Cause_CAUSE_UNSPECIFIED || due {
		t.Errorf("the next day: %v, due %v; want Refresh open", c, due)
	}
	w.clock.set(time.Date(2026, 7, 1, 0, 30, 0, 0, time.UTC))
	if c, due := closedOf(t, w, l, l.adult); c != v1.Cause_CAUSE_UNSPECIFIED || !due {
		t.Errorf("the next month: %v, due %v; want the letter due", c, due)
	}
	if ls.count() != 1 {
		t.Errorf("%d letters written, want the month's alone", ls.count())
	}
}

// The quota of the day that does not hold the letter closes it, with when the
// next family day begins; and an adult reads a child's profile whose consent
// is not confirmed with that cause first.
func TestTheReadingNamesTheQuotaAndTheConsent(t *testing.T) {
	t.Parallel()

	ls := &letters{}
	w := newLetterWorld(t, ls, 2*quota.Micro(1_000_000), letterDay)
	l := w.learner(t)
	w.portrait(t, l, l.adult, 10)
	got, err := w.readLetter(l, l.adult, v1.Action_ACTION_ADULT, "UTC")
	if err != nil || got.GetClosed() != v1.Cause_CAUSE_QUOTA || got.GetNextFamilyDay() == nil || got.GetDue() {
		t.Errorf("a quota that holds no letter = %v, %v", got, err)
	}
	child := w.child(t, l, "under_13", false)
	if c, _ := closedOf(t, w, l, child); c != v1.Cause_CAUSE_NO_CONSENT {
		t.Errorf("a child with no consent: %v", c)
	}
	_, err = w.writeLetter(l, child, v1.LetterOccasion_LETTER_OCCASION_MONTH, uuid.NewString())
	refusedAs(t, err, connect.CodeFailedPrecondition, v1.Cause_CAUSE_NO_CONSENT)
}

// The month's letter is due by the time zone of the request: written late on
// the last day of a month in UTC, it is of the next month east of it.
func TestTheMonthOfALetterIsTheTimeZones(t *testing.T) {
	t.Parallel()

	ls := &letters{}
	written := time.Date(2026, 6, 30, 21, 0, 0, 0, time.UTC)
	w := newLetterWorld(t, ls, expected, written)
	l := w.learner(t)
	w.portrait(t, l, l.adult, 10)
	if _, err := w.writeLetter(l, l.adult, v1.LetterOccasion_LETTER_OCCASION_MONTH, uuid.NewString()); err != nil {
		t.Fatal(err)
	}
	w.clock.set(written.Add(2 * time.Hour))
	for zone, want := range map[string]bool{"UTC": false, "Europe/Berlin": true, "America/New_York": false} {
		got, err := w.readLetter(l, l.adult, v1.Action_ACTION_ADULT, zone)
		if err != nil || got.GetDue() != want {
			t.Errorf("in %s due = %v, %v; want %v", zone, got.GetDue(), err, want)
		}
	}
	_, err := w.readLetter(l, l.adult, v1.Action_ACTION_ADULT, "Local")
	refusedAs(t, err, connect.CodeInvalidArgument, v1.Cause_CAUSE_UNSPECIFIED)
}

// The month's letter is written once: a second request of the month gets it
// with no AI, a repeat under the key gets it as it stands, and the record of
// the key holds no letter.
func TestTheMonthsLetterIsWrittenOnce(t *testing.T) {
	t.Parallel()

	ls := &letters{}
	w := newLetterWorld(t, ls, expected, letterDay)
	l := w.learner(t)
	// Comparing answered before the window, not of the goal, is no skill of the
	// letter.
	w.clock.set(letterDay.AddDate(0, 0, -40))
	old := w.begin(t, l, l.adult, "pairs").GetAttemptId()
	if _, err := w.submit(l, l.adult, old, tap(1, 1, "21"), tap(2, 1, "30")); err != nil {
		t.Fatal(err)
	}
	w.clock.set(letterDay)
	w.portrait(t, l, l.adult, 10)
	key := uuid.NewString()
	first, err := w.writeLetter(l, l.adult, v1.LetterOccasion_LETTER_OCCASION_MONTH, key)
	if err != nil {
		t.Fatal(err)
	}
	letter := first.GetLetter()
	if len(letter.GetParagraphs()) != 3 || letter.GetTaskCount() != 10 || letter.GetLanguage() != "en" ||
		!letter.GetWrittenAt().AsTime().Equal(letterDay) || first.GetOutcome() != nil || first.GetRepeated() {
		t.Errorf("the month's letter = %v", first)
	}
	if r := ls.last(); len(r.Skills) != 1 || r.Skills[0].ID != module+"/skill/adding" {
		t.Errorf("the skills = %+v, want adding alone", r.Skills)
	}
	again, err := w.writeLetter(l, l.adult, v1.LetterOccasion_LETTER_OCCASION_MONTH, uuid.NewString())
	if err != nil || ls.count() != 1 || !again.GetLetter().GetWrittenAt().AsTime().Equal(letterDay) || again.GetOutcome() != nil {
		t.Errorf("a second month's letter = %v, %v after %d calls; want the first with no call", again, err, ls.count())
	}
	repeat, err := w.writeLetter(l, l.adult, v1.LetterOccasion_LETTER_OCCASION_MONTH, key)
	if err != nil || !repeat.GetRepeated() || len(repeat.GetLetter().GetParagraphs()) != 3 || ls.count() != 1 {
		t.Errorf("a repeat = %v, %v", repeat, err)
	}
	var record []byte
	if err := w.pool.QueryRow(t.Context(), `SELECT response FROM idempotency_keys WHERE key = $1`, key).Scan(&record); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(record), "Most went well") {
		t.Error("the record of the key holds the letter")
	}
	if p, _ := w.counted(t, l.accountID, l.adult); p.Spent != expected || p.Reserved != 0 {
		t.Errorf("the quota spent %+v, want one letter", p)
	}
}

// "Refresh" needs a letter, a task a letter counts closed after it, and no
// letter written that day; then it writes one in place of the last.
func TestRefreshWritesByItsRule(t *testing.T) {
	t.Parallel()

	ls := &letters{}
	w := newLetterWorld(t, ls, expected, letterDay)
	l := w.learner(t)
	w.portrait(t, l, l.adult, 10)
	_, err := w.writeLetter(l, l.adult, v1.LetterOccasion_LETTER_OCCASION_REFRESH, uuid.NewString())
	refusedAs(t, err, connect.CodeNotFound, v1.Cause_CAUSE_NOT_FOUND)
	if _, err := w.writeLetter(l, l.adult, v1.LetterOccasion_LETTER_OCCASION_MONTH, uuid.NewString()); err != nil {
		t.Fatal(err)
	}
	w.clock.set(letterDay.AddDate(0, 0, 1))
	_, err = w.writeLetter(l, l.adult, v1.LetterOccasion_LETTER_OCCASION_REFRESH, uuid.NewString())
	refusedAs(t, err, connect.CodeFailedPrecondition, v1.Cause_CAUSE_NO_NEW_TASKS)
	w.answerAt(t, l, l.adult, letterDay.Add(10*time.Minute), letterDay.Add(time.Hour))
	_, err = w.writeLetter(l, l.adult, v1.LetterOccasion_LETTER_OCCASION_REFRESH, uuid.NewString())
	refusedAs(t, err, connect.CodeFailedPrecondition, v1.Cause_CAUSE_LETTER_TODAY)
	next := letterDay.AddDate(0, 0, 1)
	w.clock.set(next)
	got, err := w.writeLetter(l, l.adult, v1.LetterOccasion_LETTER_OCCASION_REFRESH, uuid.NewString())
	if err != nil || !got.GetLetter().GetWrittenAt().AsTime().Equal(next) || ls.count() != 2 {
		t.Fatalf("Refresh = %v, %v after %d calls", got, err, ls.count())
	}
	var n int
	if err := w.pool.QueryRow(t.Context(), `SELECT count(*) FROM portrait_letters WHERE profile_id = $1`, l.adult).Scan(&n); err != nil || n != 1 {
		t.Errorf("the profile keeps %d letters, %v; want its last alone", n, err)
	}
	_, err = w.writeLetter(l, l.child, v1.LetterOccasion_LETTER_OCCASION_MONTH, uuid.NewString())
	refusedAs(t, err, connect.CodeFailedPrecondition, v1.Cause_CAUSE_NO_PORTRAIT)
	_, err = w.writeLetter(l, l.adult, v1.LetterOccasion_LETTER_OCCASION_UNSPECIFIED, uuid.NewString())
	refusedAs(t, err, connect.CodeInvalidArgument, v1.Cause_CAUSE_UNSPECIFIED)
}

// The AI closed and a call that gave no letter are an outcome, with the last
// letter standing: not admitted and the quota call nothing and spend nothing,
// a failure spends what the call cost.
func TestTheAIClosedOrFailedLeavesTheLastLetter(t *testing.T) {
	t.Parallel()

	ls := &letters{}
	w := newLetterWorld(t, ls, expected, letterDay)
	l := w.learner(t)
	w.portrait(t, l, l.adult, 10)
	ls.mu.Lock()
	ls.closed = true
	ls.mu.Unlock()
	got, err := w.writeLetter(l, l.adult, v1.LetterOccasion_LETTER_OCCASION_MONTH, uuid.NewString())
	if err != nil || got.GetOutcome().GetCause() != v1.Cause_CAUSE_NOT_ADMITTED || got.GetLetter() != nil || ls.count() != 0 {
		t.Errorf("not admitted, with no letter = %v, %v", got, err)
	}
	ls.mu.Lock()
	ls.closed = false
	ls.mu.Unlock()
	if _, err := w.writeLetter(l, l.adult, v1.LetterOccasion_LETTER_OCCASION_MONTH, uuid.NewString()); err != nil {
		t.Fatal(err)
	}
	ls.give(func(context.Context, tutor.LetterRequest) tutor.LetterAnswer {
		return tutor.LetterAnswer{Outcome: tutor.Outcome{Kind: tutor.Failed, Err: fmt.Errorf("the letter breaks its form")}}
	})
	next := letterDay.AddDate(0, 0, 1)
	w.answerAt(t, l, l.adult, next.Add(-time.Hour), next)
	got, err = w.writeLetter(l, l.adult, v1.LetterOccasion_LETTER_OCCASION_REFRESH, uuid.NewString())
	if err != nil || got.GetOutcome().GetCause() != v1.Cause_CAUSE_AI_FAILURE || !got.GetLetter().GetWrittenAt().AsTime().Equal(letterDay) {
		t.Errorf("a call that failed = %v, %v; want the failure beside the last letter", got, err)
	}
	if strings.Contains(w.log.String(), "Most went well") {
		t.Error("the log holds the letter's words")
	}

	poor := newLetterWorld(t, &letters{}, 2*quota.Micro(1_000_000), letterDay)
	pl := poor.learner(t)
	poor.portrait(t, pl, pl.adult, 10)
	got, err = poor.writeLetter(pl, pl.adult, v1.LetterOccasion_LETTER_OCCASION_MONTH, uuid.NewString())
	if err != nil || got.GetOutcome().GetCause() != v1.Cause_CAUSE_QUOTA || got.GetOutcome().GetNextFamilyDay() == nil {
		t.Errorf("a quota that holds no letter = %v, %v", got, err)
	}
	if p, _ := poor.counted(t, pl.accountID, pl.adult); p.Spent != 0 || p.Reserved != 0 {
		t.Errorf("the quota spent %+v on a letter it did not hold", p)
	}
}

// A repeat beside a call still going is "still going", and the quota is spent
// once.
func TestARepeatBesideTheCallIsStillGoing(t *testing.T) {
	t.Parallel()

	ls := &letters{}
	w := newLetterWorld(t, ls, expected, letterDay)
	l := w.learner(t)
	w.portrait(t, l, l.adult, 10)
	called, release := make(chan struct{}), make(chan struct{})
	ls.give(func(_ context.Context, r tutor.LetterRequest) tutor.LetterAnswer {
		close(called)
		<-release
		return letterFrom(r)
	})
	key := uuid.NewString()
	done := make(chan error, 1)
	go func() {
		_, err := w.progress.WritePortraitLetter(l.alone(t), &v1.WritePortraitLetterRequest{ProfileId: l.adult,
			Action: v1.Action_ACTION_ADULT, TimeZone: "UTC", IdempotencyKey: key, Occasion: v1.LetterOccasion_LETTER_OCCASION_MONTH})
		done <- err
	}()
	select {
	case <-called:
	case err := <-done:
		t.Fatalf("the letter ended with no call: %v", err)
	}
	_, err := w.writeLetter(l, l.adult, v1.LetterOccasion_LETTER_OCCASION_MONTH, key)
	refusedAs(t, err, connect.CodeAborted, v1.Cause_CAUSE_STILL_GOING)
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if p, _ := w.counted(t, l.accountID, l.adult); p.Spent != expected || ls.count() != 1 {
		t.Errorf("the quota spent %+v on %d calls, want one", p, ls.count())
	}
}

// learnersLetter is WritePortraitLetter of the profile by a learning action in
// UTC, for the occasion.
func (w *world) learnersLetter(l learner, profile string, occasion v1.LetterOccasion) (*v1.WritePortraitLetterResponse, error) {
	return w.progress.WritePortraitLetter(l.ctx, &v1.WritePortraitLetterRequest{ProfileId: profile, Action: v1.Action_ACTION_LEARNING,
		TimeZone: "UTC", IdempotencyKey: uuid.NewString(), Occasion: occasion})
}

// The learner the letter is about reads and writes it by a learning action at a
// profile of every age category — an adult, a learner of 13 to 17 and a child
// under 13 —, as an adult's action does at each: the learner's opening writes
// the letter of the month, by the admission of the profile's own category and
// from its quota, and "Refresh" is shut and open by the same causes.
func TestTheLearnerOfAnyAgeReadsAndWritesTheirLetter(t *testing.T) {
	t.Parallel()

	ls := &letters{}
	w := newEveryAgeLetterWorld(t, ls)
	l := w.learner(t)
	teen := w.child(t, l, "from_consent_to_18", true)
	w.exec(t, `INSERT INTO connected_modules (profile_id, module_id) VALUES ($1, $2)`, teen, module)
	for i, tc := range []struct {
		name, profile string
		category      formatv0.AgeCategory
	}{
		{"an adult", l.adult, formatv0.AgeCategoryAdult},
		{"a learner of 13 to 17", teen, formatv0.AgeCategoryFromConsentTo18},
		{"a child under 13", l.child, formatv0.AgeCategoryUnder13},
	} {
		// Each profile on days of its own, later than the last: the account's family
		// day never goes back.
		day := letterDay.AddDate(0, 0, 2*i)
		w.clock.set(day)
		w.portrait(t, l, tc.profile, 10)
		read := func() *v1.GetPortraitLetterResponse {
			t.Helper()
			got, err := w.readLetter(l, tc.profile, v1.Action_ACTION_LEARNING, "UTC")
			if err != nil {
				t.Fatalf("%s reads their letter: %v", tc.name, err)
			}
			return got
		}
		if got := read(); got.GetClosed() != v1.Cause_CAUSE_UNSPECIFIED || !got.GetDue() || got.GetLetter() != nil {
			t.Errorf("%s with a portrait and no letter = %v; want the month's due", tc.name, got)
		}
		calls := ls.count()
		ls.shutTo(tc.category)
		if got := read(); got.GetClosed() != v1.Cause_CAUSE_NOT_ADMITTED || got.GetDue() {
			t.Errorf("%s whose category the AI is closed to = %v; want not admitted", tc.name, got)
		}
		shut, err := w.learnersLetter(l, tc.profile, v1.LetterOccasion_LETTER_OCCASION_MONTH)
		if err != nil || shut.GetOutcome().GetCause() != v1.Cause_CAUSE_NOT_ADMITTED || shut.GetLetter() != nil || ls.count() != calls {
			t.Errorf("%s writes with the AI closed to the category = %v, %v; want not admitted with no call", tc.name, shut, err)
		}
		ls.shutTo("")
		written, err := w.learnersLetter(l, tc.profile, v1.LetterOccasion_LETTER_OCCASION_MONTH)
		if err != nil || len(written.GetLetter().GetParagraphs()) != 3 || written.GetOutcome() != nil || ls.count() != calls+1 {
			t.Fatalf("%s opens the portrait = %v, %v; want the month's letter by one call", tc.name, written, err)
		}
		if r := ls.last(); formatv0.AgeCategory(r.Route.Category) != tc.category {
			t.Errorf("the letter of %s went by the category %q", tc.name, r.Route.Category)
		}
		if p, _ := w.counted(t, l.accountID, tc.profile); p.Spent != expected || p.Reserved != 0 {
			t.Errorf("the quota of %s spent %+v, want one letter", tc.name, p)
		}
		if got := read(); !got.GetLetter().GetWrittenAt().AsTime().Equal(day) || got.GetClosed() != v1.Cause_CAUSE_NO_NEW_TASKS || got.GetDue() {
			t.Errorf("%s reads the letter written = %v; want it, with no new task", tc.name, got)
		}
		adults, err := w.readLetter(l, tc.profile, v1.Action_ACTION_ADULT, "UTC")
		if err != nil || !adults.GetLetter().GetWrittenAt().AsTime().Equal(day) {
			t.Errorf("an adult reads the letter of %s = %v, %v; want the same letter", tc.name, adults, err)
		}
		_, err = w.learnersLetter(l, tc.profile, v1.LetterOccasion_LETTER_OCCASION_REFRESH)
		refusedAs(t, err, connect.CodeFailedPrecondition, v1.Cause_CAUSE_NO_NEW_TASKS)
		w.answerAt(t, l, tc.profile, day.Add(10*time.Minute), day.Add(time.Hour))
		_, err = w.learnersLetter(l, tc.profile, v1.LetterOccasion_LETTER_OCCASION_REFRESH)
		refusedAs(t, err, connect.CodeFailedPrecondition, v1.Cause_CAUSE_LETTER_TODAY)
		next := day.AddDate(0, 0, 1)
		w.clock.set(next)
		if got := read(); got.GetClosed() != v1.Cause_CAUSE_UNSPECIFIED || got.GetDue() {
			t.Errorf("%s the next day = %v; want Refresh open", tc.name, got)
		}
		refreshed, err := w.learnersLetter(l, tc.profile, v1.LetterOccasion_LETTER_OCCASION_REFRESH)
		if err != nil || !refreshed.GetLetter().GetWrittenAt().AsTime().Equal(next) || ls.count() != calls+2 {
			t.Errorf("Refresh of %s = %v, %v after %d calls", tc.name, refreshed, err, ls.count()-calls)
		}
	}
}

// A learning action is a learning request: at a profile whose consent is not
// confirmed, or whose age is to be given again, it neither reads nor writes
// the letter, while an adult's reading gets the cause. An own key is the
// owner's alone, whoever asks. The letter goes with the profile.
func TestTheLearnersLetterWaitsForTheConsentAndTheAge(t *testing.T) {
	t.Parallel()

	ls := &letters{}
	w := newLetterWorld(t, ls, expected, letterDay)
	l := w.learner(t)
	waiting := w.child(t, l, "under_13", false)
	teen := w.child(t, l, "from_consent_to_18", true)
	w.exec(t, `UPDATE profiles SET country = 'AT' WHERE id = $1`, teen)
	w.exec(t, `UPDATE consents SET applied = 13 WHERE profile_id = $1`, teen)
	for profile, cause := range map[string]v1.Cause{waiting: v1.Cause_CAUSE_NO_CONSENT, teen: v1.Cause_CAUSE_AGE_NEEDED} {
		_, err := w.readLetter(l, profile, v1.Action_ACTION_LEARNING, "UTC")
		refusedAs(t, err, connect.CodeFailedPrecondition, cause)
		_, err = w.learnersLetter(l, profile, v1.LetterOccasion_LETTER_OCCASION_MONTH)
		refusedAs(t, err, connect.CodeFailedPrecondition, cause)
		if c, _ := closedOf(t, w, l, profile); c != cause {
			t.Errorf("an adult's reading: %v, want %v", c, cause)
		}
	}
	if ls.count() != 0 {
		t.Errorf("%d letters written for a profile that waits", ls.count())
	}
	_, err := w.progress.GetPortraitLetter(l.ctx, &v1.GetPortraitLetterRequest{ProfileId: l.child, Action: v1.Action_ACTION_LEARNING,
		TimeZone: "UTC", OwnKeyProvider: "anthropic"})
	refusedAs(t, err, connect.CodeInvalidArgument, v1.Cause_CAUSE_KEY_NOT_FOR_PROFILE)
	w.portrait(t, l, l.child, 10)
	if _, err := w.learnersLetter(l, l.child, v1.LetterOccasion_LETTER_OCCASION_MONTH); err != nil {
		t.Fatal(err)
	}
	w.exec(t, `DELETE FROM profiles WHERE id = $1`, l.child)
	var n int
	if err := w.pool.QueryRow(t.Context(), `SELECT count(*) FROM portrait_letters`).Scan(&n); err != nil || n != 0 {
		t.Errorf("%d letters after the profile went, %v", n, err)
	}
}

// The request of the letter holds aggregates alone: the window's counts, the
// skills with their answers, first tries, hints and traps, the skill where it
// is hard, the areas in the letter's language, and the books of the reading
// lists that serve them, those of the hard skill first — never the pseudonym
// or an ID of the learner.
func TestTheRequestOfTheLetterHoldsAggregatesAlone(t *testing.T) {
	t.Parallel()

	ls := &letters{}
	w := newLetterWorld(t, ls, expected, letterDay)
	l := w.learner(t)
	w.portrait(t, l, l.adult, 10)
	// Three attempts of comparing, each with a wrong answer of the trap
	// "first-seen", then the right one.
	for range 3 {
		a := w.begin(t, l, l.adult, "pairs").GetAttemptId()
		if _, err := w.submit(l, l.adult, a, tap(1, 1, "12"), tap(2, 1, "30")); err != nil {
			t.Fatal(err)
		}
		if res, err := w.submit(l, l.adult, a, tap(1, 1, "21"), tap(2, 1, "30")); err != nil || res.GetSolved() == nil {
			t.Fatalf("the right answer = %v, %v", res, err)
		}
	}
	if _, err := w.progress.WritePortraitLetter(l.ctx, &v1.WritePortraitLetterRequest{ProfileId: l.adult,
		Action: v1.Action_ACTION_ADULT, TimeZone: "UTC", IdempotencyKey: uuid.NewString(),
		Occasion: v1.LetterOccasion_LETTER_OCCASION_MONTH, Language: "ru-RU"}); err != nil {
		t.Fatal(err)
	}
	r := ls.last()
	comparing, adding := module+"/skill/comparing", module+"/skill/adding"
	if r.Window.Answered != 13 || r.Previous == nil || r.Language != "ru-RU" || r.Style == "" || r.Hard != comparing {
		t.Errorf("the request's counts, language, style and hard skill = %+v, %v, %q, %q, %q", r.Window, r.Previous, r.Language, r.Style, r.Hard)
	}
	skills := map[string]tutor.LetterSkill{}
	for _, sk := range r.Skills {
		skills[sk.ID] = sk
	}
	if c := skills[comparing]; c.Answered != 3 || c.FirstTry != 0 || c.Hinted != 3 || len(c.Traps) != 1 || c.Traps[0].Seen != 5 ||
		c.Title != "Comparing" || c.Area != "numbers" || c.Traps[0].Description == "" {
		t.Errorf("comparing = %+v", c)
	}
	if a := skills[adding]; a.Answered != 10 || a.FirstTry != 8 || a.Hinted != 2 || len(a.Traps) != 0 {
		t.Errorf("adding = %+v", a)
	}
	if len(r.Areas) != 1 || r.Areas[0].Code != "numbers" || r.Areas[0].Words != "Числа и счёт" {
		t.Errorf("the areas = %+v", r.Areas)
	}
	var titles []string
	for _, b := range r.Books {
		titles = append(titles, b.Title)
		if b.Module != module || (len(b.Skills) == 0 && len(b.Areas) == 0) {
			t.Errorf("the book %+v serves nothing of the request", b)
		}
	}
	if want := []string{"Which Is More?", "Counting Together", "Numbers Around Us"}; !slices.Equal(titles, want) {
		t.Errorf("the books = %v, want %v: those of the hard skill first, none that serves nothing", titles, want)
	}
	if text := fmt.Sprintf("%+v", r); strings.Contains(text, "Owl") || strings.Contains(text, l.adult) || strings.Contains(text, l.accountID) {
		t.Errorf("the request names the learner: %s", text)
	}
	if err := r.Check(); err != nil {
		t.Errorf("tutor refuses the request: %v", err)
	}
}

// The letter and the profile of abilities count a task for the skills that its
// module's current version names: after a major version that renamed adding
// summing, the window's answers on the version before are summing's in both,
// and both name it the hardest, with its trap.
func TestTheLetterAndTheAbilitiesNameOneHardestSkillAfterARetiredOne(t *testing.T) {
	t.Parallel()

	ls := &letters{}
	g := gate(t, adultFacts, config.RungAuthor)
	before := packagestest.OwnEdited(t, "choices", "1.0.0", twoAreas)
	w := worldOn(t, packagestest.Set(t, packagestest.Entry{Pkg: before, Release: "v0.2.0"}), g, letterOptions(ls, expected))
	w.current, w.connected = before, []string{module}
	l := w.learner(t)
	// Ten answers of pick, a task of adding, six of them after the wrong
	// answer of the trap first-seen.
	w.exec(t, `UPDATE profiles SET created_at = $2 WHERE id = $1`, l.adult, letterDay.AddDate(0, 0, -100))
	for i := range 10 {
		w.clock.set(letterDay.AddDate(0, 0, -1-i%5))
		if i < 6 {
			w.solve(t, l, l.adult, "five")
		} else {
			w.solve(t, l, l.adult)
		}
	}
	w.clock.set(letterDay)

	// The release after: its tag is later, so the state kept under the first is
	// computed again, by the graph of 2.0.0.
	after := packagestest.OwnEdited(t, "choices", "2.0.0", retiring)
	set := packagestest.Set(t, packagestest.Entry{Pkg: before, Release: "v0.2.0"}, packagestest.Entry{Pkg: after, Release: "v0.3.0"})
	set.Release = "v9.1.0"
	w = w.released(t, set, g, letterOptions(ls, expected))
	if got, err := w.writeLetter(l, l.adult, v1.LetterOccasion_LETTER_OCCASION_MONTH, uuid.NewString()); err != nil || got.GetLetter() == nil {
		t.Fatalf("the month's letter = %v, %v", got, err)
	}
	const summing, trap = module + "/skill/summing", module + "/trap/first-seen"
	numbers := w.abilitiesOf(t, l, l.adult)["numbers "+module]
	if numbers.GetHardestSkill() != summing || numbers.GetHardestMissed() != 6 || numbers.GetHardestTrap().GetTrap() != trap {
		t.Errorf("the hardest of numbers = %q missed %d, its trap %v; want summing missed six times, with first-seen",
			numbers.GetHardestSkill(), numbers.GetHardestMissed(), numbers.GetHardestTrap())
	}
	r := ls.last()
	if r.Hard != numbers.GetHardestSkill() {
		t.Errorf("the letter's hard skill = %q, the profile's hardest %q; want one skill", r.Hard, numbers.GetHardestSkill())
	}
	var counted tutor.LetterSkill
	for _, sk := range r.Skills {
		if sk.ID == summing {
			counted = sk
		}
	}
	if counted.Answered != 10 || counted.FirstTry != 4 || counted.Hinted != 6 || len(counted.Traps) != 1 || counted.Traps[0].Seen != 6 {
		t.Errorf("the letter's summing = %+v of %+v; want the ten answers of adding, four right at the first try, the trap seen six times",
			counted, r.Skills)
	}
}

// What api gathers for the letter can be over the bound of tutor's text — a
// trap whose catalog words run long is enough —; the letter rests on what
// fits, and is written, not refused as an AI failure before any call.
func TestALetterOverTheBoundIsFittedAndWritten(t *testing.T) {
	t.Parallel()

	long := "Chose the first number seen, not the greater one. " + strings.Repeat("Read both numbers before choosing. ", 800)
	ls := &letters{}
	g := gate(t, adultFacts, config.RungAuthor)
	pkg := packagestest.OwnEdited(t, "choices", "1.0.0", func(path string, data []byte) []byte {
		data = twoAreas(path, data)
		if path == "traps.yaml" {
			data = []byte(strings.Replace(string(data), "Chose the first number seen, not the greater one.", long, 1))
		}
		return data
	})
	w := worldOn(t, packagestest.Set(t, packagestest.Entry{Pkg: pkg, Release: "v0.2.0"}), g, letterOptions(ls, expected))
	w.current, w.connected = pkg, []string{module}
	l := w.learner(t)
	w.exec(t, `UPDATE profiles SET created_at = $2 WHERE id = $1`, l.adult, letterDay.AddDate(0, 0, -100))
	for i := range 10 {
		w.clock.set(letterDay.AddDate(0, 0, -1-i%5))
		if i < 6 {
			w.solve(t, l, l.adult, "five")
		} else {
			w.solve(t, l, l.adult)
		}
	}
	w.clock.set(letterDay)
	got, err := w.writeLetter(l, l.adult, v1.LetterOccasion_LETTER_OCCASION_MONTH, uuid.NewString())
	if err != nil || got.GetLetter() == nil || got.GetOutcome() != nil {
		t.Fatalf("the month's letter = %v, %v; want it written", got, err)
	}
	r := ls.last()
	if err := r.Check(); err != nil {
		t.Errorf("the request given = %v", err)
	}
	for _, sk := range r.Skills {
		if len(sk.Traps) > 0 {
			t.Errorf("the skill %s keeps its trap of %d bytes", sk.ID, len(sk.Traps[0].Description))
		}
	}
}

func (d *debugStub) WriteLetter(ctx context.Context, r tutor.LetterRequest, own string) tutor.LetterAnswer {
	answer := d.Stub.WriteLetter(ctx, r, own)
	d.recorded("WriteLetter", r.Route, tutor.CallLetter, "{}", 0)
	return answer
}

// On the stub of the dev mode the letter is written though tutor's list holds
// no model of it yet, where the table opens it to an adult: three paragraphs
// naming the skills of the request, and in the debug mode it is an action of
// the letter with one call of the learner's summary.
func TestTheStubWritesTheLetter(t *testing.T) {
	t.Parallel()

	g := stubGate(t)
	store := debug.New(true)
	w := worldOf(t, g, []learning.Option{learning.WithTutor(&debugStub{Stub: tutorstub.New(g), t: t}), learning.WithDebug(store)})
	w.clock.set(letterDay)
	l := w.learner(t)
	w.portrait(t, l, l.adult, 10)
	if got, err := w.readLetter(l, l.adult, v1.Action_ACTION_ADULT, "UTC"); err != nil || !got.GetDue() || got.GetClosed() != v1.Cause_CAUSE_UNSPECIFIED {
		t.Fatalf("the reading on the stub = %v, %v; want the letter due", got, err)
	}
	got, err := w.writeLetter(l, l.adult, v1.LetterOccasion_LETTER_OCCASION_MONTH, uuid.NewString())
	if err != nil || got.GetOutcome() != nil {
		t.Fatalf("the stub's letter = %v, %v", got, err)
	}
	letter := got.GetLetter()
	var skills []string
	for _, p := range letter.GetParagraphs() {
		for _, piece := range p.GetPieces() {
			if id := piece.GetSkill(); id != "" {
				skills = append(skills, id)
			}
		}
	}
	if len(letter.GetParagraphs()) != 3 || !slices.Contains(skills, module+"/skill/adding") || len(letter.GetBooks()) != 2 ||
		letter.GetBooks()[0].GetTitle() != "Counting Together" {
		t.Errorf("the stub's letter = %v; want three paragraphs naming adding, the book of adding, then of its area", letter)
	}
	taken := store.Take(l.accountID)
	if len(taken) != 1 || taken[0].GetKind() != v1.DebugActionKind_DEBUG_ACTION_KIND_LETTER || len(taken[0].GetCalls()) != 1 ||
		taken[0].GetCalls()[0].GetKind() != v1.DebugCallKind_DEBUG_CALL_KIND_LEARNER_SUMMARY {
		t.Errorf("the actions = %v, want one of the letter with one call of the summary", taken)
	}
}

// The letter is written in the language of the request's tag: the tag as it is
// when tutor writes its language and reads the tag, its language alone when the
// tag has a subtag no one knows, and English for a language tutor does not
// write; with no tag, in the profile's interface language.
func TestTheLetterIsInALanguageTutorWrites(t *testing.T) {
	t.Parallel()

	ls := &letters{}
	w := newLetterWorld(t, ls, expected, letterDay)
	l := w.learner(t)
	for i, tc := range []struct{ tag, want string }{{"en-ZX", "en"}, {"fr-FR", "en"}, {"ru-RU", "ru-RU"}, {"", "en"}} {
		// Each month a letter of its own, on the tasks of its window.
		w.clock.set(letterDay.AddDate(0, i, 0))
		w.portrait(t, l, l.adult, 10)
		got, err := w.progress.WritePortraitLetter(l.ctx, &v1.WritePortraitLetterRequest{ProfileId: l.adult,
			Action: v1.Action_ACTION_ADULT, TimeZone: "UTC", IdempotencyKey: uuid.NewString(),
			Occasion: v1.LetterOccasion_LETTER_OCCASION_MONTH, Language: tc.tag})
		if err != nil || ls.count() != i+1 || ls.last().Language != tc.want || got.GetLetter().GetLanguage() != tc.want {
			t.Fatalf("a letter of %q = %v, %v; want one written in %q", tc.tag, got, err, tc.want)
		}
	}
}

// The letter's goal for the tutor, its area, brings its words and the books
// that serve it; a goal whose month is over goes to no letter.
func TestTheGoalGoesToTheLetter(t *testing.T) {
	t.Parallel()

	ls := &letters{}
	w := newLetterWorld(t, ls, expected, letterDay)
	l := w.learner(t)
	w.portrait(t, l, l.adult, 10)
	adding := module + "/skill/adding"
	if _, err := w.setGoal(l, l.adult, area("logic")); err != nil {
		t.Fatal(err)
	}
	if _, err := w.writeLetter(l, l.adult, v1.LetterOccasion_LETTER_OCCASION_MONTH, uuid.NewString()); err != nil {
		t.Fatal(err)
	}
	r := ls.last()
	if want := []tutor.LetterGoal{{Area: "logic"}}; !slices.Equal(r.Goal, want) {
		t.Errorf("the goal = %+v, want %+v", r.Goal, want)
	}
	if len(r.Skills) != 1 || r.Skills[0].ID != adding {
		t.Errorf("the skills = %+v, want adding alone", r.Skills)
	}
	var codes, titles []string
	for _, a := range r.Areas {
		codes = append(codes, a.Code)
	}
	for _, b := range r.Books {
		titles = append(titles, b.Title)
	}
	if !slices.Equal(codes, []string{"logic", "numbers"}) || !slices.Contains(titles, "Knights and Puzzles") {
		t.Errorf("the areas = %v and the books = %v, want logic's among them", codes, titles)
	}

	over := w.learner(t)
	w.portrait(t, over, over.adult, 10)
	if _, err := w.setGoal(over, over.adult, area("logic")); err != nil {
		t.Fatal(err)
	}
	now := w.clock.now()
	w.exec(t, `UPDATE goals SET set_at = $2, until = $3 WHERE profile_id = $1`, over.adult, now.AddDate(0, -1, 0), now.Add(-time.Second))
	if _, err := w.writeLetter(over, over.adult, v1.LetterOccasion_LETTER_OCCASION_MONTH, uuid.NewString()); err != nil {
		t.Fatal(err)
	}
	if r := ls.last(); len(r.Goal) != 0 {
		t.Errorf("the goal past its month = %+v, want none", r.Goal)
	}
}

// What the letter cannot read is refused before anything: a zone, a language
// tag, too little time; an age to give again is the adult's reading's cause; an
// own key of an adult leaves the letter open with no quota; and a request tutor
// would refuse — tasks with no evidence, no skill to name — is "AI failure"
// with no call and nothing spent.
func TestTheLetterRefusesWhatItCannotRead(t *testing.T) {
	t.Parallel()

	ls := &letters{}
	w := newLetterWorld(t, ls, expected, letterDay)
	l := w.learner(t)
	write := func(ctx context.Context, zone, language string) (*v1.WritePortraitLetterResponse, error) {
		return w.progress.WritePortraitLetter(ctx, &v1.WritePortraitLetterRequest{ProfileId: l.adult, Action: v1.Action_ACTION_ADULT,
			TimeZone: zone, IdempotencyKey: uuid.NewString(), Occasion: v1.LetterOccasion_LETTER_OCCASION_MONTH, Language: language})
	}
	_, err := write(l.ctx, "Local", "")
	refusedAs(t, err, connect.CodeInvalidArgument, v1.Cause_CAUSE_UNSPECIFIED)
	_, err = w.readLetter(l, uuid.NewString(), v1.Action_ACTION_ADULT, "UTC")
	refusedAs(t, err, connect.CodeNotFound, v1.Cause_CAUSE_NO_PROFILE)
	_, err = w.progress.WritePortraitLetter(l.ctx, &v1.WritePortraitLetterRequest{ProfileId: l.child, Action: v1.Action_ACTION_ADULT,
		TimeZone: "UTC", IdempotencyKey: uuid.NewString(), Occasion: v1.LetterOccasion_LETTER_OCCASION_MONTH,
		OwnKey: &v1.OwnKey{Provider: "anthropic", Key: "sk-own"}})
	refusedAs(t, err, connect.CodeInvalidArgument, v1.Cause_CAUSE_KEY_NOT_FOR_PROFILE)
	_, err = write(l.ctx, "UTC", "not a tag")
	refusedAs(t, err, connect.CodeInvalidArgument, v1.Cause_CAUSE_UNSPECIFIED)

	teen := w.child(t, l, "from_consent_to_18", true)
	w.exec(t, `UPDATE profiles SET country = 'AT' WHERE id = $1`, teen)
	w.exec(t, `UPDATE consents SET applied = 13 WHERE profile_id = $1`, teen)
	if c, _ := closedOf(t, w, l, teen); c != v1.Cause_CAUSE_AGE_NEEDED {
		t.Errorf("an age to give again: %v", c)
	}

	now := w.clock.now()
	w.exec(t, `UPDATE profiles SET created_at = $2 WHERE id = $1`, l.adult, now.AddDate(0, 0, -100))
	for i := range 10 {
		w.try(t, l.adult, tried{started: now.AddDate(0, 0, -1-i), reason: "correct"})
	}
	got, err := w.progress.GetPortraitLetter(l.ctx, &v1.GetPortraitLetterRequest{ProfileId: l.adult, Action: v1.Action_ACTION_ADULT,
		TimeZone: "UTC", OwnKeyProvider: "anthropic"})
	if err != nil || got.GetClosed() != v1.Cause_CAUSE_UNSPECIFIED || !got.GetDue() {
		t.Errorf("an own key's reading = %v, %v; want the letter due", got, err)
	}
	short, cancel := context.WithTimeout(l.ctx, time.Second)
	defer cancel()
	_, err = write(short, "UTC", "")
	refusedAs(t, err, connect.CodeDeadlineExceeded, v1.Cause_CAUSE_UNSPECIFIED)
	got2, err := write(l.ctx, "UTC", "")
	if err != nil || got2.GetOutcome().GetCause() != v1.Cause_CAUSE_AI_FAILURE || got2.GetLetter() != nil || ls.count() != 0 {
		t.Errorf("a request tutor refuses = %v, %v after %d calls; want AI failure with no call", got2, err, ls.count())
	}
	if p, _ := w.counted(t, l.accountID, l.adult); p.Spent != 0 || p.Reserved != 0 {
		t.Errorf("the quota spent %+v on no call", p)
	}
}
