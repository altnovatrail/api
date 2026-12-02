package learning_test

import (
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	v1 "github.com/altnovatrail/spec/contracts/novatrail/api/v1"
	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/protobuf/proto"

	"github.com/altnovatrail/api/internal/rpc"
)

// indicators is the indicators of the portrait of the profile, by the action,
// in the time zone.
func (w *world) indicators(l learner, profile string, action v1.Action, zone string) (*v1.GetIndicatorsResponse, error) {
	return w.progress.GetIndicators(l.ctx, &v1.GetIndicatorsRequest{ProfileId: profile, Action: action, TimeZone: zone})
}

// tried is an attempt written straight to the database as the indicators read
// it: of the task pick of the module choices, on its current version unless
// another digest is named, unless another task or a kind of paper is named,
// begun at started, with its last action after it by
// lasted, closed by reason — open when it is empty —, with wrong wrong
// answers, and the techniques or the leading question asked for, or grown-up
// mode acted on.
type tried struct {
	task, digest               string
	paper, sheet               bool
	started                    time.Time
	lasted                     time.Duration
	reason                     string
	wrong                      int
	techniques, leading, grown bool
}

// try writes the attempt a of the profile.
func (w *world) try(t *testing.T, profile string, a tried) {
	t.Helper()
	last := a.started.Add(a.lasted)
	var closed *time.Time
	var reason *string
	if a.reason != "" {
		closed, reason = &last, &a.reason
	}
	at := func(on bool) *time.Time {
		if on {
			return &a.started
		}
		return nil
	}
	if a.paper || a.sheet {
		module, task := (*string)(nil), (*string)(nil)
		if a.sheet {
			m, k := "example/sheet", "sum"
			module, task = &m, &k
		}
		w.exec(t, `INSERT INTO attempts (profile_id, kind, paper_page, started_at, last_action_at, close_reason, closed_at,
				sheet_module, sheet_task)
			VALUES ($1, 'paper', 'page', $2, $3, $4, $5, $6, $7)`, profile, a.started, last, reason, closed, module, task)
		return
	}
	task, digest := a.task, a.digest
	if task == "" {
		task = "pick"
	}
	if digest == "" {
		digest = string(w.current.Digest)
	}
	w.exec(t, `INSERT INTO attempts (profile_id, package_digest, module_id, module_version, module_format_version,
			module_kit_version, task_id, seed, choice_id, started_at, last_action_at, close_reason, closed_at, wrong_answers,
			requested_techniques_at, leading_question_at, grown_up_at)
		VALUES ($1, $2, $3, '1.0.0', '0.4', 'v0.3.0', $4, 7, $5, $6, $7, $8, $9, $10, $11, $12, $13)`,
		profile, digest, module, task, w.choice(t, profile, task), a.started, last, reason, closed, a.wrong,
		at(a.techniques), at(a.leading), at(a.grown))
}

// answers is the counts of the answers of c: those that count, those right at
// the first try, and those that needed a hint.
func answers(c *v1.IndicatorCounts) [3]int32 {
	return [3]int32{c.GetAnsweredAttempts(), c.GetFirstTryAttempts(), c.GetHintedAttempts()}
}

