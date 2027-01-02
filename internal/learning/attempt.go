package learning

import (
	"bytes"
	"context"
	"errors"
	"image/png"
	"slices"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/altnovatrail/module-kit/observation"
	"github.com/altnovatrail/module-kit/openview"
	v1 "github.com/altnovatrail/spec/contracts/novatrail/api/v1"
	"github.com/altnovatrail/spec/contracts/novatrail/api/v1/apiv1connect"
	observationv1 "github.com/altnovatrail/spec/contracts/novatrail/observation/v1"
	"github.com/altnovatrail/spec/types/admissionv0"
	"github.com/altnovatrail/spec/types/formatv0"
	"github.com/altnovatrail/tutor"
	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/altnovatrail/api/internal/debug"
	"github.com/altnovatrail/api/internal/legal"
	"github.com/altnovatrail/api/internal/quota"
	"github.com/altnovatrail/api/internal/rpc"
	"github.com/altnovatrail/api/internal/store"
)

// finishReserve is the part of a request's time kept, after its call of AI,
// for the transaction that writes what came of it: the reading ends that much
// before the request's deadline.
const finishReserve = 3 * time.Second

// SubmitWork checks a submission of a task with a verdict, under its
// idempotency key: the verdict of every item and answer slot, by module-kit, on
// the options tapped and on what tutor's readers — the pair, or one reader —
// read of the crop of a handwriting sheet. A submission with an answer slot "not_yet" is a wrong answer;
// "unreadable" and "unchecked" are none. One whose every item is correct closes
// the attempt "correct", and its answer holds the task solved, its keys and its
// solution. A call of AI that gives no reading is no refusal: the slots AI
// reads get "unchecked", and the answer names the outcome. The submission is
// recorded with its answer and, when AI read, the observation of what it read;
// the key's record names it, and the crop lives in the request's memory alone.
//
// An option of the attempt's answer options tapped on the one answer slot of a
// task not bound choice is judged by the key as the value of that slot, with no
// work and no AI, and recorded as any submission, with no observation.
//
// On a task with answer options the first wrong option tapped — on the slot
// bound choice of a task whose options are its own too — gives the last answer:
// the answer names the options left, in a new order, and the one taken out,
// and on it a tap takes only one of those left. A wrong last answer, by a tap
// or a Check, closes the attempt with its answers used up, and so does the
// first wrong option when it would leave a single one: the answer says so, with
// no key, and holds what comes next, as one that solves the task does.
//
// A task tapped alone, or an option tapped, is checked in one transaction
// (rpc.Once). One that AI reads runs in three parts (across): the checks of the
// attempt and the work, and the key's record going, in one transaction; the
// reading, in none; and the attempt held again with the verdict and the record
// done, in a second.
// An attempt closed meanwhile — by another device that began another — or whose
// task was stopped meanwhile is "closed", with no verdict, and nothing else is
// written. An answer that closes the attempt says what comes next in a lesson:
// the next segment, or that none is left; outside a lesson, the engine's choice,
// on the route of the own key's provider, or of own_key_provider when the
// submission sends neither work nor own key — beside either it is malformed —,
// or else platform AI.
func (a *AttemptService) SubmitWork(ctx context.Context, req *v1.SubmitWorkRequest) (*v1.SubmitWorkResponse, error) {
	s, err := a.s.load(ctx)
	if err != nil {
		return nil, err
	}
	category, err := s.learner(ctx, req.GetProfileId())
	if err != nil {
		return nil, err
	}
	if ctx, err = askedLanguage(ctx, req.GetWordsLanguage()); err != nil {
		return nil, err
	}
	if ctx, err = textAsked(ctx, req.GetTextLanguage(), "text_language"); err != nil {
		return nil, err
	}
	if err := ownKeySent(ctx, category, req.GetOwnKey()); err != nil {
		return nil, err
	}
	if err := ownKeyFits(ctx, category, req.GetOwnKeyProvider() != ""); err != nil {
		return nil, err
	}
	if req.GetOwnKeyProvider() != "" && (req.GetWork() != nil || req.GetOwnKey() != nil) {
		// There the route is that of own_key, or platform AI's without one.
		return nil, rpc.Malformed("own_key_provider")
	}
	// The route of the engine's choice in next: the provider of the own key, or
	// the one named without the key by a submission AI does not read.
	ownKey := req.GetOwnKey().GetProvider()
	if ownKey == "" {
		ownKey = req.GetOwnKeyProvider()
	}
	profileID := req.GetProfileId()
	key := rpc.Key{
		Method:   apiv1connect.AttemptServiceSubmitWorkProcedure,
		GoingFor: s.paperGoingFor,
		Repeat: func(ctx context.Context, tx pgx.Tx, record store.KeyRecord) (proto.Message, error) {
			written, err := store.SubmissionAnswer(ctx, tx, profileID, record.SubmissionID)
			if err != nil {
				return nil, err
			}
			answer := &v1.SubmitWorkResponse{}
			if err := proto.Unmarshal(written, answer); err != nil {
				return nil, err
			}
			row, err := store.HoldAttempt(ctx, tx, profileID, req.GetAttemptId())
			if err != nil {
				return nil, err
			}
			// The answer is kept in the base: the repeat gets it in its text language.
			if answer, err = s.answerAgain(ctx, row, answer); err != nil {
				return nil, err
			}
			// An answer kept before its close reason was kept names the close by its solved task.
			if answer.GetSolved() == nil && answer.GetClosed() == v1.CloseReason_CLOSE_REASON_UNSPECIFIED {
				return answer, nil
			}
			// The answer is kept without what comes next, which the attempt gives again.
			answer.Next, err = s.nextAfter(ctx, tx, profileID, row, category, ownKey, s.clock(), true, nil)
			return answer, err
		},
	}
	// An attempt this cannot tell of — none, or on a package the index does not
	// know — goes the way of a task tapped, whose checks refuse it.
	task, paper, known := s.attemptOf(ctx, profileID, req.GetAttemptId())
	// A task from paper begins its action of the Check itself.
	var act *debug.Action
	if !paper {
		act = s.debugged(ctx, v1.DebugActionKind_DEBUG_ACTION_KIND_CHECK, req.GetAttemptId())
		defer act.End()
	}
	prepare := func(tx pgx.Tx) (held, sending, error) {
		h, err := s.hold(ctx, tx, profileID, req.GetAttemptId(), s.clock())
		if err != nil {
			return held{}, sending{}, err
		}
		last, err := lastAnswerOf(ctx, tx, profileID, h)
		if err != nil {
			return held{}, sending{}, err
		}
		out, err := s.sent(ctx, h, req, category, act, last)
		return h, out, err
	}
	var answer *v1.SubmitWorkResponse
	if paper {
		answer, err = s.submitPaper(ctx, req, category, key)
	} else if known && !byTap(task) && req.GetWork() != nil {
		// AI reads only work sent: an option of the answer options tapped, or a
		// submission refused for the work it lacks, is the transaction's alone.
		answer, err = across(ctx, s, key, req, phases[sending, *v1.SubmitWorkResponse]{
			Prepare: func(tx pgx.Tx, _ string) (sending, store.KeyTarget, error) {
				h, out, err := prepare(tx)
				if err == nil && out.ai {
					// The reading takes its reserve here, beside the record going, and settles
					// it after the call.
					if out.day, err = s.familyDay(ctx, tx, out.route, req.ClockOffsetMinutes); err == nil {
						out.reserve, err = s.reserveFor(ctx, tx, profileID, out.route, tutor.CallSheet, out.day)
					}
				}
				return out, store.KeyTarget{ProfileID: profileID, AttemptID: h.row.ID}, err
			},
			Call: func(ctx context.Context, out sending) sending { return s.read(ctx, out, req.GetOwnKey().GetKey()) },
			Finish: func(s *Service, tx pgx.Tx, out sending) (*v1.SubmitWorkResponse, store.KeyTarget, error) {
				// Held again: another device may have closed it while AI read.
				h, err := s.hold(ctx, tx, profileID, out.attemptID, s.clock())
				if err != nil {
					return nil, store.KeyTarget{}, err
				}
				return s.record(ctx, tx, profileID, category, ownKey, h, out)
			},
		})
	} else {
		answer, err = rpc.Once(ctx, s.db, key, req, func(tx pgx.Tx, _ string) (*v1.SubmitWorkResponse, store.KeyTarget, error) {
			h, out, err := prepare(tx)
			if err != nil {
				return nil, store.KeyTarget{}, err
			}
			return s.record(ctx, tx, profileID, category, ownKey, h, out)
		})
	}
	if err != nil {
		return nil, refused(ctx, err)
	}
	if c := answer.GetOutcome().GetCause(); c != v1.Cause_CAUSE_UNSPECIFIED {
		rpc.NoteOutcome(ctx, c)
	}
	return answer, nil
}

