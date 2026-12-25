package learning

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/altnovatrail/module-kit/modulepackage"
	"github.com/altnovatrail/module-kit/openview"
	v1 "github.com/altnovatrail/spec/contracts/novatrail/api/v1"
	"github.com/altnovatrail/spec/types/formatv0"
	"github.com/jackc/pgx/v5"

	"github.com/altnovatrail/api/internal/model"
	"github.com/altnovatrail/api/internal/packages"
	"github.com/altnovatrail/api/internal/rpc"
	"github.com/altnovatrail/api/internal/store"
)

// runEnds is each end reason of a lesson run of the schema in the contract's
// words.
var runEnds = map[string]v1.RunEndReason{
	store.RunPassed:      v1.RunEndReason_RUN_END_REASON_PASSED,
	store.RunUnchecked:   v1.RunEndReason_RUN_END_REASON_UNCHECKED,
	store.RunNotSuitable: v1.RunEndReason_RUN_END_REASON_NOT_SUITABLE,
	store.RunAbandoned:   v1.RunEndReason_RUN_END_REASON_ABANDONED,
}

// runEndedError is a lesson run ended, by its reason, with the engine's choice
// that the end gave when the request ended it.
type runEndedError struct {
	reason string
	choice *v1.EngineChoice
}

func (e *runEndedError) Error() string { return "learning: the lesson run has ended " + e.reason }

// runEnd is how a run ended, in the contract's words, with the engine's choice
// that the end gave: none when the run had ended before the request, and app
// then asks ChooseNext.
func runEnd(reason string, choice *v1.EngineChoice) *v1.RunEnd {
	return &v1.RunEnd{Reason: runEnds[reason], Choice: choice}
}

// lessonID is the full ID of a module's lesson.
func lessonID(module formatv0.ModuleID, lesson formatv0.LessonID) string {
	return string(module) + "/lesson/" + string(lesson)
}

func lessonOf(pkg *modulepackage.Package, full string) (formatv0.Lesson, bool) {
	local, ok := strings.CutPrefix(full, lessonID(pkg.View.Manifest.ID, ""))
	if !ok {
		return formatv0.Lesson{}, false
	}
	lesson, ok := pkg.View.Lessons[formatv0.LessonID(local)]
	return lesson, ok
}

// heldRun is an open lesson run as a request acts on it: its row, held, its
// package, and its lesson.
type heldRun struct {
	row    store.LessonRun
	pkg    *modulepackage.Package
	lesson formatv0.Lesson
}

// lessonSuits says whether the lesson of pkg suits a learner of category: by
// its own age categories, or by the module's audience when it names none, and
// each of its tasks by theirs.
func lessonSuits(pkg *modulepackage.Package, lesson formatv0.Lesson, category formatv0.AgeCategory) bool {
	categories := lesson.AgeCategories
	if len(categories) == 0 {
		categories = pkg.View.Manifest.Audience.AgeCategories
	}
	if !slices.Contains(categories, category) {
		return false
	}
	for _, seg := range lesson.Segments {
		if seg.Task == nil {
			continue
		}
		task, ok := pkg.View.Tasks[*seg.Task]
		if !ok || !packages.Suits(pkg, task, category) {
			return false
		}
	}
	return true
}

// runSegments is where a lesson run stands on its task segments, by their
// places from 1, in order: those that have ended, and those that have not and
// whose task is stopped, which the run goes past. They stay apart since a
// lesson opens after the last segment that has ended, and what comes before one
// stopped the learner may not have seen.
type runSegments struct {
	ended, stopped []int
}

// past says whether the run is past the task segment at place.
func (r runSegments) past(place int) bool {
	return slices.Contains(r.ended, place) || slices.Contains(r.stopped, place)
}

// refusal puts r in the data of a refusal.
func (r runSegments) refusal(to *v1.Refusal) {
	to.Data = &v1.Refusal_EndedSegments{EndedSegments: &v1.EndedSegments{Places: places(r.ended), StoppedPlaces: places(r.stopped)}}
}

// segmentsOf is the segments of the profile's run of the lesson of pkg.
func (s *Service) segmentsOf(ctx context.Context, tx pgx.Tx, profileID, runID string, pkg *modulepackage.Package, lesson formatv0.Lesson) (runSegments, error) {
	ended, err := store.EndedSegments(ctx, tx, profileID, runID)
	if err != nil {
		return runSegments{}, err
	}
	out := runSegments{ended: ended}
	for i, seg := range lesson.Segments {
		if seg.Task != nil && s.stopped(pkg, *seg.Task) && !slices.Contains(ended, i+1) {
			out.stopped = append(out.stopped, i+1)
		}
	}
	return out, nil
}

