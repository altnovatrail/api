package learning_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	v1 "github.com/altnovatrail/spec/contracts/novatrail/api/v1"
	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/protobuf/proto"

	"github.com/altnovatrail/api/internal/rpc"
)

// history is the history of the cognitive map of the profile, by the action, in
// the time zone.
func (w *world) history(l learner, profile string, action v1.Action, zone string) (*v1.GetMapHistoryResponse, error) {
	return w.progress.GetMapHistory(l.ctx, &v1.GetMapHistoryRequest{ProfileId: profile, Action: action, TimeZone: zone})
}

// cachedHistory is the profile's row of the cache of the history: the ends of
// its weeks, the number of its last evidence, and the row whole as text; none
// is no ends.
func (w *world) cachedHistory(t *testing.T, profile string) (ends []time.Time, lastSeq int64, row string) {
	t.Helper()
	rows, err := w.pool.Query(t.Context(), `SELECT week_ends, last_seq, row_to_json(h)::text FROM map_history h WHERE profile_id = $1`, profile)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		if err := rows.Scan(&ends, &lastSeq, &row); err != nil {
			t.Fatal(err)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return ends, lastSeq, row
}

// comparingOf is the state of the skill comparing of the module choices in a
// week, or nil with no such skill.
func comparingOf(week *v1.HistoryWeek) *v1.SkillState {
	for _, m := range week.GetModules() {
		for _, s := range m.GetSkills() {
			if m.GetModuleId() == module && s.GetSkill() == "comparing" {
				return s
			}
		}
	}
	return nil
}

// comparings is the evidence of the skill comparing of the module choices in a
// week, or -1 with no such skill.
func comparings(week *v1.HistoryWeek) int32 {
	if s := comparingOf(week); s != nil {
		return s.GetEvidenceCount()
	}
	return -1
}

// solvedOf is, week by week, how many tasks of comparing the learner solved;
// the pool of comparing is the template greater and the task pairs in each.
func solvedOf(t *testing.T, h *v1.GetMapHistoryResponse) []int32 {
	t.Helper()
	var out []int32
	for i, week := range h.GetWeeks() {
		s := comparingOf(week)
		if s.GetPoolTasks() != 2 || s.GetNoTasks() {
			t.Errorf("week %d: comparing = %v, want a pool of 2 tasks", i, s)
		}
		out = append(out, s.GetSolvedTasks())
	}
	return out
}

// beginnings is the moments the weeks begin at.
func beginnings(h *v1.GetMapHistoryResponse) []time.Time {
	var out []time.Time
	for _, week := range h.GetWeeks() {
		out = append(out, week.GetBeginsAt().AsTime())
	}
	return out
}

// mondayBefore is midnight of the Monday of the week of at in zone, back weeks
// before.
func mondayBefore(at time.Time, zone *time.Location, back int) time.Time {
	local := at.In(zone)
	y, m, d := local.Date()
	return time.Date(y, m, d-(int(local.Weekday())+6)%7-7*back, 0, 0, 0, 0, zone)
}

// The history is twelve weeks from Monday to Monday by the zone, the current
// one last and the map of the request. A piece of evidence at midnight on a
// Monday is of the week that begins then, and of the one before by a zone where
// that moment is still Sunday; so is its attempt, closed correct, which a week
// counts its task solved by from then on, in a pool that is the request's in
// every week; a task opened and left the week before is solved in none, and the
// template solved again is the same task. The replays are kept, under the ends
// of the weeks and the last evidence, and kept again by a request of another
// zone or after new evidence; the zone is in no row and no line of a request.
func TestTheHistoryIsTheMapWeekByWeek(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	l := w.learner(t)
	berlin, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Fatal(err)
	}
	monday := mondayBefore(time.Now(), berlin, 3)
	w.exec(t, `UPDATE profiles SET created_at = $2 WHERE id = $1`, l.child, monday.AddDate(0, 0, -100))
	w.try(t, l.child, tried{task: "pairs", started: monday.AddDate(0, 0, -7), reason: "left"})
	w.clock.set(monday)
	w.compare(t, l, l.child)
	w.clock.set(monday.AddDate(0, 0, 10))

	before := len(w.log.String())
	got, err := w.history(l, l.child, v1.Action_ACTION_LEARNING, "Europe/Berlin")
	if err != nil {
		t.Fatal(err)
	}
	weeks := got.GetWeeks()
	if len(weeks) != 12 || !weeks[10].GetBeginsAt().AsTime().Equal(monday) || !weeks[11].GetBeginsAt().AsTime().Equal(monday.AddDate(0, 0, 7)) {
		t.Fatalf("the weeks begin %v, want twelve, the last two at %v and a week after", beginnings(got), monday)
	}
	for i, week := range weeks[1:] {
		if !week.GetBeginsAt().AsTime().Equal(mondayBefore(weeks[i].GetBeginsAt().AsTime(), berlin, -1)) {
			t.Errorf("week %d begins at %v, not a week after the one before", i+1, week.GetBeginsAt().AsTime())
		}
	}
	if comparings(weeks[9]) != 0 || comparings(weeks[10]) != 1 || comparings(weeks[11]) != 1 {
		t.Errorf("the evidence of comparing by week = %d, %d, %d; want it from the week that begins with it",
			comparings(weeks[9]), comparings(weeks[10]), comparings(weeks[11]))
	}
	if solved := solvedOf(t, got); !slices.Equal(solved, []int32{0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 1, 1}) {
		t.Errorf("the tasks of comparing solved by week = %v, want one from the week its attempt closed correct in", solved)
	}
	now, err := w.cognitiveMap(l, l.child, v1.Action_ACTION_LEARNING, "Europe/Berlin")
	if err != nil {
		t.Fatal(err)
	}
	if len(weeks[11].GetModules()) != 1 || !proto.Equal(weeks[11].GetModules()[0], now.GetModules()[0]) {
		t.Errorf("the current week = %v, want the map %v", weeks[11].GetModules(), now.GetModules())
	}
	ends, berlinSeq, row := w.cachedHistory(t, l.child)
	if !slices.EqualFunc(ends, beginnings(got)[1:], time.Time.Equal) || berlinSeq == 0 {
		t.Errorf("the cache is of the ends %v through %d, want the ends of the past weeks", ends, berlinSeq)
	}
	if line := w.log.String()[before:]; !strings.Contains(line, "GetMapHistory") || strings.Contains(line, "Berlin") {
		t.Errorf("the line of the request names its zone, or is none:\n%s", line)
	}

	london, err := w.history(l, l.child, v1.Action_ACTION_ADULT, "Europe/London")
	if err != nil {
		t.Fatal(err)
	}
	if comparings(london.GetWeeks()[9]) != 1 || solvedOf(t, london)[9] != 1 {
		t.Errorf("by London the week before has comparing %d times, want once: the evidence was on its Sunday", comparings(london.GetWeeks()[9]))
	}
	ends, _, londonRow := w.cachedHistory(t, l.child)
	if !slices.EqualFunc(ends, beginnings(london)[1:], time.Time.Equal) {
		t.Errorf("the cache after London is of the ends %v, want London's", ends)
	}
	for _, r := range []string{row, londonRow} {
		if strings.Contains(r, "Europe") || strings.Contains(r, "Berlin") || strings.Contains(r, "London") {
			t.Errorf("the cache names the zone: %s", r)
		}
	}

	w.compare(t, l, l.child)
	again, err := w.history(l, l.child, v1.Action_ACTION_ADULT, "Europe/London")
	if err != nil {
		t.Fatal(err)
	}
	if solved := solvedOf(t, again); solved[11] != 1 {
		t.Errorf("the template solved again makes %d tasks of comparing solved, want one", solved[11])
	}
	if _, seq, _ := w.cachedHistory(t, l.child); seq <= berlinSeq || comparings(again.GetWeeks()[11]) != 2 || comparings(again.GetWeeks()[10]) != 1 {
		t.Errorf("after new evidence the cache is through %d, from %d, and the last weeks have comparing %d and %d times",
			seq, berlinSeq, comparings(again.GetWeeks()[11]), comparings(again.GetWeeks()[10]))
	}
}