// The answers count the attempts of tasks of a module that give evidence the
// model reads, but for one closed "unchecked": no attempt of a task with a
// rubric, left with no wrong answer, that grown-up mode acted on, whose
// evidence is owed on a package the image no longer holds, or of a task from
// paper or of a module on the sheet. Those that had help are in the
// hints alone, a correct answer after a technique asked for too, and the
// others closed correct with no wrong answer at the first try; an attempt of
// a module disconnected since still counts. The days and the minutes count
// every attempt of a task of a module, of a task with a rubric too, and none
// from paper.
func TestTheAnswersLeaveOutWhatGivesNoEvidence(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	l := w.learner(t)
	now := time.Date(2026, 6, 10, 12, 0, 0, 0, time.UTC)
	w.clock.set(now)
	w.exec(t, `UPDATE profiles SET created_at = $2 WHERE id = $1`, l.child, now.AddDate(0, 0, -100))
	day := func(back int) time.Time { return now.AddDate(0, 0, -back) }
	for _, a := range []tried{
		{started: day(2), reason: "correct"},                               // the first try
		{started: day(2), reason: "correct", wrong: 1},                     // a rung of the ladder
		{started: day(2), reason: "correct", techniques: true},             // a technique on request
		{started: day(2), reason: "correct", leading: true},                // the leading question on request
		{started: day(3), reason: "left", wrong: 2},                        // left with a wrong answer: a hint
		{started: day(3), reason: "not_suitable", wrong: 1},                // as left
		{started: day(3), reason: "solution_shown"},                        // answered, neither
		{started: day(3), reason: "left"},                                  // left with no wrong answer
		{started: day(3), reason: "abandoned"},                             // as left
		{started: day(3), reason: "correct", grown: true},                  // grown-up mode acted on
		{started: day(3), reason: "unchecked"},                             // no outcome of the learner's
		{started: day(4), task: "story", reason: "done", techniques: true}, // a task with a rubric
		{started: day(4), task: "story", reason: "unchecked"},
		{started: day(4), reason: "correct", digest: "sha256:" + strings.Repeat("0", 64)}, // its package gone, its evidence owed                 // a task with a rubric, unchecked
		{started: day(5), paper: true, reason: "correct"},                                 // a task from paper
		{started: day(5), sheet: true, reason: "correct"},                                 // a module on the sheet
		{started: day(5), paper: true, sheet: true, lasted: 10 * time.Minute},             // one open
	} {
		w.try(t, l.child, a)
	}
	got, err := w.indicators(l, l.child, v1.Action_ACTION_LEARNING, "UTC")
	if err != nil {
		t.Fatal(err)
	}
	if a := answers(got.GetCurrent()); a != [3]int32{7, 1, 5} {
		t.Errorf("the answers, the first tries and the hints = %v, want 7, 1 and 5", a)
	}
	if c := got.GetCurrent(); c.GetPracticeDays() != 3 || c.GetPracticeMinutes() != 0 {
		t.Errorf("the days and the minutes = %d and %d, want three days of the module's attempts and none from paper",
			c.GetPracticeDays(), c.GetPracticeMinutes())
	}

	w.exec(t, `DELETE FROM connected_modules WHERE profile_id = $1`, l.child)
	gone, err := w.indicators(l, l.child, v1.Action_ACTION_ADULT, "UTC")
	if err != nil {
		t.Fatal(err)
	}
	if a := answers(gone.GetCurrent()); a != [3]int32{7, 1, 5} || gone.GetCurrent().GetMastered() != 0 {
		t.Errorf("with the module disconnected the answers = %v and %d mastered, want them as before and none", a,
			gone.GetCurrent().GetMastered())
	}
}

// The minutes of an attempt are from its beginning to its last action, 30 at
// most, an open one's too; the sum is rounded down, not each attempt.
func TestTheMinutesAreCappedAndTheSumRoundedDown(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	l := w.learner(t)
	now := time.Date(2026, 6, 10, 12, 0, 0, 0, time.UTC)
	w.clock.set(now)
	w.exec(t, `UPDATE profiles SET created_at = $2 WHERE id = $1`, l.child, now.AddDate(0, 0, -10))
	for _, a := range []tried{
		{started: now.Add(-5 * time.Hour), lasted: 90 * time.Second, reason: "correct"},
		{started: now.Add(-4 * time.Hour), lasted: 90 * time.Second, reason: "left"},
		{started: now.Add(-3 * time.Hour), lasted: 3 * time.Hour, reason: "abandoned"},
		{started: now.Add(-time.Hour), lasted: 59 * time.Second},
	} {
		w.try(t, l.child, a)
	}
	got, err := w.indicators(l, l.child, v1.Action_ACTION_LEARNING, "UTC")
	if err != nil {
		t.Fatal(err)
	}
	if c := got.GetCurrent(); c.GetPracticeMinutes() != 33 || c.GetPracticeDays() != 1 {
		t.Errorf("the minutes and the days = %d and %d, want 33 — 1.5 + 1.5 + 30 + 0.98 — on one day",
			c.GetPracticeMinutes(), c.GetPracticeDays())
	}
}

