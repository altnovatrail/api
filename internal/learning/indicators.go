package learning

import (
	"context"
	"time"

	learnermodel "github.com/altnovatrail/learner-model"
	"github.com/altnovatrail/module-kit/modulepackage"
	v1 "github.com/altnovatrail/spec/contracts/novatrail/api/v1"
	"github.com/altnovatrail/spec/types/formatv0"
	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/altnovatrail/api/internal/model"
	"github.com/altnovatrail/api/internal/store"
)

// practiceCap is the most an attempt counts of practice, so that a pause
// counts no more.
const practiceCap = 30 * time.Minute

// GetIndicators is the indicators of the portrait over the window of the 28
// days that end with the day of the request, by the time zone of the request
// — fewer, from the day the profile was created on, while it is younger —;
// over the 28 days before it, once the profile was created before the window;
// and over each week of the history of the cognitive map, the same weeks.
//
// The skills mastered and due for review are those of the map at the end of
// the period, of the window and of the current week the request, by the
// replays of the history: each week's as the history reads it, and the start
// of the window, the end of the 28 days before it, replayed from the log as
// the map's window start is. A skill mastered by its tasks alone is mastered
// and never due. The attempts are those of tasks of modules begun in the
// period, of any module, connected or not since: their days and their minutes,
// from the beginning to the last action, 30 at most each, the sum rounded
// down; and, of those that give evidence the learner model reads but
// for one closed "unchecked", those that had help — a wrong answer, which
// gives a rung of the hint ladder, or a technique or the leading question on
// request — and, of the others, those closed correct with no wrong answer.
// An attempt on a package withdrawn for a wrong key, or of a task stopped for
// one, gives the model nothing, nor does one whose evidence is owed on a package the image no longer holds,
// and neither is among them.
//
// The checks, the consent, the age and the time zone go as for the map. It
// reads in one read-only snapshot and keeps nothing of its own: the one thing
// it may write is the cache of the history's replays, as the history writes
// it, in a transaction of its own after it. The zone goes nowhere but to the
// count of the moments.
func (p *ProgressService) GetIndicators(ctx context.Context, req *v1.GetIndicatorsRequest) (*v1.GetIndicatorsResponse, error) {
	s, err := p.s.load(ctx)
	if err != nil {
		return nil, err
	}
	zone, err := timeZone(req.GetTimeZone())
	if err != nil {
		return nil, err
	}
	profileID := req.GetProfileId()
	category, err := s.viewer(ctx, req.GetAction(), profileID)
	if err != nil {
		return nil, err
	}
	var got portrait
	err = pgx.BeginTxFunc(ctx, s.db, snapshot, func(tx pgx.Tx) error {
		got, err = s.portraitOf(ctx, tx, profileID, category, s.clock(), zone)
		return err
	})
	if err != nil {
		return nil, refused(ctx, err)
	}
	if err := s.keepHistory(ctx, profileID, got.weeks.history); err != nil {
		return nil, err
	}
	return got.answer, nil
}

// portrait is the indicators of a profile as GetIndicators gives them, with
// what they were counted from: the window, the map week by week, the attempts
// of the practice of the window and the 28 days before it, and the map read at
// the window's start, once the profile is older than the window and has a
// module on the map.
type portrait struct {
	answer   *v1.GetIndicatorsResponse
	win      window
	weeks    mapWeeks
	practice []store.Practice
	then     *learnermodel.Readout
}

// portraitOf counts the indicators of the profile, of category, at now by
// zone, in tx, as GetIndicators gives them.
func (s *Service) portraitOf(ctx context.Context, tx pgx.Tx, profileID string, category formatv0.AgeCategory, now time.Time,
	zone *time.Location) (portrait, error) {
	answer := &v1.GetIndicatorsResponse{}
	created, err := store.ProfileCreated(ctx, tx, profileID)
	if err != nil {
		return portrait{}, err
	}
	win := windowOf(now, zone, created)
	var at []time.Time
	if win.older {
		at = append(at, win.start)
	}
	weeks, err := s.weeksOf(ctx, tx, profileID, category, now, zone, created, at...)
	if err != nil {
		return portrait{}, err
	}
	out := portrait{answer: answer, win: win, weeks: weeks}
	from := win.start
	if win.older {
		from = win.previous
	}
	if weeks.begins[0].Before(from) {
		from = weeks.begins[0]
	}
	if out.practice, err = store.PracticeOf(ctx, tx, profileID, from, win.end); err != nil {
		return portrait{}, err
	}
	answer.WindowDays = int32(win.days)
	answer.Current = s.practised(out.practice, win.start, win.end, zone)
	for i, begin := range weeks.begins {
		end := win.end
		if i+1 < len(weeks.begins) {
			end = weeks.begins[i+1]
		}
		answer.Weeks = append(answer.Weeks, s.practised(out.practice, begin, end, zone))
	}
	if win.older {
		answer.Previous = s.practised(out.practice, win.previous, win.start, zone)
	}
	if len(weeks.pkgs) == 0 {
		return out, nil
	}
	for i, read := range weeks.reads {
		end := now
		if i+1 < len(weeks.begins) {
			end = weeks.begins[i+1]
		}
		skillCounts(answer.Weeks[i], weeks.pkgs, read, end)
	}
	current := weeks.reads[len(weeks.reads)-1]
	skillCounts(answer.Current, weeks.pkgs, current, now)
	if longest, ok := longestDue(weeks.pkgs, current, now); ok {
		answer.LongestDuePracticedAt = timestamppb.New(time.Unix(longest, 0))
	}
	if win.older {
		then, err := s.readModel(weeks.history.At[0], win.start, weeks.ids,
			s.passedBefore(weeks.pkgs, category, weeks.closed, weeks.graphs, win.start))
		if err != nil {
			return portrait{}, err
		}
		skillCounts(answer.Previous, weeks.pkgs, then, win.start)
		out.then = &then
	}
	return out, nil
}