// A profile younger than the twelve weeks has a week less for each it did not
// live, the first the one it was created in, and one in its first week has the
// current one alone. A profile with no module of the map has its weeks with no
// module, and no cache.
func TestTheHistoryBeginsWithTheProfile(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	l := w.learner(t)
	got, err := w.history(l, l.child, v1.Action_ACTION_LEARNING, "Asia/Tokyo")
	if err != nil || len(got.GetWeeks()) != 1 || len(got.GetWeeks()[0].GetModules()) != 1 {
		t.Fatalf("the history of a new profile = %v, %v; want the current week alone", got, err)
	}
	tokyo, err := time.LoadLocation("Asia/Tokyo")
	if err != nil {
		t.Fatal(err)
	}
	now := w.clock.now()
	created := now.AddDate(0, 0, -20)
	w.exec(t, `UPDATE profiles SET created_at = $2 WHERE id = $1`, l.child, created)
	var want []time.Time
	for begin := mondayBefore(created, tokyo, 0); !begin.After(now); begin = mondayBefore(begin, tokyo, -1) {
		want = append(want, begin)
	}
	younger, err := w.history(l, l.child, v1.Action_ACTION_LEARNING, "Asia/Tokyo")
	if err != nil || !slices.EqualFunc(beginnings(younger), want, time.Time.Equal) {
		t.Errorf("the weeks of a profile of 20 days begin %v, %v; want %v", beginnings(younger), err, want)
	}

	w.exec(t, `DELETE FROM connected_modules WHERE profile_id = $1`, l.adult)
	w.exec(t, `UPDATE profiles SET created_at = $2 WHERE id = $1`, l.adult, created)
	none, err := w.history(l, l.adult, v1.Action_ACTION_LEARNING, "Asia/Tokyo")
	if err != nil || len(none.GetWeeks()) != len(want) || slices.ContainsFunc(none.GetWeeks(), func(w *v1.HistoryWeek) bool { return len(w.GetModules()) > 0 }) {
		t.Errorf("the history of no module = %v, %v; want its weeks with none", none, err)
	}
	if ends, _, _ := w.cachedHistory(t, l.adult); ends != nil {
		t.Errorf("a history of no module kept the ends %v", ends)
	}
}