// attemptOf is what the profile's attempt is of, read with no lock, since
// that never changes: paper for a task from paper, or else the task as the
// package holds it — a template, when the attempt got an instance of one, of
// the same canvas and answer slots — and whether this can tell, false for none
// or one on a package the index does not know.
func (s *Service) attemptOf(ctx context.Context, profileID, attemptID string) (task formatv0.Task, paper, known bool) {
	if !store.CanonicalID(attemptID) {
		return formatv0.Task{}, false, false
	}
	digest, taskID, err := store.AttemptTask(ctx, s.db, profileID, attemptID)
	switch {
	case errors.Is(err, store.ErrPaper):
		return formatv0.Task{}, true, false
	case err != nil:
		return formatv0.Task{}, false, false
	}
	pkg, ok := s.set.Packages[formatv0.Digest(digest)]
	if !ok {
		return formatv0.Task{}, false, false
	}
	task, known = pkg.View.Tasks[formatv0.TaskID(taskID)]
	return task, false, known
}

// answerAgain is answer, as api keeps it of a submission on the attempt row,
// in the text language the request finds: as it is when api no longer reads the
// attempt's package.
func (s *Service) answerAgain(ctx context.Context, row store.Attempt, answer *v1.SubmitWorkResponse) (*v1.SubmitWorkResponse, error) {
	pkg, ok := s.set.Packages[formatv0.Digest(row.PackageDigest)]
	if !ok {
		return answer, nil
	}
	task, err := instanceAgain(pkg.View, formatv0.TaskID(row.TaskID), row.Instance)
	if err != nil {
		return nil, err
	}
	h, err := held{row: row, pkg: pkg, task: task}.speaking(ctx)
	if err != nil {
		return nil, err
	}
	return h.answerSaid(answer)
}