// closeStoppedOf closes the open attempt of the profile's run, held in tx, when
// its task is stopped, as the check of a request on the attempt would: the
// segment has then ended, and the run goes on.
func (s *Service) closeStoppedOf(ctx context.Context, tx pgx.Tx, profileID, runID string, pkg *modulepackage.Package, lesson formatv0.Lesson, now time.Time) error {
	if !slices.ContainsFunc(lesson.Segments, func(seg formatv0.Segment) bool { return seg.Task != nil && s.stopped(pkg, *seg.Task) }) {
		return nil
	}
	open, found, err := store.RunAttempt(ctx, tx, profileID, runID)
	if err != nil || !found {
		return err
	}
	row, err := store.HoldAttempt(ctx, tx, profileID, open.ID)
	if err != nil || row.CloseReason != nil || s.lapsed(row, now) != closeStopped {
		return err
	}
	return s.close(ctx, tx, profileID, row.ID, closeStopped, now)
}

// checkRun checks the profile's run row, held in tx, as every request on it
// does: one ended is a runEndedError; one on a package the index does not know,
// errPackageUnknown, with nothing written. A run whose package the image does
// not give ends "unchecked", one with no action for 30 days "abandoned", and,
// when full, one whose module is not connected or has no current version for
// the learner, or whose lesson or a task of it does not suit the learner on the
// run's package, "not suitable", with its open attempt; the end commits, and
// the request is refused "run ended" after it. An open attempt whose task is
// stopped is closed here, and ends no run. The checks passed, the request is an
// action on the run.
func (s *Service) checkRun(ctx context.Context, tx pgx.Tx, profileID string, row store.LessonRun, category formatv0.AgeCategory, ownKey string, now time.Time, full bool) (heldRun, error) {
	return s.checkRunGiving(ctx, tx, profileID, row, category, ownKey, now, full, true)
}

// checkRunGiving is checkRun, whose end found asks the engine what comes next
// only when give says the request gives the end to its learner: a run of another
// choice that OpenLesson ends gives none, since nobody would be given it.
func (s *Service) checkRunGiving(ctx context.Context, tx pgx.Tx, profileID string, row store.LessonRun, category formatv0.AgeCategory, ownKey string, now time.Time, full, give bool) (heldRun, error) {
	if row.EndReason != nil {
		return heldRun{}, &runEndedError{reason: *row.EndReason}
	}
	digest := formatv0.Digest(row.PackageDigest)
	switch s.set.Status(digest) {
	case packages.Unknown:
		return heldRun{}, errPackageUnknown
	case packages.NotGiven:
		return heldRun{}, s.endRun(ctx, tx, profileID, row.ID, store.RunUnchecked, category, ownKey, now, give)
	}
	if now.After(row.LastActionAt.Add(store.RunAbandonedAfter)) {
		return heldRun{}, s.endRun(ctx, tx, profileID, row.ID, store.RunAbandoned, category, ownKey, now, give)
	}
	pkg := s.set.Packages[digest]
	module := pkg.View.Manifest.ID
	lesson, ok := lessonOf(pkg, row.LessonID)
	if ok {
		if err := s.closeStoppedOf(ctx, tx, profileID, row.ID, pkg, lesson, now); err != nil {
			return heldRun{}, err
		}
	}
	if full && ok {
		connected, err := store.ModuleConnected(ctx, tx, profileID, string(module))
		if err != nil {
			return heldRun{}, err
		}
		// A module the deployment's list leaves out keeps its current version: its
		// open run goes on to its end on its package.
		_, current := s.set.CurrentFor(module, category)
		ok = connected && current && lessonSuits(pkg, lesson, category)
	}
	if !ok {
		return heldRun{}, s.endRun(ctx, tx, profileID, row.ID, store.RunNotSuitable, category, ownKey, now, give)
	}
	if err := store.TouchLessonRun(ctx, tx, profileID, row.ID, now); err != nil {
		return heldRun{}, err
	}
	return heldRun{row: row, pkg: pkg, lesson: lesson}, nil
}