// The goal's area comes with the moment it was set from which it stands in
// the goal: the same area set again, a new month, keeps its moment; another
// area set, and the first again, takes the moment it was set again. With no
// goal there is none, and a goal whose month is over the history ends first.
func TestTheHistoryGivesTheGoalWithItsMoment(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	l := w.learner(t)
	first := time.Now().Add(-time.Hour).Truncate(time.Second)
	since := func(want time.Time) {
		t.Helper()
		got, err := w.history(l, l.child, v1.Action_ACTION_ADULT, "UTC")
		if err != nil {
			t.Fatal(err)
		}
		items := got.GetGoalItems()
		if len(items) != 1 || items[0].GetItem().GetArea() != "numbers" || !items[0].GetSetAt().AsTime().Equal(want) {
			t.Errorf("the goal = %v, want numbers since %v", items, want)
		}
	}
	w.clock.set(first.Add(400 * time.Millisecond))
	if _, err := w.setGoal(l, l.child, area("numbers")); err != nil {
		t.Fatal(err)
	}
	w.clock.set(first.Add(time.Minute))
	if _, err := w.setGoal(l, l.child, area("numbers")); err != nil {
		t.Fatal(err)
	}
	since(first)
	w.clock.set(first.Add(2 * time.Minute))
	if _, err := w.setGoal(l, l.child, area("logic")); err != nil {
		t.Fatal(err)
	}
	w.clock.set(first.Add(3 * time.Minute))
	if _, err := w.setGoal(l, l.child, area("numbers")); err != nil {
		t.Fatal(err)
	}
	since(first.Add(3 * time.Minute))

	w.clock.set(first.AddDate(0, 1, 1))
	over, err := w.history(l, l.child, v1.Action_ACTION_ADULT, "UTC")
	if err != nil || len(over.GetGoalItems()) != 0 {
		t.Errorf("the goal past its month = %v, %v; want none", over.GetGoalItems(), err)
	}
	if p := w.profileIn(t, l, l.child); len(p.GetGoalEnds()) != 1 || p.GetGoalEnds()[0].GetReason() != v1.GoalEndReason_GOAL_END_REASON_MONTH_OVER {
		t.Errorf("the ends after the history = %v, want the month over", p.GetGoalEnds())
	}
}

