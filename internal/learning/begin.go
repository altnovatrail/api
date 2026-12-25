package learning

import (
	"context"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/altnovatrail/module-kit/module"
	"github.com/altnovatrail/module-kit/modulepackage"
	v1 "github.com/altnovatrail/spec/contracts/novatrail/api/v1"
	"github.com/altnovatrail/spec/contracts/novatrail/api/v1/apiv1connect"
	"github.com/altnovatrail/spec/types/formatv0"
	"github.com/altnovatrail/tutor"
	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/altnovatrail/api/internal/packages"
	"github.com/altnovatrail/api/internal/quota"
	"github.com/altnovatrail/api/internal/rpc"
	"github.com/altnovatrail/api/internal/store"
)

// begun is the task a beginning names: its module and its local ID, and the
// engine's choice, the earlier attempt or the lesson run's segment it begins by —
// the run held, on whose package the attempt goes, and the open attempt of the
// segment, when it has one.
type begun struct {
	module      formatv0.ModuleID
	task        formatv0.TaskID
	choiceID    *string
	previousID  *string
	run         *heldRun
	segment     int
	openAttempt string
}

// BeginAttempt begins an attempt, under its idempotency key: by an engine's
// choice of a task, or the same task again outside a lesson, each on the
// current version of its module. It closes the profile's open attempt in the
// same transaction: "left", or as the check of a request would have closed it.
// The module must be connected and have a current version for the learner that
// holds the task, the task must not be stopped, and it must suit the age
// category of the profile. A task of handwriting begins when tutor reads its form — one answer slot bound anywhere — and it has answer options, which a
// tap answers with no AI, or the gate of admission chooses models for its kind of
// call, by platform AI or the own key named. A task
// segment of a lesson run begins on the run's package, once the run is checked
// whole and every task segment before it has ended, and it has not; its open
// attempt is given as it is, and waits, if the quota ran out on it. On platform
// AI a task that AI alone checks begins only with room for a typical task left of the
// family day, of handwriting, and while the limit of its provider leaves
// platform AI open: else "quota", with when the next day begins, or "platform
// limit"; one with answer options begins all the same, answered by a tap. A refusal of the admission, the quota or the limit leaves the run
// open. The answer, the attempt with the open view of its task in the text
// language that the request's screen finds, is what the key's record holds: it
// names nothing the learner sent.
func (l *LearningService) BeginAttempt(ctx context.Context, req *v1.BeginAttemptRequest) (*v1.BeginAttemptResponse, error) {
	s, err := l.s.load(ctx)
	if err != nil {
		return nil, err
	}
	category, err := s.learner(ctx, req.GetProfileId())
	if err != nil {
		return nil, err
	}
	if req.GetStart() == nil {
		return nil, rpc.Malformed("start")
	}
	if ctx, err = textAsked(ctx, req.GetScreenLanguage(), "screen_language"); err != nil {
		return nil, err
	}
	if err := ownKeyFits(ctx, category, req.GetOwnKeyProvider() != ""); err != nil {
		return nil, err
	}
	profileID := req.GetProfileId()
	answer, err := rpc.Once(ctx, s.db, rpc.Key{Method: apiv1connect.LearningServiceBeginAttemptProcedure}, req,
		func(tx pgx.Tx, _ string) (*v1.BeginAttemptResponse, store.KeyTarget, error) {
			now := s.clock()
			b, err := s.started(ctx, tx, req, category, now)
			if err != nil {
				return nil, store.KeyTarget{}, err
			}
			start, err := s.begin(ctx, tx, profileID, category, req.GetOwnKeyProvider(), b, now)
			if err != nil {
				return nil, store.KeyTarget{}, err
			}
			return &v1.BeginAttemptResponse{Attempt: start},
				store.KeyTarget{ProfileID: profileID, AttemptID: start.GetAttemptId()}, nil
		})
	if err != nil {
		return nil, refused(ctx, err)
	}
	return answer, nil
}