// record writes the submission out on the profile's attempt h — its verdict,
// the submission with its answer and observation, and, for a task solved or
// with its answers used up, the close with what comes next, the engine's choice
// on the route of ownKey —, and the target the key's record names: the attempt
// and the submission.
func (s *Service) record(ctx context.Context, tx pgx.Tx, profileID string, category formatv0.AgeCategory, ownKey string, h held, out sending) (*v1.SubmitWorkResponse, store.KeyTarget, error) {
	now := s.clock()
	answer, observed, err := s.verdict(ctx, h, out)
	if err != nil {
		return nil, store.KeyTarget{}, err
	}
	wrong := answer.GetWrongAnswers() > int32(h.row.WrongAnswers)
	closed := ""
	switch {
	case answer.GetSolved() != nil:
		closed = closeCorrect
	case wrong:
		if closed, answer.LastAnswer, err = lastAfter(ctx, tx, profileID, h, out); err != nil {
			return nil, store.KeyTarget{}, err
		}
	}
	if closed != "" {
		if err := store.CloseAttempt(ctx, tx, profileID, h.row.ID, closed, now); err != nil {
			return nil, store.KeyTarget{}, err
		}
		answer.Closed = closeReasons[closed]
	}
	// An answer and an observation of the contract always marshal; the answer is
	// kept without what comes next, in the base.
	based, err := h.answerBased(answer)
	if err != nil {
		return nil, store.KeyTarget{}, err
	}
	written, _ := proto.Marshal(based)
	var kept []byte
	if observed != nil {
		kept, _ = proto.Marshal(observed)
	}
	// The language of the task is kept only where the consent names it.
	language := string(h.spoken.Language)
	switch ok, err := s.covers(ctx, tx, profileID, legal.TaskLanguage); {
	case err != nil:
		return nil, store.KeyTarget{}, err
	case !ok:
		language = ""
	}
	id, err := store.Submit(ctx, tx, profileID, h.row.ID, written, kept, language, wrong, now)
	if err != nil {
		return nil, store.KeyTarget{}, err
	}
	if closed != "" {
		// The evidence of the attempt is owed once its last submission is written;
		// the engine chooses on the state that settled.
		settled, err := s.model.Settle(ctx, tx, profileID, now)
		if err != nil {
			return nil, store.KeyTarget{}, err
		}
		if answer.Next, err = s.nextAfter(ctx, tx, profileID, h.row, category, ownKey, now, false, &settled); err != nil {
			return nil, store.KeyTarget{}, err
		}
	}
	return answer, store.KeyTarget{ProfileID: profileID, AttemptID: h.row.ID, SubmissionID: id}, nil
}