// The history is of a learning action with can_learn or of an adult's with
// can_view, refused for the consent and the age as the map is, and a time zone
// that is none is invalid_argument.
func TestTheHistoryIsByTheRightsTheConsentAndTheZone(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	l := w.learner(t)
	_, err := w.history(l, l.child, v1.Action_ACTION_UNSPECIFIED, "UTC")
	refusedAs(t, err, connect.CodeInvalidArgument, v1.Cause_CAUSE_UNSPECIFIED)
	w.denyLearn.Store(true)
	if _, err := w.history(l, l.child, v1.Action_ACTION_ADULT, "UTC"); err != nil {
		t.Errorf("a viewer's history = %v", err)
	}
	_, err = w.history(l, l.child, v1.Action_ACTION_LEARNING, "UTC")
	refusedAs(t, err, connect.CodePermissionDenied, v1.Cause_CAUSE_UNSPECIFIED)
	w.denyLearn.Store(false)
	w.denyView.Store(true)
	_, err = w.history(l, l.child, v1.Action_ACTION_ADULT, "UTC")
	refusedAs(t, err, connect.CodePermissionDenied, v1.Cause_CAUSE_UNSPECIFIED)
	w.denyView.Store(false)

	unconsented := w.child(t, l, "under_13", false)
	teen := w.child(t, l, "from_consent_to_18", true)
	w.exec(t, `UPDATE profiles SET country = 'AT' WHERE id = $1`, teen)
	w.exec(t, `UPDATE consents SET applied = 13 WHERE profile_id = $1`, teen)
	_, err = w.history(l, unconsented, v1.Action_ACTION_LEARNING, "UTC")
	refusedAs(t, err, connect.CodeFailedPrecondition, v1.Cause_CAUSE_NO_CONSENT)
	_, err = w.history(l, teen, v1.Action_ACTION_LEARNING, "UTC")
	refusedAs(t, err, connect.CodeFailedPrecondition, v1.Cause_CAUSE_AGE_NEEDED)
	for _, profile := range []string{unconsented, teen} {
		if _, err := w.history(l, profile, v1.Action_ACTION_ADULT, "UTC"); err != nil {
			t.Errorf("the adult's history of a profile with no consent or its age to give = %v", err)
		}
	}
	for _, zone := range []string{"", "Local", "Mars/Olympus_Mons"} {
		_, err := w.history(l, l.child, v1.Action_ACTION_LEARNING, zone)
		refusedAs(t, err, connect.CodeInvalidArgument, v1.Cause_CAUSE_UNSPECIFIED)
	}
}

// A history on a database that fails is unavailable, at each step, the
// writing of its cache too.
func TestAHistoryOnADatabaseThatFailsIsUnavailable(t *testing.T) {
	t.Parallel()

	for _, failOn := range []string{"FROM connected_modules", "SELECT created_at FROM profiles", "goal_set_id IS NOT NULL",
		"FROM map_history", "FROM skill_states WHERE", "a.kind = 'module'", "INSERT INTO map_history"} {
		t.Run(failOn, func(t *testing.T) {
			t.Parallel()

			w := newWorld(t, func(p *pgxpool.Pool) rpc.DB { return &failing{Pool: p, failOn: failOn} })
			l := w.learner(t)
			w.exec(t, `UPDATE profiles SET created_at = now() - interval '60 days' WHERE id = $1`, l.child)
			_, err := w.history(l, l.child, v1.Action_ACTION_ADULT, "UTC")
			if connect.CodeOf(err) != connect.CodeUnavailable {
				t.Errorf("the history = %v, want unavailable", err)
			}
		})
	}
}