// endRun ends the run with reason at now and refuses the request "run ended"
// after the end commits; when give says the request gives the end, with the
// engine's choice of what comes next for a learner of category, on the route of
// ownKey that the request names. Either way the evidence the profile owes is
// settled: "not suitable" closed the run's open attempt with it.
func (s *Service) endRun(ctx context.Context, tx pgx.Tx, profileID, runID, reason string, category formatv0.AgeCategory, ownKey string, now time.Time, give bool) error {
	if err := store.EndLessonRun(ctx, tx, profileID, runID, reason, now); err != nil {
		return err
	}
	if !give {
		if err := s.settle(ctx, tx, profileID, now); err != nil {
			return err
		}
		return rpc.Keep(refused(ctx, &runEndedError{reason: reason}))
	}
	choice, err := s.nextChoice(ctx, tx, profileID, category, ownKey, now, after{runID: &runID}, nil)
	if err != nil {
		return err
	}
	return rpc.Keep(refused(ctx, &runEndedError{reason: reason, choice: choice}))
}

// holdRun is the profile's lesson run by its ID, held in tx and checked.
func (s *Service) holdRun(ctx context.Context, tx pgx.Tx, profileID, runID string, category formatv0.AgeCategory, ownKey string, now time.Time, full bool) (heldRun, error) {
	if !store.CanonicalID(runID) {
		return heldRun{}, store.ErrNotFound
	}
	row, err := store.HoldLessonRun(ctx, tx, profileID, runID)
	if err != nil {
		return heldRun{}, err
	}
	return s.checkRun(ctx, tx, profileID, row, category, ownKey, now, full)
}

// OpenLesson opens the lesson of an engine's choice, or the one the learner
// chose by its full ID: the open run of the lesson, when the profile has one,
// or else a new run on the package of the module's current version, which the
// module connected, its current version for the learner with the lesson, and
// the lesson and each of its tasks suited to the learner allow; a lesson the
// learner chose opens a new run with a choice of its own (openChosen). A
// request names one of the two, or it is malformed. A choice opens one run:
// once it has ended, the choice gets "run ended". Two openings at once give the
// one run: the second reads the first's again. It carries no key and repeats by
// the state of the run. A segment that this code cannot begin for the learner —
// a task whose kinds of call the gate does not admit on the route, a sheet's,
// or one in a zone — is not checked here: its attempt is
// "not admitted", and the run stays open. The choice an end of its run gives
// goes by the route own_key_provider names.
func (l *LearningService) OpenLesson(ctx context.Context, req *v1.OpenLessonRequest) (*v1.OpenLessonResponse, error) {
	s, err := l.s.load(ctx)
	if err != nil {
		return nil, err
	}
	category, err := s.learner(ctx, req.GetProfileId())
	if err != nil {
		return nil, err
	}
	if err := ownKeyFits(ctx, category, req.GetOwnKeyProvider() != ""); err != nil {
		return nil, err
	}
	if ctx, err = textAsked(ctx, req.GetScreenLanguage(), "screen_language"); err != nil {
		return nil, err
	}
	profileID, choiceID := req.GetProfileId(), req.GetChoiceId()
	if (choiceID == "") == (req.GetLesson() == "") {
		return nil, rpc.Malformed("lesson")
	}
	var run *v1.LessonRun
	err = s.write(ctx, func(tx pgx.Tx, now time.Time) error {
		if req.GetLesson() != "" {
			h, err := s.openChosen(ctx, tx, profileID, category, req.GetOwnKeyProvider(), req.GetLesson(), now)
			if err != nil {
				return err
			}
			run, err = s.lessonRun(ctx, tx, profileID, h)
			return err
		}
		if !store.CanonicalID(choiceID) {
			return store.ErrNotFound
		}
		c, err := store.ChoiceOf(ctx, tx, profileID, choiceID)
		switch {
		case err != nil:
			return err
		case c.Kind != "lesson":
			return rpc.Malformed("choice_id")
		}
		h, err := s.openRun(ctx, tx, profileID, category, req.GetOwnKeyProvider(), c, choiceID, now)
		if err != nil {
			return err
		}
		run, err = s.lessonRun(ctx, tx, profileID, h)
		return err
	})
	if err != nil {
		return nil, err
	}
	return &v1.OpenLessonResponse{Run: run}, nil
}