// lastAfter is what a wrong answer of the submission out does to the last
// answer of the profile's attempt h, on a task with answer options: on the last
// answer, it closes the attempt with its answers used up; the first wrong option
// tapped gives the last answer, or closes it so when a single option would be
// left. Any other wrong answer does neither.
func lastAfter(ctx context.Context, tx pgx.Tx, profileID string, h held, out sending) (string, *v1.LastAnswer, error) {
	last, err := lastAnswerOf(ctx, tx, profileID, h)
	if err != nil || last != nil {
		return closeUsedUp, nil, err
	}
	option, ok := optionOf(h, out)
	if !ok {
		return "", nil, nil
	}
	left := leftOf(h, option)
	if left == nil {
		return closeUsedUp, nil, nil
	}
	return "", &v1.LastAnswer{AnswerOptions: left, RemovedOption: option}, nil
}

// sending is a submission between the parts of its request: the attempt and
// the instance it was checked on, in the text language of the request, the
// options tapped, as that language writes them, and, for a task that AI reads,
// the crop of its sheet, with its route and what came of reading it.
type sending struct {
	attemptID string
	task      formatv0.Task
	tapped    []observation.Tapped
	values    map[string]string
	// option is the answer option tapped, judged as the value of the task's one
	// answer slot.
	option *string
	// ai says whether AI reads a slot of the task.
	ai    bool
	crop  []byte
	route tutor.Route
	// day is the family day of the account on platform AI, and reserve what the
	// reading took of its quota.
	day     quota.Day
	reserve reserve
	// read is what the reading came to.
	read tutor.SheetRead
}

// sent checks the submission's form on the attempt h, before anything is
// called: the work goes when AI reads a
// slot, and only then, as the crop of a sheet in PNG; and every tap must be of a
// slot bound choice, in order and once, but the one option of the answer
// options tapped with no work, which goes alone. On the last answer, last, a
// tap of the task's one slot takes only one of the options left. act is the
// request's action of the debug mode, which the route of the reading carries.
func (s *Service) sent(ctx context.Context, h held, req *v1.SubmitWorkRequest, category formatv0.AgeCategory, act *debug.Action, last *v1.LastAnswer) (sending, error) {
	out := sending{attemptID: h.row.ID, task: h.in, ai: !byTap(h.task), values: map[string]string{}}
	switch option, ok, err := optionTapped(h, req, last); {
	case err != nil:
		return sending{}, err
	case ok:
		_, place, _ := oneSlot(h.task)
		out.ai, out.option = false, &option
		out.values[placeKey(place)] = option
		return out, nil
	}
	if out.ai != (req.GetWork() != nil) {
		return sending{}, rpc.Malformed("work")
	}
	if out.ai {
		// A task tutor does not read as a sheet does not begin.
		out.crop = req.GetWork().GetSheet().GetCrop()
		if !sheetRead(h.task) || !cropTaken(out.crop) {
			return sending{}, rpc.Malformed("work")
		}
		if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) < 2*finishReserve {
			// Too little time is left to read and write: a reading cut short would be
			// recorded as a failure of AI under the key for good.
			return sending{}, connect.NewError(connect.CodeDeadlineExceeded, "too little time to read the work")
		}
		out.route = routeOf(act, category, req.GetOwnKey())
	}
	for _, c := range req.GetTappedChoices() {
		out.tapped = append(out.tapped, observation.Tapped{Place: c.GetAnswerSlot(), Value: c.GetValue()})
		out.values[placeKey(c.GetAnswerSlot())] = c.GetValue()
	}
	if option, ok := optionOf(h, out); ok && last != nil && !slices.Contains(last.GetAnswerOptions(), option) {
		// The slot bound choice on its last answer: the option taken out, or another.
		return sending{}, rpc.Malformed("tapped_choices")
	}
	if !out.ai {
		// A task tapped alone is judged in this transaction, which checks its taps.
		return out, nil
	}
	// The taps are checked before AI is called for the rest.
	switch _, err := observation.VerdictsIn(ctx, h.in.Items, h.spoken.Language, nil, out.tapped); {
	case err != nil && ctx.Err() != nil:
		return sending{}, err
	case err != nil:
		// The package is checked whole as it is built: what is left is a tap that
		// the task does not take — of no slot bound choice, out of order or twice.
		return sending{}, rpc.Malformed("tapped_choices")
	}
	return out, nil
}