// The window is 28 days by the calendar of the zone, the change of the clocks
// in it moving its first midnight by no hour: an attempt at 23:59 before that
// midnight is of the 28 days before, one at the midnight of the window, and
// the midnight of the day of the request begins its day. The same moments by
// another zone fall on other days.
func TestTheWindowIsTheDaysOfTheZone(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	l := w.learner(t)
	berlin, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Fatal(err)
	}
	// The clocks go forward on 29 March, between the window's first day and the
	// request.
	now := time.Date(2026, 4, 10, 12, 0, 0, 0, berlin)
	w.clock.set(now)
	w.exec(t, `UPDATE profiles SET created_at = $2 WHERE id = $1`, l.child, now.AddDate(0, 0, -100))
	first := time.Date(2026, 3, 14, 0, 0, 0, 0, berlin)
	today := time.Date(2026, 4, 10, 0, 0, 0, 0, berlin)
	for _, at := range []time.Time{first.Add(-time.Minute), first, today.Add(-time.Minute), today} {
		w.try(t, l.child, tried{started: at, reason: "correct"})
	}
	got, err := w.indicators(l, l.child, v1.Action_ACTION_LEARNING, "Europe/Berlin")
	if err != nil {
		t.Fatal(err)
	}
	if got.GetWindowDays() != 28 || got.GetPrevious() == nil {
		t.Fatalf("the window has %d days and the 28 before %v, want 28 and them", got.GetWindowDays(), got.GetPrevious())
	}
	if c, p := got.GetCurrent(), got.GetPrevious(); c.GetAnsweredAttempts() != 3 || c.GetPracticeDays() != 3 ||
		p.GetAnsweredAttempts() != 1 || p.GetPracticeDays() != 1 {
		t.Errorf("by Berlin the window has %d attempts on %d days and the days before %d on %d, want 3 on 3 and 1 on 1",
			c.GetAnsweredAttempts(), c.GetPracticeDays(), p.GetAnsweredAttempts(), p.GetPracticeDays())
	}
	weeks := got.GetWeeks()
	if last := weeks[len(weeks)-1]; last.GetPracticeDays() != 2 || last.GetAnsweredAttempts() != 2 {
		t.Errorf("the current week has %d attempts on %d days, want the two of its Thursday and Friday",
			last.GetAnsweredAttempts(), last.GetPracticeDays())
	}

	utc, err := w.indicators(l, l.child, v1.Action_ACTION_LEARNING, "UTC")
	if err != nil {
		t.Fatal(err)
	}
	if c, p := utc.GetCurrent(), utc.GetPrevious(); c.GetAnsweredAttempts() != 2 || c.GetPracticeDays() != 1 ||
		p.GetAnsweredAttempts() != 2 || p.GetPracticeDays() != 1 {
		t.Errorf("by UTC the window has %d attempts on %d days and the days before %d on %d, want 2 on 1 and 2 on 1",
			c.GetAnsweredAttempts(), c.GetPracticeDays(), p.GetAnsweredAttempts(), p.GetPracticeDays())
	}
}

// A profile younger than the window has the days from the one it was created
// on, and no 28 days before; its weeks are those of the history.
func TestAYoungProfileHasAShorterWindow(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	l := w.learner(t)
	tokyo, err := time.LoadLocation("Asia/Tokyo")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 6, 10, 12, 0, 0, 0, tokyo)
	w.clock.set(now)
	fresh, err := w.indicators(l, l.child, v1.Action_ACTION_LEARNING, "Asia/Tokyo")
	if err != nil || fresh.GetWindowDays() != 1 || fresh.GetPrevious() != nil || len(fresh.GetWeeks()) != 1 {
		t.Fatalf("the indicators of a profile created today = %v, %v; want one day, one week and nothing before", fresh, err)
	}
	// Created at 23:30 by Tokyo five days ago: six days.
	w.exec(t, `UPDATE profiles SET created_at = $2 WHERE id = $1`, l.child, time.Date(2026, 6, 5, 23, 30, 0, 0, tokyo))
	got, err := w.indicators(l, l.child, v1.Action_ACTION_LEARNING, "Asia/Tokyo")
	if err != nil || got.GetWindowDays() != 6 || got.GetPrevious() != nil {
		t.Errorf("the indicators of a profile of five days = %v, %v; want six days and nothing before", got, err)
	}
	history, err := w.history(l, l.child, v1.Action_ACTION_LEARNING, "Asia/Tokyo")
	if err != nil || len(got.GetWeeks()) != len(history.GetWeeks()) {
		t.Errorf("the indicators have %d weeks and the history %d, %v", len(got.GetWeeks()), len(history.GetWeeks()), err)
	}
}