func (s *Service) started(ctx context.Context, tx pgx.Tx, req *v1.BeginAttemptRequest, category formatv0.AgeCategory, now time.Time) (begun, error) {
	profileID := req.GetProfileId()
	switch start := req.GetStart().(type) {
	case *v1.BeginAttemptRequest_ChoiceId:
		id := start.ChoiceId
		if !store.CanonicalID(id) {
			return begun{}, store.ErrNotFound
		}
		c, err := store.ChoiceOf(ctx, tx, profileID, id)
		if err != nil {
			return begun{}, err
		}
		if c.Kind != "task" {
			return begun{}, rpc.Malformed("choice_id")
		}
		// A choice begins one attempt: once it has, app reads the open attempt.
		if done, err := store.ChoiceBegun(ctx, tx, profileID, id); err != nil || done {
			return begun{}, firstOf(err, store.ErrChoiceBegun)
		}
		return begun{module: formatv0.ModuleID(c.ModuleID), task: formatv0.TaskID(c.TaskID), choiceID: &id}, nil
	case *v1.BeginAttemptRequest_PreviousAttemptId:
		id := start.PreviousAttemptId
		if !store.CanonicalID(id) {
			return begun{}, store.ErrNotFound
		}
		// An earlier attempt of a segment too: the new one goes outside the lesson.
		earlier, err := store.HoldAttempt(ctx, tx, profileID, id)
		switch {
		case err != nil:
			return begun{}, err
		case earlier.Paper:
			return begun{}, store.ErrPaper
		}
		return begun{module: formatv0.ModuleID(earlier.ModuleID), task: formatv0.TaskID(earlier.TaskID), previousID: &id}, nil
	default:
		segment := req.GetSegment()
		if segment.GetSegment() < 1 {
			return begun{}, rpc.Malformed("segment")
		}
		return s.segmentBegun(ctx, tx, profileID, segment.GetLessonRunId(), int(segment.GetSegment()), category, req.GetOwnKeyProvider(), now)
	}
}

func firstOf(err, refusal error) error {
	if err != nil {
		return err
	}
	return refusal
}

// begin begins the attempt of b for a learner of category, by the own key of
// ownKey when it names a provider, at now: the checks of the module, the task,
// its admission and the quota come first, so that a refusal leaves the
// profile's open attempt as it is; then the open attempt is closed.
func (s *Service) begin(ctx context.Context, tx pgx.Tx, profileID string, category formatv0.AgeCategory, ownKey string, b begun, now time.Time) (*v1.AttemptStart, error) {
	if b.openAttempt != "" {
		// The segment's open attempt goes on as it is; one that lapsed is closed by
		// its check, and a new attempt begins.
		h, err := s.hold(ctx, tx, profileID, b.openAttempt, now)
		if _, lapsed := rpc.Kept(err); !lapsed {
			if err != nil {
				return nil, err
			}
			return s.startOf(ctx, tx, profileID, category, ownKey, h, now)
		}
	}
	pkg, err := s.packageOf(ctx, tx, profileID, category, b)
	if err != nil {
		return nil, err
	}
	task, ok := pkg.View.Tasks[b.task]
	switch {
	case !ok || s.stopped(pkg, task.ID):
		return nil, rpc.Refuse(ctx, connect.CodeFailedPrecondition, v1.Cause_CAUSE_NO_CURRENT_VERSION)
	case !packages.Suits(pkg, task, category):
		return nil, rpc.Refuse(ctx, connect.CodeFailedPrecondition, v1.Cause_CAUSE_NOT_SUITABLE)
	case !s.begins(pkg, task, category, ownKey, true):
		return nil, rpc.Refuse(ctx, connect.CodeFailedPrecondition, v1.Cause_CAUSE_NOT_ADMITTED)
	}
	readable := byTap(task)
	if !readable {
		// A new task that platform AI alone checks begins only with room for a typical
		// task today, and only while the provider's limit leaves it open.
		admitted, closed, err := s.aiClosed(ctx, tx, profileID, category, ownKey, now)
		if err != nil {
			return nil, err
		}
		if closed != nil && !s.tapped(pkg, task) {
			return nil, closedRefusal(ctx, closed)
		}
		readable = admitted && closed == nil
	}
	if err := s.leave(ctx, tx, profileID, now); err != nil {
		return nil, err
	}
	seed := newSeed()
	got, picked, err := instance(pkg.View, task, seed)
	if err != nil {
		return nil, err
	}
	h := held{pkg: pkg, task: got, row: store.Attempt{TaskID: string(task.ID), Instance: picked}}
	if h, err = h.speaking(ctx); err != nil {
		return nil, err
	}
	view, err := openTask(pkg, h.spoken.Language, h.in)
	if err != nil {
		return nil, err
	}
	m := pkg.View.Manifest
	a := store.NewAttempt{
		PackageDigest: string(pkg.Digest), ModuleID: string(m.ID), ModuleVersion: string(m.Version),
		FormatVersion: string(m.ModuleFormatVersion), ModuleKit: s.moduleKit, TaskID: string(task.ID),
		Seed: seed, WidgetSeed: widgetSeedOf(got), Instance: picked, ChoiceID: b.choiceID, PreviousID: b.previousID,
	}
	start := &v1.AttemptStart{Task: view, PackageDigest: string(pkg.Digest), AnswerOptions: h.saidAll(answerOptions(got, seed)),
		SkillIds: skillIDs(got), WidgetSeed: decimal(a.WidgetSeed)}
	if start.WordsNotAdmitted, err = s.wordless(ctx, tx, profileID, category, ownKey, now); err != nil {
		return nil, err
	}
	if start.ByTap, err = tapAlone(ctx, tx, profileID, got, func() (bool, error) { return readable, nil }); err != nil {
		return nil, err
	}
	if b.run != nil {
		a.LessonRunID, a.Segment = &b.run.row.ID, &b.segment
		start.Segment = &v1.SegmentPlace{LessonRunId: b.run.row.ID, Segment: int32(b.segment)}
	}
	if start.AttemptId, err = store.BeginAttempt(ctx, tx, profileID, a, now); err != nil {
		return nil, err
	}
	return start, nil
}