// read reads the crop of out by tutor, when AI reads a slot of its task, until finishReserve before the request's
// deadline; own is the value of the request's own key, for the stub. A reading
// the quota does not hold is not called, and one called settles its reserve by
// what it cost.
func (s *Service) read(ctx context.Context, out sending, own string) sending {
	if !out.ai {
		return out
	}
	if out.reserve.refused != nil {
		out.crop = nil
		return out
	}
	ctx, cancel := finishing(ctx)
	defer cancel()
	view, err := openview.Task(out.task)
	start := time.Now()
	if err != nil {
		out.read = tutor.SheetRead{Outcome: tutor.Outcome{Kind: tutor.Failed, Err: err}}
	} else {
		out.read = s.reader.ReadSheet(ctx, tutor.SheetReading{Route: out.route, Task: &view, Crop: out.crop}, out.task, own)
	}
	// The crop goes no further than the reading.
	out.crop = nil
	noteCall(ctx, out.read.Outcome, time.Since(start))
	s.afterCall(ctx, out.reserve, out.read.Outcome)
	return out
}

// aiOutcomes is each kind of tutor's outcome in the log's words.
var aiOutcomes = map[tutor.Kind]string{
	tutor.Answered:     "answered",
	tutor.Failed:       "failed",
	tutor.LimitReached: "limit_reached",
	tutor.NotAdmitted:  "not_admitted",
	tutor.KeyRefused:   "key_refused",
}

// verdict is the verdict of the submission out on the attempt h, in the
// contract's words, on the task in the text language of the request — the
// units of a number and its decimal mark its own, a choice judged by its
// place —, and the observation the submission keeps: the readings of
// the two readers joined, or the one reader's, valid as module-kit takes it,
// from which the same release gives the verdict again with the options tapped —
// which the answer holds as the values of their slots, in the base — on the task
// in the language it was read in, its options and units: the submission does
// not name that language, so it is found among the package's. None when AI read
// nothing. A reading that gave no observation, or two that module-kit cannot
// join, or one it does not take, leaves the slots AI reads "unchecked", with
// the outcome's cause.
func (s *Service) verdict(ctx context.Context, h held, out sending) (*v1.SubmitWorkResponse, *observationv1.Observation, error) {
	var joined *observationv1.Observation
	var outcome *v1.Outcome
	if out.ai {
		joined, outcome = s.joined(h.spoken.Language, h.in, out)
	}
	verdicts, err := verdictsOf(ctx, h.spoken.Language, h.in, joined, out)
	switch {
	case err != nil && ctx.Err() != nil:
		return nil, nil, err
	case err != nil:
		// The package is checked whole as it is built, and joined by module-kit:
		// what is left is a tap that the task does not take — of no slot bound
		// choice, out of order or twice.
		return nil, nil, rpc.Malformed("tapped_choices")
	}
	items, wrong, correct := itemVerdicts(verdicts, out.values, joined)
	answer := &v1.SubmitWorkResponse{Items: items, WrongAnswers: int32(h.row.WrongAnswers)}
	if wrong {
		answer.WrongAnswers++
	}
	answer.Outcome = outcome
	if correct {
		if answer.Solved, err = h.solvedSaid(); err != nil {
			return nil, nil, err
		}
	}
	return answer, joined, nil
}

// joined is the observation of the reading of out on task in language, in the
// mode of reading of s: by the pair, the observations of the two readers joined by module-kit; by one
// reader, its one observation as it is, valid as module-kit takes it, which
// module-kit gives the verdict on and api keeps as it keeps a joined one. Or
// none, with the outcome that left the slots AI reads unchecked: the quota that
// did not hold the reading, what the call came to, or a failure of AI for a
// reading of another number of observations, or of one that module-kit does not
// take.
func (s *Service) joined(language formatv0.LanguageTag, task formatv0.Task, out sending) (*observationv1.Observation, *v1.Outcome) {
	if out.reserve.refused != nil {
		return nil, out.reserve.refused
	}
	return s.joinOf(language, task.Items, out.read, out.route.AI, s.reading == tutor.ReadingSingle)
}