// openRun is the run the choice c opens: its own, the profile's open run of its
// lesson, or a new one. A new one that another request began meanwhile is read
// again.
func (s *Service) openRun(ctx context.Context, tx pgx.Tx, profileID string, category formatv0.AgeCategory, ownKey string, c store.Choice, choiceID string, now time.Time) (heldRun, error) {
	lesson := lessonID(formatv0.ModuleID(c.ModuleID), formatv0.LessonID(c.LessonID))
	for range 2 {
		if row, found, err := store.RunOfChoice(ctx, tx, profileID, choiceID); err != nil || found {
			if err != nil {
				return heldRun{}, err
			}
			return s.checkRun(ctx, tx, profileID, row, category, ownKey, now, true)
		}
		row, found, err := store.OpenRunOf(ctx, tx, profileID, lesson)
		if err != nil {
			return heldRun{}, err
		}
		if found {
			h, err := s.checkRunGiving(ctx, tx, profileID, row, category, ownKey, now, true, false)
			if _, ended := rpc.Kept(err); !ended {
				return h, err
			}
			// The check ended another choice's run, which this choice never named: the
			// end stands in tx, and this choice begins a run of its own.
		}
		h, err := s.newRun(ctx, tx, profileID, category, c, choiceID, now)
		if err != store.ErrRunBegun {
			return h, err
		}
	}
	return heldRun{}, store.ErrRunBegun
}

// newRun begins the run of the choice c on the package of its module's current
// version for the learner, once the module is connected, that version has the
// lesson, and the lesson and each of its tasks suit the learner.
func (s *Service) newRun(ctx context.Context, tx pgx.Tx, profileID string, category formatv0.AgeCategory, c store.Choice, choiceID string, now time.Time) (heldRun, error) {
	pkg, err := s.packageOf(ctx, tx, profileID, category, begun{module: formatv0.ModuleID(c.ModuleID)})
	if err != nil {
		return heldRun{}, err
	}
	lesson, ok := pkg.View.Lessons[formatv0.LessonID(c.LessonID)]
	switch {
	case !ok:
		return heldRun{}, rpc.Refuse(ctx, connect.CodeFailedPrecondition, v1.Cause_CAUSE_NO_CURRENT_VERSION)
	case !lessonSuits(pkg, lesson, category):
		return heldRun{}, rpc.Refuse(ctx, connect.CodeFailedPrecondition, v1.Cause_CAUSE_NOT_SUITABLE)
	}
	m := pkg.View.Manifest
	id, err := store.BeginLessonRun(ctx, tx, profileID, store.NewRun{LessonID: lessonID(m.ID, lesson.ID),
		ModuleID: string(m.ID), ModuleVersion: string(m.Version), PackageDigest: string(pkg.Digest), ChoiceID: choiceID}, now)
	if err != nil {
		return heldRun{}, err
	}
	row := store.LessonRun{ID: id, LessonID: lessonID(m.ID, lesson.ID), ModuleID: string(m.ID),
		ModuleVersion: string(m.Version), PackageDigest: string(pkg.Digest), ChoiceID: choiceID, LastActionAt: now}
	return heldRun{row: row, pkg: pkg, lesson: lesson}, nil
}

// lessonRun is the open run h as app leads the lesson by it: its ID, the open
// view of the lesson whole, in the text language the request finds among the
// languages of the run's package, its package, the places of the task segments
// that have ended and of those whose task is stopped, and the open attempt of a
// segment of it.
func (s *Service) lessonRun(ctx context.Context, tx pgx.Tx, profileID string, h heldRun) (*v1.LessonRun, error) {
	spoken, err := spokenIn(ctx, h.pkg)
	if err != nil {
		return nil, err
	}
	view, err := openview.Lesson(spoken.View.Lessons[h.lesson.ID])
	if err != nil {
		return nil, err
	}
	data, err := json.Marshal(view)
	if err != nil {
		return nil, err
	}
	segments, err := s.segmentsOf(ctx, tx, profileID, h.row.ID, h.pkg, h.lesson)
	if err != nil {
		return nil, err
	}
	run := &v1.LessonRun{LessonRunId: h.row.ID, PackageDigest: h.row.PackageDigest,
		EndedSegments: places(segments.ended), StoppedSegments: places(segments.stopped),
		Lesson: &v1.OpenView{Json: data, ModuleFormatVersion: string(h.pkg.View.Manifest.ModuleFormatVersion),
			TextLanguage: string(spoken.Language)}}
	open, found, err := store.RunAttempt(ctx, tx, profileID, h.row.ID)
	if err != nil {
		return nil, err
	}
	if found {
		run.OpenAttempt = &v1.OpenAttemptRef{AttemptId: open.ID,
			Segment: &v1.SegmentPlace{LessonRunId: h.row.ID, Segment: int32(*open.Segment)}}
	}
	return run, nil
}