// packageOf is the package the attempt of b goes on: the run's, whose check
// held the module and the lesson's tasks already, or the current version of its
// connected module for the learner, which the deployment's list names.
func (s *Service) packageOf(ctx context.Context, tx pgx.Tx, profileID string, category formatv0.AgeCategory, b begun) (*modulepackage.Package, error) {
	if b.run != nil {
		return b.run.pkg, nil
	}
	connected, err := store.ModuleConnected(ctx, tx, profileID, string(b.module))
	switch {
	case err != nil:
		return nil, err
	case !connected:
		return nil, store.ErrNotFound
	}
	pkg, ok := s.set.OfferedFor(b.module, category)
	if !ok {
		return nil, rpc.Refuse(ctx, connect.CodeFailedPrecondition, v1.Cause_CAUSE_NO_CURRENT_VERSION)
	}
	return pkg, nil
}

// leave closes the profile's open attempt, when it has one, for the attempt
// that begins: "left", unless it lapsed already and is closed as the check of a
// request would close it.
func (s *Service) leave(ctx context.Context, tx pgx.Tx, profileID string, now time.Time) error {
	if err := store.HoldAttemptRun(ctx, tx, profileID, ""); err != nil {
		return err
	}
	open, found, err := store.HoldOpenAttempt(ctx, tx, profileID)
	if err != nil || !found {
		return err
	}
	reason := s.lapsed(open, now)
	if reason == "" {
		reason = closeLeft
	}
	return s.close(ctx, tx, profileID, open.ID, reason, now)
}