// The skills mastered and due for review are the map's, by the replays of the
// history: the current week's are the window's, at the request, and the 28
// days before end with the skills mastered at the start of the window, as the
// map names them. Of those due at the request, the one practised longest ago
// gives its last practice; while none is due there is none. The indicators
// write nothing but the cache of the history.
func TestTheSkillsAreTheHistorys(t *testing.T) {
	t.Parallel()

	w := bandedWorld(t)
	l := w.learner(t)
	w.exec(t, `UPDATE profiles SET grade = 6, created_at = now() - interval '60 days' WHERE id = $1`, l.child)
	for _, band := range []string{"grades-1-2", "grades-3-4", "grades-5-6"} {
		if _, err := w.progress.SetModuleLevel(l.ctx, &v1.SetModuleLevelRequest{ProfileId: l.child, ModuleId: module, Band: band}); err != nil {
			t.Fatal(err)
		}
	}
	for range 5 {
		w.compare(t, l, l.child)
	}
	got, err := w.indicators(l, l.child, v1.Action_ACTION_LEARNING, "UTC")
	if err != nil {
		t.Fatal(err)
	}
	weeks := got.GetWeeks()
	if got.GetCurrent().GetMastered() != 1 || weeks[len(weeks)-1].GetMastered() != 1 || got.GetPrevious().GetMastered() != 0 ||
		weeks[len(weeks)-2].GetMastered() != 0 {
		t.Errorf("mastered now %d, in the current week %d, in the week before %d and before the window %d; want 1, 1, 0 and 0",
			got.GetCurrent().GetMastered(), weeks[len(weeks)-1].GetMastered(), weeks[len(weeks)-2].GetMastered(),
			got.GetPrevious().GetMastered())
	}
	if got.GetCurrent().GetDueForReview() != 0 || got.GetLongestDuePracticedAt() != nil {
		t.Errorf("a skill mastered now is due %d, last practised %v; want none", got.GetCurrent().GetDueForReview(),
			got.GetLongestDuePracticedAt())
	}

	w.clock.move(200 * 24 * time.Hour)
	state := w.stateOf(t, l.child)
	before := len(w.log.String())
	later, err := w.indicators(l, l.child, v1.Action_ACTION_ADULT, "America/Los_Angeles")
	if err != nil {
		t.Fatal(err)
	}
	if line := w.log.String()[before:]; !strings.Contains(line, "GetIndicators") || strings.Contains(line, "Los_Angeles") {
		t.Errorf("the line of the request names its zone, or is none:\n%s", line)
	}
	if after := w.stateOf(t, l.child); after != state {
		t.Errorf("the indicators wrote:\nbefore\n%s\nafter\n%s", state, after)
	}
	if _, _, row := w.cachedHistory(t, l.child); strings.Contains(row, "America") || strings.Contains(row, "Los_Angeles") {
		t.Errorf("the cache names the zone: %s", row)
	}
	m, err := w.cognitiveMap(l, l.child, v1.Action_ACTION_ADULT, "America/Los_Angeles")
	if err != nil {
		t.Fatal(err)
	}
	comparing := m.GetModules()[0].GetSkills()[1]
	if later.GetCurrent().GetMastered() != 1 || later.GetCurrent().GetDueForReview() != 1 || !comparing.GetReviewDue() &&
		comparing.GetReviewDate().AsTime().After(w.clock.now()) {
		t.Fatalf("200 days later %d are mastered and %d due, the map's comparing %v; want it due", later.GetCurrent().GetMastered(),
			later.GetCurrent().GetDueForReview(), comparing)
	}
	if !proto.Equal(later.GetLongestDuePracticedAt(), comparing.GetLastPracticedAt()) {
		t.Errorf("the longest due was practised %v, want comparing's last practice %v", later.GetLongestDuePracticedAt(),
			comparing.GetLastPracticedAt())
	}
	if p := later.GetPrevious(); p.GetMastered() != int32(len(m.GetWindowStart().GetMasteredSkills())) || p.GetMastered() != 1 {
		t.Errorf("before the window %d are mastered, at the map's start of the window %v", p.GetMastered(),
			m.GetWindowStart().GetMasteredSkills())
	}
	history, err := w.history(l, l.child, v1.Action_ACTION_ADULT, "America/Los_Angeles")
	if err != nil {
		t.Fatal(err)
	}
	if len(later.GetWeeks()) != len(history.GetWeeks()) {
		t.Fatalf("the indicators have %d weeks and the history %d", len(later.GetWeeks()), len(history.GetWeeks()))
	}
	for i, week := range history.GetWeeks() {
		want := int32(0)
		for _, s := range week.GetModules()[0].GetSkills() {
			if s.GetMasteryBand() != "" {
				want++
			}
		}
		if later.GetWeeks()[i].GetMastered() != want {
			t.Errorf("week %d has %d mastered, the history %d", i, later.GetWeeks()[i].GetMastered(), want)
		}
	}
}