// places is the places of segments in the contract's words.
func places(ps []int) []int32 {
	out := make([]int32, len(ps))
	for i, p := range ps {
		out[i] = int32(p)
	}
	return out
}

// GetLessonRun is an open lesson run again, by its ID, after a restart or on
// another device, checked as OpenLesson checks it, and with the choice of an end
// on the route it names. It repeats by the state of the run.
func (l *LearningService) GetLessonRun(ctx context.Context, req *v1.GetLessonRunRequest) (*v1.GetLessonRunResponse, error) {
	s, err := l.s.load(ctx)
	if err != nil {
		return nil, err
	}
	category, err := s.learner(ctx, req.GetProfileId())
	if err != nil {
		return nil, err
	}
	if err := ownKeyFits(ctx, category, req.GetOwnKeyProvider() != ""); err != nil {
		return nil, err
	}
	if ctx, err = textAsked(ctx, req.GetScreenLanguage(), "screen_language"); err != nil {
		return nil, err
	}
	var run *v1.LessonRun
	err = s.write(ctx, func(tx pgx.Tx, now time.Time) error {
		h, err := s.holdRun(ctx, tx, req.GetProfileId(), req.GetLessonRunId(), category, req.GetOwnKeyProvider(), now, true)
		if err != nil {
			return err
		}
		run, err = s.lessonRun(ctx, tx, req.GetProfileId(), h)
		return err
	})
	if err != nil {
		return nil, err
	}
	return &v1.GetLessonRunResponse{Run: run}, nil
}

// CompleteLesson is "lesson done": it ends the run "passed" once every task
// segment of the lesson has ended or has its task stopped, and earlier refuses
// "segments not ended" with the places of those. A run that ended "passed" gets the same
// answer again, the engine's choice that the end gave with it; one that ended
// otherwise, "run ended". The choice goes by the route the request names. It is
// no check of the lesson: only of its package and its term. It repeats by the
// state of the run.
func (l *LearningService) CompleteLesson(ctx context.Context, req *v1.CompleteLessonRequest) (*v1.CompleteLessonResponse, error) {
	s, err := l.s.load(ctx)
	if err != nil {
		return nil, err
	}
	category, err := s.learner(ctx, req.GetProfileId())
	if err != nil {
		return nil, err
	}
	if err := ownKeyFits(ctx, category, req.GetOwnKeyProvider() != ""); err != nil {
		return nil, err
	}
	profileID, runID := req.GetProfileId(), req.GetLessonRunId()
	var choice *v1.EngineChoice
	err = s.write(ctx, func(tx pgx.Tx, now time.Time) error {
		if !store.CanonicalID(runID) {
			return store.ErrNotFound
		}
		row, err := store.HoldLessonRun(ctx, tx, profileID, runID)
		switch {
		case err != nil:
			return err
		case row.EndReason != nil && *row.EndReason == store.RunPassed:
			// A repeat: the choice the end gave.
			made, found, err := store.ChoiceAfterRun(ctx, tx, profileID, runID)
			choice = madeChoice(made, found)
			return err
		}
		h, err := s.checkRun(ctx, tx, profileID, row, category, req.GetOwnKeyProvider(), now, false)
		if err != nil {
			return err
		}
		segments, err := s.segmentsOf(ctx, tx, profileID, h.row.ID, h.pkg, h.lesson)
		if err != nil {
			return err
		}
		if _, left := nextTask(h.lesson, segments); left {
			return rpc.Refuse(ctx, connect.CodeFailedPrecondition, v1.Cause_CAUSE_SEGMENTS_NOT_ENDED, segments.refusal)
		}
		if err := store.EndLessonRun(ctx, tx, profileID, h.row.ID, store.RunPassed, now); err != nil {
			return err
		}
		choice, err = s.nextChoice(ctx, tx, profileID, category, req.GetOwnKeyProvider(), now, after{runID: &runID}, nil)
		return err
	})
	if err != nil {
		return nil, err
	}
	return &v1.CompleteLessonResponse{End: runEnd(store.RunPassed, choice)}, nil
}