// joinOf is the observation of the reading r of items, which the learner reads
// in language, where 1,5 and 1.5 may be one value, by one reader when single and
// else by the pair, as joined has it, or none with the outcome of why, on the
// route.
func (s *Service) joinOf(language formatv0.LanguageTag, items []formatv0.Item, r tutor.SheetRead, route admissionv0.AiRoute, single bool) (*observationv1.Observation, *v1.Outcome) {
	if r.Outcome.Kind != tutor.Answered {
		return nil, outcomeOf(r.Outcome, route)
	}
	failure := &v1.Outcome{Cause: v1.Cause_CAUSE_AI_FAILURE}
	if single {
		if len(r.Observations) != 1 || observation.Validate(items, r.Observations[0]) != nil {
			return nil, failure
		}
		return r.Observations[0], nil
	}
	if len(r.Observations) != 2 {
		return nil, failure
	}
	joined, err := observation.JoinIn(items, language, r.Observations[0], r.Observations[1])
	if err != nil {
		// An observation that is not valid is as a failure of AI.
		return nil, failure
	}
	return joined, nil
}

// outcomeOf is the outcome of a call of tutor that gave no reading or no words,
// on the route: a limit is the platform's on platform AI and the key's own on
// an own key, which names which limit by the reason tutor gives, and when
// access returns where tutor gives the time, none where it gives zero.
func outcomeOf(o tutor.Outcome, route admissionv0.AiRoute) *v1.Outcome {
	switch o.Kind {
	case tutor.NotAdmitted:
		return &v1.Outcome{Cause: v1.Cause_CAUSE_NOT_ADMITTED}
	case tutor.LimitReached:
		if route == admissionv0.AiRouteOwnKey {
			limit := &v1.OwnKeyLimit{Cause: limitCauses[o.Limit]}
			if !o.AccessReturns.IsZero() {
				limit.AccessReturns = timestamppb.New(o.AccessReturns)
			}
			return &v1.Outcome{Cause: v1.Cause_CAUSE_LIMIT_REACHED, OwnKeyLimit: limit}
		}
		return &v1.Outcome{Cause: v1.Cause_CAUSE_PLATFORM_LIMIT}
	case tutor.KeyRefused:
		return &v1.Outcome{Cause: v1.Cause_CAUSE_KEY_REFUSED}
	}
	return &v1.Outcome{Cause: v1.Cause_CAUSE_AI_FAILURE}
}

// limitCauses are the causes of the contract by the reasons of tutor's limits;
// no reason, or one not here, is LIMIT_CAUSE_UNSPECIFIED.
var limitCauses = map[tutor.LimitReason]v1.LimitCause{
	tutor.LimitOwner:   v1.LimitCause_LIMIT_CAUSE_LIMIT,
	tutor.LimitTier:    v1.LimitCause_LIMIT_CAUSE_TIER,
	tutor.LimitBalance: v1.LimitCause_LIMIT_CAUSE_BALANCE,
	tutor.LimitBilling: v1.LimitCause_LIMIT_CAUSE_PAYMENT,
}

// maxCropSide is the longest side of a crop that tutor reads, in pixels: a crop
// cut by the rule of the crop is far smaller.
const maxCropSide = 4096

// cropTaken says whether crop is a PNG that tutor would read as a sheet's:
// whole, and no larger than maxCropSide a side.
func cropTaken(crop []byte) bool { return pngTaken(crop, maxCropSide) }

// pngTaken says whether crop is a PNG whole and no larger than side a side. Its
// size is read before it is decoded, so that a picture that would take much
// memory is not.
func pngTaken(crop []byte, side int) bool {
	cfg, err := png.DecodeConfig(bytes.NewReader(crop))
	if err != nil || cfg.Width < 1 || cfg.Height < 1 || cfg.Width > side || cfg.Height > side {
		return false
	}
	_, err = png.Decode(bytes.NewReader(crop))
	return err == nil
}