// keepHistory writes the cache of the history's replays that a read made, when
// it made one to keep, in a transaction of its own after the read, as the
// history writes it.
func (s *Service) keepHistory(ctx context.Context, profileID string, history model.History) error {
	if !history.Keeps() {
		return nil
	}
	return s.write(ctx, func(tx pgx.Tx, _ time.Time) error {
		return s.model.KeepHistory(ctx, tx, profileID, history)
	})
}

// practised is the counts of the attempts of practice begun from from to
// before to: the days they began on by zone, their minutes, and of those that
// count for the answers, those that had help and, of the others, those right
// at the first try.
func (s *Service) practised(practice []store.Practice, from, to time.Time, zone *time.Location) *v1.IndicatorCounts {
	out := &v1.IndicatorCounts{}
	type date struct {
		year  int
		month time.Month
		day   int
	}
	days := map[date]bool{}
	var spent time.Duration
	for _, p := range practice {
		if p.StartedAt.Before(from) || !p.StartedAt.Before(to) {
			continue
		}
		year, month, day := p.StartedAt.In(zone).Date()
		days[date{year, month, day}] = true
		spent += min(max(p.LastActionAt.Sub(p.StartedAt), 0), practiceCap)
		if !p.Answered || !s.model.Reads(p) {
			continue
		}
		out.AnsweredAttempts++
		switch {
		case p.Hinted:
			out.HintedAttempts++
		case p.FirstTry:
			out.FirstTryAttempts++
		}
	}
	out.PracticeDays = int32(len(days))
	out.PracticeMinutes = int32(spent / time.Minute)
	return out
}

// skillCounts sets in c the skills of the map of pkgs that read gives
// mastered, and those of them due for review at the moment at.
func skillCounts(c *v1.IndicatorCounts, pkgs []*modulepackage.Package, read learnermodel.Readout, at time.Time) {
	for _, sk := range mapSkills(pkgs, read) {
		if sk.Mastered {
			c.Mastered++
			if due(sk, at) {
				c.DueForReview++
			}
		}
	}
}

// longestDue is, of the skills of the map of pkgs that read gives due for
// review at the moment at, when the one practised longest ago was last
// practised, and whether any is due.
func longestDue(pkgs []*modulepackage.Package, read learnermodel.Readout, at time.Time) (int64, bool) {
	var longest int64
	found := false
	for _, sk := range mapSkills(pkgs, read) {
		if sk.Mastered && due(sk, at) && (!found || sk.LastPractice < longest) {
			longest, found = sk.LastPractice, true
		}
	}
	return longest, found
}

// due says whether a mastered skill is due for review at the moment at: its
// review date has come, or its review is due already.
func due(sk learnermodel.SkillReadout, at time.Time) bool {
	return sk.Review.Already || sk.Review.At <= at.Unix()
}

// mapSkills is what read gives of each skill of the graphs of pkgs whose
// assessability is a verdict and that has practice: a skill without assessment
// is never among them, and so never mastered.
func mapSkills(pkgs []*modulepackage.Package, read learnermodel.Readout) []learnermodel.SkillReadout {
	practised := map[string]learnermodel.SkillReadout{}
	for _, m := range read.Modules {
		for _, sk := range m.Skills {
			practised[sk.Skill] = sk
		}
	}
	var out []learnermodel.SkillReadout
	for _, pkg := range pkgs {
		for _, id := range verdictSkills(pkg.View) {
			if sk, ok := practised[model.SkillID(pkg.View.Manifest.ID, id)]; ok {
				out = append(out, sk)
			}
		}
	}
	return out
}