// GetOpenAttempt is the open attempt, by which the learner goes on with it on
// another device too: its beginning, the verdicts of its last submission, how
// many wrong answers it has, the current rung with the words the attempt keeps
// for it or its fallback text, and whether "explain differently" was asked for
// on it, and the techniques given on request, with the leading question given
// on request, the last answer when it is on it, and when its work was kept last
// on the server, if one is. Whether a tap alone answers
// it goes by the AI open now on the route the request names, by
// own_key_provider. It reads, and so it is no action on the attempt:
// its last action stays. Its texts are in the text language that the request's
// screen finds; the words the attempt keeps stay as they were written.
func (l *LearningService) GetOpenAttempt(ctx context.Context, req *v1.GetOpenAttemptRequest) (*v1.GetOpenAttemptResponse, error) {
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
	ctx, err = textAsked(ctx, req.GetScreenLanguage(), "screen_language")
	if err != nil {
		return nil, err
	}
	var open *v1.OpenAttempt
	err = s.act(ctx, req.GetProfileId(), req.GetAttemptId(), func(tx pgx.Tx, h held, now time.Time) error {
		start, err := s.startOf(ctx, tx, req.GetProfileId(), category, req.GetOwnKeyProvider(), h, now)
		if err != nil {
			return err
		}
		open = &v1.OpenAttempt{Start: start, WrongAnswers: int32(h.row.WrongAnswers)}
		answer, found, err := store.LastSubmission(ctx, tx, req.GetProfileId(), h.row.ID)
		if err != nil {
			return err
		}
		if found {
			last := &v1.SubmitWorkResponse{}
			if err := proto.Unmarshal(answer, last); err != nil {
				return err
			}
			open.Items = h.itemsSaid(last.GetItems())
		}
		if h.row.RequestedTechniques {
			open.RequestedTechniqueIds = techniques(h.task)
		}
		if h.row.LeadingQuestion {
			open.RequestedLeadingQuestion = leadingQuestion(h.in)
		}
		if open.LastAnswer, err = lastAnswerOf(ctx, tx, req.GetProfileId(), h); err != nil {
			return err
		}
		if h.row.WrongAnswers > 0 {
			if open.Rung, open.ExplainedDifferently, err = rungHint(ctx, tx, req.GetProfileId(), h); err != nil {
				return err
			}
		}
		stored, err := store.WorkStoredAt(ctx, tx, req.GetProfileId(), h.row.ID)
		if err == nil && !stored.IsZero() {
			open.WorkStoredAt = timestamppb.New(stored)
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	return &v1.GetOpenAttemptResponse{Attempt: open}, nil
}

// startOf is the attempt h of the profile as it began, in the text language of
// h, and how a learner of category answers it at now, on the route of ownKey.
func (s *Service) startOf(ctx context.Context, tx pgx.Tx, profileID string, category formatv0.AgeCategory, ownKey string, h held, now time.Time) (*v1.AttemptStart, error) {
	view, err := openTask(h.pkg, h.spoken.Language, h.in)
	if err != nil {
		return nil, err
	}
	start := &v1.AttemptStart{AttemptId: h.row.ID, Task: view, PackageDigest: h.row.PackageDigest,
		AnswerOptions: h.saidAll(answerOptions(h.task, h.row.Seed)), SkillIds: skillIDs(h.task), WidgetSeed: decimal(h.row.WidgetSeed)}
	if start.WordsNotAdmitted, err = s.wordless(ctx, tx, profileID, category, ownKey, now); err != nil {
		return nil, err
	}
	start.ByTap, err = tapAlone(ctx, tx, profileID, h.task, func() (bool, error) {
		return s.sheetReadable(ctx, tx, profileID, category, ownKey, now)
	})
	if err != nil {
		return nil, err
	}
	if h.row.LessonRunID != nil {
		start.Segment = &v1.SegmentPlace{LessonRunId: *h.row.LessonRunID, Segment: int32(*h.row.Segment)}
	}
	return start, nil
}

// wordless says whether no model may word a hint for a learner of category on
// the route of ownKey at now: none is admitted, or the account's tariff has no
// caps on platform AI, which no next day opens. A family day spent and the
// provider's limit, which open again, do not make it so.
func (s *Service) wordless(ctx context.Context, tx pgx.Tx, profileID string, category formatv0.AgeCategory, ownKey string, now time.Time) (bool, error) {
	if !s.teller.Words(false, category, ownKey) {
		return true, nil
	}
	if ownKey != "" {
		return false, nil
	}
	closed, err := s.closedTo(ctx, tx, profileID, 0, now)
	return closed.GetCause() == v1.Cause_CAUSE_NOT_ADMITTED, err
}

// skillIDs is the local IDs of the task's primary skills, by which app goes on
// with the open attempt of a module only for the skill the learner chose.
func skillIDs(task formatv0.Task) []string {
	var ids []string
	for _, id := range module.PrimarySkills(task) {
		ids = append(ids, string(id))
	}
	return ids
}

// admitted says whether this code begins an attempt of the task for a learner
// of category, by the own key of ownKey when it names a provider: the same rule
// for a beginning and for the pool the engine chooses from. One AI would read
// in a zone is not, as tutor does not read it; nor is one of handwriting that a
// tap does not answer and whose reading of a sheet the table, the facts, the
// stage and the platform's keys of the deployment do not admit models for.
func (s *Service) admitted(pkg *modulepackage.Package, task formatv0.Task, category formatv0.AgeCategory, ownKey string) bool {
	return s.tapped(pkg, task) || sheetRead(task) && s.readsAdmitted(category, ownKey)
}

// sheetReadable says whether AI can read the sheet of an attempt of the profile,
// of category, at now, on the route of ownKey: admitted, and on platform AI open,
// with room for the reading in what is left of the family day.
func (s *Service) sheetReadable(ctx context.Context, tx pgx.Tx, profileID string, category formatv0.AgeCategory, ownKey string, now time.Time) (bool, error) {
	if !s.readsAdmitted(category, ownKey) {
		return false, nil
	}
	if ownKey != "" {
		return true, nil
	}
	route := routeOf(nil, category, nil)
	closed, err := s.closedTo(ctx, tx, profileID, quota.Reserve(tutor.CallSheet, s.price(tutor.CallSheet, route)), now)
	return closed == nil && err == nil, err
}

// readsAdmitted says whether AI that reads the work is admitted for a learner
// of category on the route of ownKey — a sheet's call: what narrows the pool to
// the tasks a tap answers when it is not.
func (s *Service) readsAdmitted(category formatv0.AgeCategory, ownKey string) bool {
	return s.admits.Reads(tutor.CallSheet, category, ownKey)
}