// The indicators are of a learning action with can_learn or of an adult's with
// can_view, refused for the consent and the age as the map is, and a time
// zone that is none is invalid_argument.
func TestTheIndicatorsAreByTheRightsTheConsentAndTheZone(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	l := w.learner(t)
	_, err := w.indicators(l, l.child, v1.Action_ACTION_UNSPECIFIED, "UTC")
	refusedAs(t, err, connect.CodeInvalidArgument, v1.Cause_CAUSE_UNSPECIFIED)
	w.denyLearn.Store(true)
	if _, err := w.indicators(l, l.child, v1.Action_ACTION_ADULT, "UTC"); err != nil {
		t.Errorf("a viewer's indicators = %v", err)
	}
	_, err = w.indicators(l, l.child, v1.Action_ACTION_LEARNING, "UTC")
	refusedAs(t, err, connect.CodePermissionDenied, v1.Cause_CAUSE_UNSPECIFIED)
	w.denyLearn.Store(false)
	w.denyView.Store(true)
	_, err = w.indicators(l, l.child, v1.Action_ACTION_ADULT, "UTC")
	refusedAs(t, err, connect.CodePermissionDenied, v1.Cause_CAUSE_UNSPECIFIED)
	w.denyView.Store(false)

	unconsented := w.child(t, l, "under_13", false)
	teen := w.child(t, l, "from_consent_to_18", true)
	w.exec(t, `UPDATE profiles SET country = 'AT' WHERE id = $1`, teen)
	w.exec(t, `UPDATE consents SET applied = 13 WHERE profile_id = $1`, teen)
	_, err = w.indicators(l, unconsented, v1.Action_ACTION_LEARNING, "UTC")
	refusedAs(t, err, connect.CodeFailedPrecondition, v1.Cause_CAUSE_NO_CONSENT)
	_, err = w.indicators(l, teen, v1.Action_ACTION_LEARNING, "UTC")
	refusedAs(t, err, connect.CodeFailedPrecondition, v1.Cause_CAUSE_AGE_NEEDED)
	for _, profile := range []string{unconsented, teen} {
		if _, err := w.indicators(l, profile, v1.Action_ACTION_ADULT, "UTC"); err != nil {
			t.Errorf("the adult's indicators of a profile with no consent or its age to give = %v", err)
		}
	}
	for _, zone := range []string{"", "Local", "Mars/Olympus_Mons"} {
		_, err := w.indicators(l, l.child, v1.Action_ACTION_LEARNING, zone)
		refusedAs(t, err, connect.CodeInvalidArgument, v1.Cause_CAUSE_UNSPECIFIED)
	}
}

// Indicators on a database that fails are unavailable, at each step, the
// writing of the history's cache too.
func TestIndicatorsOnADatabaseThatFailsAreUnavailable(t *testing.T) {
	t.Parallel()

	for _, failOn := range []string{"FROM connected_modules", "SELECT created_at FROM profiles", "FROM map_history",
		"a.started_at >= $2", "INSERT INTO map_history"} {
		t.Run(failOn, func(t *testing.T) {
			t.Parallel()

			w := newWorld(t, func(p *pgxpool.Pool) rpc.DB { return &failing{Pool: p, failOn: failOn} })
			l := w.learner(t)
			w.exec(t, `UPDATE profiles SET created_at = now() - interval '60 days' WHERE id = $1`, l.child)
			_, err := w.indicators(l, l.child, v1.Action_ACTION_ADULT, "UTC")
			if connect.CodeOf(err) != connect.CodeUnavailable {
				t.Errorf("the indicators = %v, want unavailable", err)
			}
		})
	}
}