// segmentBegun checks the beginning of an attempt on the task segment at place
// of the profile's run: the run held and checked whole, the place a task
// segment of its lesson, the run past every task segment before it, and not past
// it (runSegments). The open attempt of the segment, when it has one, is what
// the beginning gives.
func (s *Service) segmentBegun(ctx context.Context, tx pgx.Tx, profileID, runID string, place int, category formatv0.AgeCategory, ownKey string, now time.Time) (begun, error) {
	h, err := s.holdRun(ctx, tx, profileID, runID, category, ownKey, now, true)
	if err != nil {
		return begun{}, err
	}
	if place > len(h.lesson.Segments) || h.lesson.Segments[place-1].Task == nil {
		return begun{}, rpc.Malformed("segment")
	}
	segments, err := s.segmentsOf(ctx, tx, profileID, h.row.ID, h.pkg, h.lesson)
	if err != nil {
		return begun{}, err
	}
	for i, seg := range h.lesson.Segments[:place] {
		before := i+1 < place
		if seg.Task != nil && segments.past(i+1) != before {
			return begun{}, rpc.Refuse(ctx, connect.CodeFailedPrecondition, v1.Cause_CAUSE_SEGMENT_UNAVAILABLE, segments.refusal)
		}
	}
	b := begun{module: h.pkg.View.Manifest.ID, task: *h.lesson.Segments[place-1].Task, run: &h, segment: place}
	open, found, err := store.RunAttempt(ctx, tx, profileID, h.row.ID)
	if err != nil {
		return begun{}, err
	}
	if found && *open.Segment == place {
		b.openAttempt = open.ID
	}
	return b, nil
}

// nextOf is what comes next in a lesson once the attempt row is closed by a
// correct answer, by the solution shown or with its answers used up: the place of the segment after its
// own, of any kind but one whose task is stopped, or that no segment is left
// after it; none outside a lesson, where nextAfter gives the engine's choice.
func (s *Service) nextOf(ctx context.Context, db store.Querier, profileID string, row store.Attempt) (*v1.Next, error) {
	if row.LessonRunID == nil {
		return nil, nil
	}
	full, err := store.RunLesson(ctx, db, profileID, *row.LessonRunID)
	if err != nil {
		return nil, err
	}
	pkg, ok := s.set.Packages[formatv0.Digest(row.PackageDigest)]
	if !ok {
		// A repeat of an answer on a package the image does not give: the run ends
		// "unchecked" at its next request, and no segment comes next.
		return nil, nil
	}
	lesson, ok := lessonOf(pkg, full)
	if !ok {
		return nil, nil
	}
	for i, seg := range lesson.Segments[min(*row.Segment, len(lesson.Segments)):] {
		if seg.Task == nil || !s.stopped(pkg, *seg.Task) {
			return &v1.Next{Next: &v1.Next_Segment{Segment: int32(*row.Segment + i + 1)}}, nil
		}
	}
	return &v1.Next{Next: &v1.Next_SegmentsEnded{SegmentsEnded: true}}, nil
}

// nextAfter is what comes next once the attempt row is closed by a correct
// answer, by the solution shown or with its answers used up, for a learner of category at now: in a
// lesson as nextOf gives it; outside a lesson, the engine's choice, which the
// close gave on the route of ownKey. A repeat gives the choice the close gave —
// nothing to give, when it gave none — and asks the engine nothing. settled is
// as choose takes it: in a lesson, the end of the goal for the tutor is checked
// here once it wrote evidence, as choose checks it.
func (s *Service) nextAfter(ctx context.Context, tx pgx.Tx, profileID string, row store.Attempt, category formatv0.AgeCategory, ownKey string, now time.Time, repeat bool, settled *model.Settled) (*v1.Next, error) {
	if row.LessonRunID != nil {
		if settled != nil && settled.Written > 0 {
			if err := s.endGoal(ctx, tx, profileID, settled, now); err != nil {
				return nil, err
			}
		}
		return s.nextOf(ctx, tx, profileID, row)
	}
	var choice *v1.EngineChoice
	if repeat {
		made, found, err := store.ChoiceAfterAttempt(ctx, tx, profileID, row.ID)
		if err != nil {
			return nil, err
		}
		// A close that gave no choice gives none again, as its first answer did.
		if choice = madeChoice(made, found); choice == nil {
			return nil, nil
		}
	} else {
		var err error
		if choice, err = s.nextChoice(ctx, tx, profileID, category, ownKey, now, after{attemptID: &row.ID}, settled); err != nil || choice == nil {
			return nil, err
		}
	}
	return &v1.Next{Next: &v1.Next_Choice{Choice: choice}}, nil
}
