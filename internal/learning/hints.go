package learning

import (
	"context"
	"time"

	"connectrpc.com/connect/v2"
	v1 "github.com/altnovatrail/spec/contracts/novatrail/api/v1"
	"github.com/altnovatrail/spec/contracts/novatrail/api/v1/apiv1connect"
	observationv1 "github.com/altnovatrail/spec/contracts/novatrail/observation/v1"
	"github.com/altnovatrail/spec/types/admissionv0"
	"github.com/altnovatrail/spec/types/formatv0"
	"github.com/altnovatrail/tutor"
	"github.com/altnovatrail/tutor/words"
	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/proto"

	"github.com/altnovatrail/api/internal/admission"
	"github.com/altnovatrail/api/internal/debug"
	"github.com/altnovatrail/api/internal/legal"
	"github.com/altnovatrail/api/internal/packages"
	"github.com/altnovatrail/api/internal/quota"
	"github.com/altnovatrail/api/internal/rpc"
	"github.com/altnovatrail/api/internal/store"
)

// closeShown is the close of an attempt by the solution shown, which no
// request gives any more: an attempt closed so before keeps it.
const closeShown = "solution_shown"

// GetHint is a hint the learner asks for, with no AI and no work: before the
// first wrong answer, the IDs of the task's techniques and its leading
// question, of the instance the attempt got, when it has one — which the
// attempt records as given, each only when the task has it, and which is an
// action on the attempt —; after it, the words of the current rung that the
// attempt keeps, or its fallback text, with no question. A task from paper has
// its own (paperHint). It repeats by the attempt's state.
func (a *AttemptService) GetHint(ctx context.Context, req *v1.GetHintRequest) (*v1.GetHintResponse, error) {
	s, err := a.s.load(ctx)
	if err != nil {
		return nil, err
	}
	if _, err := s.learner(ctx, req.GetProfileId()); err != nil {
		return nil, err
	}
	ctx, err = askedLanguage(ctx, req.GetWordsLanguage())
	if err != nil {
		return nil, err
	}
	if ctx, err = textAsked(ctx, req.GetTextLanguage(), "text_language"); err != nil {
		return nil, err
	}
	profileID := req.GetProfileId()
	var answer *v1.GetHintResponse
	err = s.write(ctx, func(tx pgx.Tx, now time.Time) error {
		h, err := s.holdAny(ctx, tx, profileID, req.GetAttemptId(), now)
		switch {
		case err != nil:
			return err
		case h.row.Paper:
			answer, err = paperHint(ctx, tx, profileID, h)
			return err
		}
		if h.row.WrongAnswers == 0 {
			question := leadingQuestion(h.in)
			given := techniques(h.task)
			if err := store.GiveRequested(ctx, tx, profileID, h.row.ID, len(given) > 0, question != "", now); err != nil {
				return err
			}
			answer = &v1.GetHintResponse{LeadingQuestion: question,
				Hint: &v1.GetHintResponse_Techniques{Techniques: &v1.Techniques{TechniqueIds: given}}}
			return nil
		}
		hint, _, err := rungHint(ctx, tx, profileID, h)
		answer = &v1.GetHintResponse{Hint: &v1.GetHintResponse_Rung{Rung: hint}}
		return err
	})
	if err != nil {
		return nil, err
	}
	return answer, nil
}

// leadingQuestion is the task's leading question, empty when it has none.
func leadingQuestion(task formatv0.Task) string {
	if task.LeadingQuestion == nil {
		return ""
	}
	return string(*task.LeadingQuestion)
}

// rungHint is the current rung of the attempt h, which has a wrong answer — as
// its wrong answers and the rungs "More hint" raised give it (rungOf) —, with
// the words the attempt keeps for it or its fallback text — on a task from
// paper, the rung of the ladder its last Check gave (paperRung) — and whether
// "explain differently" was asked for on it.
func rungHint(ctx context.Context, tx pgx.Tx, profileID string, h held) (*v1.RungHint, bool, error) {
	last, err := lastRungOf(h.row)
	if err != nil {
		return nil, false, err
	}
	if h.row.Paper {
		rung, words, kept, found, err := paperRung(ctx, tx, profileID, h)
		if found && kept.Current().Text != "" {
			words = kept.Current()
		}
		return &v1.RungHint{Rung: int32(rung), Words: words.Text, LastRung: last}, found && kept.Explained, err
	}
	rung := rungOf(h.row)
	kept, found, err := store.RungOf(ctx, tx, profileID, h.row.ID, rung)
	if err != nil {
		return nil, false, err
	}
	if words := kept.Current(); found && words.Text != "" && words.Source != store.SourceFallback {
		return &v1.RungHint{Rung: int32(rung), Words: words.Text, LastRung: last}, kept.Explained, nil
	}
	at, err := spotOf(ctx, tx, profileID, h, rung)
	if err != nil {
		return nil, false, err
	}
	return &v1.RungHint{Rung: int32(rung), Words: fallback(h.spoken, h.in, rung, at), LastRung: last}, found && kept.Explained, nil
}

// keptSaid is the words the attempt h keeps for rung, kept, as the learner
// reads them: the model's as they were written, and a fallback text in the
// text language of the request, which api writes again in it.
func keptSaid(ctx context.Context, tx pgx.Tx, profileID string, h held, rung int, kept store.Rung) (string, error) {
	words := kept.Current()
	if words.Source != store.SourceFallback || h.row.Paper {
		return words.Text, nil
	}
	at, err := spotOf(ctx, tx, profileID, h, rung)
	return fallback(h.spoken, h.in, rung, at), err
}

// wordsTeller words the tutor's words, as the gate of admission does through
// tutor: whether they are admitted for a learner, and the call. own is the
// value of the request's own key, which the dev mode's stub alone reads, as
// sheetReader has it.
type wordsTeller interface {
	Words(withWork bool, category formatv0.AgeCategory, ownKeyProvider string) bool
	TellWords(ctx context.Context, w tutor.WordsRequest, own string) tutor.WordsAnswer
}

// correctTeller words the tutor's words after a correct answer, as the gate of
// admission does through tutor: whether they are admitted for a learner, by
// their kind of call, CallCorrect, and the call. own is as wordsTeller has it.
type correctTeller interface {
	CorrectWords(category formatv0.AgeCategory, ownKeyProvider string) bool
	TellCorrectWords(ctx context.Context, c tutor.CorrectRequest, own string) tutor.CorrectAnswer
}

// telling is a request for words between the parts of its request.
type telling struct {
	h       held
	rung    int
	wrong   int
	at      spot
	read    store.Words
	request tutor.WordsRequest
	// paper is "explain differently" of a task from paper in place of at and
	// request, nil on a task of a module.
	paper  *paperTelling
	answer tutor.WordsAnswer
	// raised is the rungs "More hint" had raised on the attempt when the request
	// read it.
	raised int
	// ready is an answer with no call: the words the attempt keeps.
	ready proto.Message
	// called says whether the words were called, between two transactions, and
	// worked whether the work went with them, by which the model may place the
	// first mistake.
	called bool
	worked bool
	// day is the family day of the account on platform AI, and reserve what the
	// call took of its quota.
	day     quota.Day
	reserve reserve
}

// wordsCall is the kind of call the words of t make, by the request they will
// send: the words with the work when the crop goes, the hint without it else,
// as tutor picks it; on a task from paper, the words put another way. The
// quota reserves by it.
func wordsCall(t telling) tutor.Call {
	if t.paper != nil {
		return tutor.CallPaperHint
	}
	return admission.WordsCall(len(t.request.Crop) > 0)
}

// route is the route the words of t are called by.
func (t telling) route() tutor.Route {
	if p := t.paper; p != nil {
		return p.request.Route
	}
	return t.request.Route
}

// call calls the words of t, when it has no answer ready, until finishReserve
// before the request's deadline; own is the value of the request's own key, for
// the stub. The crop goes no further than the call.
func (s *Service) call(ctx context.Context, t telling, own string) telling {
	if t.ready != nil || t.reserve.refused != nil {
		return t
	}
	ctx, cancel := finishing(ctx)
	defer cancel()
	start := time.Now()
	if p := t.paper; p != nil {
		t.answer, t.called = s.paperWords.TellPaperWords(ctx, p.request, own), true
	} else {
		t.answer, t.called, t.worked = s.teller.TellWords(ctx, t.request, own), true, len(t.request.Crop) > 0
		t.request.Crop = nil
	}
	noteCall(ctx, t.answer.Outcome, time.Since(start))
	s.afterCall(ctx, t.reserve, t.answer.Outcome)
	return t
}

// finishing is ctx ended finishReserve before the request's deadline, if it has
// one: a call of AI on it leaves the time of the transaction after it.
func finishing(ctx context.Context) (context.Context, context.CancelFunc) {
	if deadline, ok := ctx.Deadline(); ok {
		return context.WithDeadline(ctx, deadline.Add(-finishReserve))
	}
	return ctx, func() {}
}

// noteCall notes a call of AI in the request's log, with what each model it
// asked spent.
func noteCall(ctx context.Context, o tutor.Outcome, took time.Duration) {
	call := rpc.AICall{Outcome: aiOutcomes[o.Kind], Duration: took}
	for _, u := range o.Usage {
		var written int64
		for _, w := range u.CacheWrites {
			written += w.Tokens
		}
		call.Usage = append(call.Usage, rpc.AIUsage{Provider: string(u.Provider), Model: u.Model,
			InputTokens: u.InputTokens, CacheWriteTokens: written, CacheReadTokens: u.CacheReadTokens,
			OutputTokens: u.OutputTokens, ThinkingTokens: u.ThinkingTokens,
			CostMicroUSD: int64(quota.USD(u.USD)), Billed: u.Billed, Took: u.Latency, Retries: u.Retries, FirstToken: u.FirstToken})
	}
	rpc.NoteAICall(ctx, call)
}

// worded is the words that came of the call of t on its rung: the tutor's
// question, when it passed the leak check and the form check, or the rung's
// fallback text, with the outcome of a call that gave no words — or that the
// quota did not hold, and made none; none when the words came and failed a
// check, which goes to the request's line of the log.
func worded(ctx context.Context, t telling) (store.Words, *v1.Outcome) {
	if t.answer.Outcome.Kind == tutor.Answered {
		var check string
		if p := t.paper; p != nil {
			check = paperTurnedDown(p, t.answer)
		} else {
			check = turnedDown(t.h.spoken.Language, t.h.in, t.answer.Question, words.Hint)
		}
		if check == "" {
			return store.Words{Source: store.SourceModel, Text: t.answer.Question}, nil
		}
		rpc.NoteWordsCheck(ctx, check)
	}
	words := store.Words{Source: store.SourceFallback, Text: fallbackOf(t)}
	switch {
	case t.reserve.refused != nil:
		return words, t.reserve.refused
	case t.answer.Outcome.Kind == tutor.Answered:
		return words, nil
	}
	return words, outcomeOf(t.answer.Outcome, t.route().AI)
}

// closedOwnKey says whether o is the outcome of a call that the request's own key
// closed: its limit is reached, its provider refused it, or the account has no
// check of a key left. The owner mends it at the provider or by another key, so
// the attempt keeps nothing of what stood in for the words, and the learner may
// ask again.
func closedOwnKey(o *v1.Outcome) bool {
	switch o.GetCause() {
	case v1.Cause_CAUSE_LIMIT_REACHED, v1.Cause_CAUSE_KEY_REFUSED, v1.Cause_CAUSE_KEY_CHECKS_EXHAUSTED:
		return true
	}
	return false
}

// keepRung records the words of the rung of t on its attempt, but those that
// stand in where the own key gave none (closedOwnKey): the next request for the
// rung's words calls AI again.
func keepRung(ctx context.Context, tx pgx.Tx, profileID string, t telling, words store.Words, o *v1.Outcome) error {
	if closedOwnKey(o) {
		return nil
	}
	return store.WriteRung(ctx, tx, profileID, t.h.row.ID, t.rung, words)
}

// fallbackOf is the fallback text of the rung of t: on a task of a module the
// chain of the format (fallback), on a task from paper the platform's in the
// language of the profile's interface (tutor.PaperFallback).
func fallbackOf(t telling) string {
	if p := t.paper; p != nil {
		return tutor.PaperFallback(t.rung, p.language)
	}
	return fallback(t.h.spoken, t.h.in, t.rung, t.at)
}

// routeOf is the route of a learner of category to AI: the own key, when the
// request sends one, or platform AI; with the debug mode of act, the request's
// action, which records every call of a model the route makes. Every route of
// a call is made here, so that none goes past the record of an account with
// the right of the mode; act is nil without it.
func routeOf(act *debug.Action, category formatv0.AgeCategory, own *v1.OwnKey) tutor.Route {
	route := tutor.Route{AI: admissionv0.AiRoutePlatformAi, Category: admissionv0.AgeCategory(category)}
	if own != nil {
		route.AI = admissionv0.AiRouteOwnKey
		route.Own = tutor.NewOwnKey(admissionv0.Provider(own.GetProvider()), own.GetKey())
	}
	return act.Route(route)
}

// notCurrent refuses a request that names a wrong answer that is not the
// attempt's last, with how many there are, so that the words never speak of a
// work the learner has written over.
func notCurrent(ctx context.Context, wrong int) error {
	return rpc.Refuse(ctx, connect.CodeFailedPrecondition, v1.Cause_CAUSE_NOT_CURRENT, func(r *v1.Refusal) {
		r.Data = &v1.Refusal_WrongAnswers{WrongAnswers: int32(wrong)}
	})
}

// notCurrentRung refuses a request that names a rung that is not the attempt's,
// with the rung it has: "More hint", or "explain differently" of a rung "More
// hint" raised.
func notCurrentRung(ctx context.Context, rung int) error {
	return rpc.Refuse(ctx, connect.CodeFailedPrecondition, v1.Cause_CAUSE_NOT_CURRENT, func(r *v1.Refusal) {
		r.Data = &v1.Refusal_CurrentRung{CurrentRung: int32(rung)}
	})
}

// current says whether a request that names named wrong answers is for the
// words of the attempt row's last: the same count,
// or, for "explain differently" (lastOn), an earlier count whose rung was the
// last already — once the last rung is given no wrong answer gives a new one,
// and the learner reads the last rung's words still. The rungs raised are all
// before the last rung, so a count that reached it with them did.
func current(named int, row store.Attempt, lastOn bool) bool {
	return named == row.WrongAnswers ||
		(lastOn && named <= row.WrongAnswers && named+row.RungsRaised >= lastRung && rungOf(row) == lastRung)
}

// named checks the wrong answer a request for words names, by its count, on the
// attempt h: no wrong answer yet has no rung, and one that is not the last is
// "not current".
func named(ctx context.Context, h held, wrongAnswers *int32, lastOn bool) error {
	if wrongAnswers == nil {
		return rpc.Malformed("wrong_answers")
	}
	if !current(int(*wrongAnswers), h.row, lastOn) {
		return notCurrent(ctx, h.row.WrongAnswers)
	}
	if h.row.WrongAnswers == 0 {
		return rpc.Refuse(ctx, connect.CodeFailedPrecondition, v1.Cause_CAUSE_NO_RUNG)
	}
	return nil
}

// rungNamed checks the rung a request names, when it names one, against the
// attempt's rung now: "not current", with the attempt's rung, when it differs.
func rungNamed(ctx context.Context, named *int32, rung int) error {
	if named != nil && int(*named) != rung {
		return notCurrentRung(ctx, rung)
	}
	return nil
}

// keptWords is the words the attempt keeps for the rung of wrongAnswers, and of
// rung when the request names one, held in tx: what a repeat gets, while the
// attempt is open and the wrong answer and the rung are still current.
func (s *Service) keptWords(ctx context.Context, tx pgx.Tx, profileID, attemptID string, wrongAnswers int32, rung *int32, lastOn bool) (string, error) {
	h, err := s.holdAny(ctx, tx, profileID, attemptID, s.clock())
	if refusal, ok := rpc.Kept(err); ok {
		// The close is the next request's to write: a repeat answers from the record.
		return "", refusal
	}
	if err != nil {
		return "", err
	}
	if !current(int(wrongAnswers), h.row, lastOn) {
		return "", notCurrent(ctx, h.row.WrongAnswers)
	}
	if err := rungNamed(ctx, rung, rungOf(h.row)); err != nil {
		return "", err
	}
	hint, _, err := rungHint(ctx, tx, profileID, h)
	if err != nil {
		return "", err
	}
	return hint.GetWords(), nil
}

// ownKeyFits refuses an own key, or its provider alone, that a request sends
// for a learner who is not an adult: only the owner's own profile goes by its
// key.
func ownKeyFits(ctx context.Context, category formatv0.AgeCategory, sent bool) error {
	if sent && category != formatv0.AgeCategoryAdult {
		return rpc.Refuse(ctx, connect.CodeInvalidArgument, v1.Cause_CAUSE_KEY_NOT_FOR_PROFILE)
	}
	return nil
}

// ownKeySent is ownKeyFits of a request that sends an own key whole, and
// refuses one with no provider or no key, a form the contract refuses with no
// Refusal: the gate asks the route of the key's provider, and the call takes
// the key too, so a key short of either would pass the one and fail the other.
func ownKeySent(ctx context.Context, category formatv0.AgeCategory, own *v1.OwnKey) error {
	if own != nil && (own.GetProvider() == "" || own.GetKey() == "") {
		return rpc.Malformed("own_key")
	}
	return ownKeyFits(ctx, category, own != nil)
}

// GetRungWords gives the words of the rung a wrong answer gave, which the
// request names by the count of wrong answers of its submission's answer and
// sends the work of again: the tutor's question, once it passed the leak check
// and the form check, with the line marker under the box of the first mistake
// the model gave (modelMarks), or the rung's fallback text. The attempt keeps
// them until it closes. Words that do not come are no refusal: the fallback
// text comes with the outcome. A wrong answer with the attempt at the last
// rung, by wrong answers or "More hint", raises none: it gets that rung's words
// while the attempt has not given them, and "no more words" after. The words of
// the same wrong answer asked again, or a repeat under the key, are the words
// the attempt keeps, with no AI and no marks. When the deployment admits the words, the
// call runs between two transactions, as the reading does (across). A task
// from paper gives the rung of its ladder, with no AI (paperRungWords).
func (a *AttemptService) GetRungWords(ctx context.Context, req *v1.GetRungWordsRequest) (*v1.GetRungWordsResponse, error) {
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
	profileID, attemptID := req.GetProfileId(), req.GetAttemptId()
	key := rpc.Key{
		Method:   apiv1connect.AttemptServiceGetRungWordsProcedure,
		GoingFor: s.goingFor,
		Repeat: func(ctx context.Context, tx pgx.Tx, record store.KeyRecord) (proto.Message, error) {
			answer := &v1.GetRungWordsResponse{}
			if err := proto.Unmarshal(record.Response, answer); err != nil {
				return nil, err
			}
			words, err := s.keptWords(ctx, tx, profileID, attemptID, req.GetWrongAnswers(), nil, false)
			answer.Words, answer.Repeated = words, true
			return answer, err
		},
	}
	_, paper, known := s.attemptOf(ctx, profileID, attemptID)
	if paper {
		answer, err := s.paperRungWords(ctx, req, key)
		if err != nil {
			return nil, refused(ctx, err)
		}
		return answer, nil
	}
	act := s.debugged(ctx, v1.DebugActionKind_DEBUG_ACTION_KIND_WORDS, attemptID)
	defer act.End()
	route := routeOf(act, category, req.GetOwnKey())
	// The words take the work when it goes: always after a wrong answer read on
	// the sheet, under "Show where" after any other too (rungWork).
	admitted := s.teller.Words(known && req.GetWork() != nil, category, req.GetOwnKey().GetProvider())
	prepare := func(tx pgx.Tx) (telling, error) {
		h, err := s.holdAny(ctx, tx, profileID, attemptID, s.clock())
		if err != nil {
			return telling{}, err
		}
		t, err := s.rungAsked(ctx, tx, h, req, route, admitted)
		if err == nil {
			t.day, err = s.familyDay(ctx, tx, route, req.ClockOffsetMinutes)
		}
		if err == nil && admitted && t.ready == nil {
			t.reserve, err = s.reserveFor(ctx, tx, profileID, route, wordsCall(t), t.day)
		}
		return t, err
	}
	var answer *v1.GetRungWordsResponse
	if admitted {
		answer, err = across(ctx, s, key, req, phases[telling, *v1.GetRungWordsResponse]{
			Prepare: func(tx pgx.Tx, _ string) (telling, store.KeyTarget, error) {
				t, err := prepare(tx)
				return t, store.KeyTarget{ProfileID: profileID, AttemptID: t.h.row.ID}, err
			},
			Call: func(ctx context.Context, t telling) telling { return s.call(ctx, t, req.GetOwnKey().GetKey()) },
			Finish: func(s *Service, tx pgx.Tx, t telling) (*v1.GetRungWordsResponse, store.KeyTarget, error) {
				return s.rungTold(ctx, tx, profileID, t)
			},
		})
	} else {
		answer, err = rpc.Once(ctx, s.db, key, req, func(tx pgx.Tx, _ string) (*v1.GetRungWordsResponse, store.KeyTarget, error) {
			t, err := prepare(tx)
			if err != nil {
				return nil, store.KeyTarget{}, err
			}
			if t.ready == nil {
				// No model is admitted for the words: no call, and the fallback text.
				t.answer = tutor.WordsAnswer{Outcome: tutor.Outcome{Kind: tutor.NotAdmitted}}
			}
			return s.rungTold(ctx, tx, profileID, t)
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

// rungAsked checks a request for the words of a rung on the attempt h, before
// anything is called: the wrong answer it names, a rung that is new or whose
// words the attempt has not given, and the work, as its crop (rungWork). The
// rung whose words the attempt keeps already is answered with them, with no
// call.
func (s *Service) rungAsked(ctx context.Context, tx pgx.Tx, h held, req *v1.GetRungWordsRequest, route tutor.Route, admitted bool) (telling, error) {
	if err := named(ctx, h, req.WrongAnswers, false); err != nil {
		return telling{h: h}, err
	}
	t := telling{h: h, rung: rungOf(h.row), wrong: h.row.WrongAnswers, raised: h.row.RungsRaised}
	kept, found, err := store.RungOf(ctx, tx, req.GetProfileId(), h.row.ID, t.rung)
	switch {
	case err != nil:
		return t, err
	case found && noNewRung(h.row):
		return t, rpc.Refuse(ctx, connect.CodeFailedPrecondition, v1.Cause_CAUSE_NO_MORE_WORDS)
	}
	crop, err := rungWork(ctx, tx, h, req.GetProfileId(), req.GetWork())
	if err != nil {
		return t, err
	}
	if found {
		said, err := keptSaid(ctx, tx, req.GetProfileId(), h, t.rung, kept)
		t.ready = keptRung(t.rung, said, lastRung)
		return t, err
	}
	if t, err = spotted(ctx, tx, req.GetProfileId(), t); err != nil || !admitted {
		return t, err
	}
	own := t.at
	if noNewRung(h.row) && !h.row.Paper {
		// The model reads the work of a later wrong answer than the rung's own, so
		// it is asked of that one's slot and trap. The fallback text stays the
		// rung's own: it is found anew at every reading, and the attempt does not
		// keep which wrong answer brought it.
		if t.at, err = spotOfWrong(ctx, tx, req.GetProfileId(), h, h.row.WrongAnswers); err != nil {
			return t, err
		}
	}
	t, err = wordsCalled(ctx, tx, req.GetProfileId(), t, route, crop)
	t.at = own
	return t, err
}

// rungWork checks the work a request for the words of the last wrong answer of
// the attempt h sends, and gives its crop: the work of a wrong answer AI read on
// the sheet goes always; beside one an option tapped gave, or one of a task no
// sheet reads, the strokes on the sheet go under "Show where" alone, so that
// the model places the mistake behind it, the verdict staying the key's.
func rungWork(ctx context.Context, tx pgx.Tx, h held, profileID string, work *v1.Work) ([]byte, error) {
	read := sheetRead(h.task)
	if read {
		tapped, err := optionAnswered(ctx, tx, profileID, h.task, h.row, wrongOf(h.row.WrongAnswers))
		if err != nil {
			return nil, err
		}
		read = !tapped
	}
	if work == nil {
		if read {
			return nil, rpc.Malformed("work")
		}
		return nil, nil
	}
	if !read {
		showWhere, err := store.ShowsWhere(ctx, tx, profileID)
		if err != nil {
			return nil, err
		}
		if !showWhere {
			return nil, rpc.Malformed("work")
		}
	}
	crop := work.GetSheet().GetCrop()
	if !cropTaken(crop) {
		return nil, rpc.Malformed("work")
	}
	return crop, nil
}

// spotted is t with what its words speak of: the answer slot of its rung on a
// task of a module, and on a task from paper the tasks of its Check
// (paperTold).
func spotted(ctx context.Context, tx pgx.Tx, profileID string, t telling) (telling, error) {
	var err error
	if t.h.row.Paper {
		t.paper, err = paperTold(ctx, tx, profileID, t.h, t.rung)
	} else {
		t.at, err = spotOf(ctx, tx, profileID, t.h, t.rung)
	}
	return t, err
}

// keptRung is the answer of the words of rung that the attempt keeps already,
// said as the learner reads them: a repeat, with no marks.
func keptRung(rung int, said string, last int32) *v1.GetRungWordsResponse {
	return &v1.GetRungWordsResponse{Rung: int32(rung), Words: said, LastRung: last, Repeated: true}
}

// wordsCalled is t with the call of its words, by the route, with the crop when
// the work goes and the tutor's questions asked so far, once the request's
// deadline leaves time for the call and the transaction after it.
func wordsCalled(ctx context.Context, tx pgx.Tx, profileID string, t telling, route tutor.Route, crop []byte) (telling, error) {
	if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) < 2*finishReserve {
		return t, connect.NewError(connect.CodeDeadlineExceeded, "too little time to word the rung")
	}
	asked, err := store.AskedQuestions(ctx, tx, profileID, t.h.row.ID)
	if err != nil {
		return t, err
	}
	if t.paper != nil {
		t.paper.request = paperRequest(t, route, asked)
		return t, nil
	}
	t.request, err = wordsAsked(t.h, route, t.rung, t.at, crop, asked)
	return t, err
}

// heldAgain is the attempt of t held again after its call of words, and the
// rung as the attempt keeps it now: another device may have closed the
// attempt, sent another wrong answer, raised the rung, or had the rung worded,
// while the words were called. The attempt's row, held, puts such requests one
// after the other.
func (s *Service) heldAgain(ctx context.Context, tx pgx.Tx, profileID string, t telling) (held, store.Rung, bool, error) {
	h, err := s.holdAny(ctx, tx, profileID, t.h.row.ID, s.clock())
	if err != nil {
		return held{}, store.Rung{}, false, err
	}
	if h.row.WrongAnswers != t.wrong {
		return held{}, store.Rung{}, false, notCurrent(ctx, h.row.WrongAnswers)
	}
	if h.row.RungsRaised != t.raised {
		return held{}, store.Rung{}, false, notCurrentRung(ctx, rungOf(h.row))
	}
	kept, found, err := store.RungOf(ctx, tx, profileID, h.row.ID, t.rung)
	return h, kept, found, err
}

// lineMarker is the marks of words with the box of the first mistake: the line
// marker under its line, while the profile's hint mode is "Show where", with
// the model's words or the Check's ladder alone, never a fallback text.
func lineMarker(box *observationv1.CropBox, words store.Words, showWhere bool) []*v1.Mark {
	if box == nil || !showWhere || words.Source != store.SourceModel {
		return nil
	}
	return []*v1.Mark{{Kind: v1.MarkKind_MARK_KIND_LINE_MARKER, Place: &v1.Mark_CropBox{CropBox: box}}}
}

// modelMarks is the marks of the words of t on a task of a module: the line
// marker under the box the model gave with them (lineMarker), when the work
// went with the call, by which alone the model places the first mistake.
func modelMarks(ctx context.Context, tx pgx.Tx, profileID string, t telling, words store.Words) ([]*v1.Mark, error) {
	if !t.worked || t.answer.Box == nil {
		return nil, nil
	}
	showWhere, err := store.ShowsWhere(ctx, tx, profileID)
	return lineMarker(t.answer.Box, words, showWhere), err
}

// rungTold writes what came of the words of t and answers it, on the attempt
// held again after a call (keepRung). The record of the key holds no words: a
// repeat reads those the attempt keeps, or the fallback text.
func (s *Service) rungTold(ctx context.Context, tx pgx.Tx, profileID string, t telling) (*v1.GetRungWordsResponse, store.KeyTarget, error) {
	answer, ok := t.ready.(*v1.GetRungWordsResponse)
	if !ok && t.called {
		h, kept, found, err := s.heldAgain(ctx, tx, profileID, t)
		if err == nil && found {
			var said string
			said, err = keptSaid(ctx, tx, profileID, h, t.rung, kept)
			answer, ok = keptRung(t.rung, said, lastRung), true
		}
		if err != nil {
			return nil, store.KeyTarget{}, err
		}
	}
	if !ok {
		words, outcome := worded(ctx, t)
		if err := keepRung(ctx, tx, profileID, t, words, outcome); err != nil {
			return nil, store.KeyTarget{}, err
		}
		answer = &v1.GetRungWordsResponse{Rung: int32(t.rung), Words: words.Text, LastRung: lastRung, Outcome: outcome}
		marks, err := modelMarks(ctx, tx, profileID, t, words)
		if err != nil {
			return nil, store.KeyTarget{}, err
		}
		answer.Marks = marks
	}
	// An answer of the contract always marshals.
	written, _ := proto.Marshal(&v1.GetRungWordsResponse{Rung: answer.GetRung(), LastRung: answer.GetLastRung(), Outcome: answer.GetOutcome()})
	return answer, store.KeyTarget{ProfileID: profileID, AttemptID: t.h.row.ID, Response: written}, nil
}

// ExplainDifferently words the current rung anew, without the work: one call of
// AI on a rung, for the wrong answer the request names and the rung it names
// when "More hint" raised it, with the tutor's
// questions asked so far. Its words, once they passed the leak check and the
// form check, or the rung's fallback text, are what the learner reads on the
// rung from then on; when they are the words the learner reads already, the
// outcome says so, and the right is spent all the same, as it is once the call
// went — but for a call that the own key closed, which leaves the words the
// learner reads and the right. On platform AI a deployment that admits no model for the words makes no
// call and refuses "not admitted", and the right stays; on an own key that is
// an outcome. Once the last rung is given it words the last rung, if it was
// not asked for there already, for the count of any wrong answer whose rung was
// the last. A repeat under the key gets the words the attempt keeps, with the
// outcome it got, and no AI.
func (a *AttemptService) ExplainDifferently(ctx context.Context, req *v1.ExplainDifferentlyRequest) (*v1.ExplainDifferentlyResponse, error) {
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
	profileID, attemptID := req.GetProfileId(), req.GetAttemptId()
	key := rpc.Key{
		Method:   apiv1connect.AttemptServiceExplainDifferentlyProcedure,
		GoingFor: s.goingFor,
		Repeat: func(ctx context.Context, tx pgx.Tx, record store.KeyRecord) (proto.Message, error) {
			answer := &v1.ExplainDifferentlyResponse{}
			if err := proto.Unmarshal(record.Response, answer); err != nil {
				return nil, err
			}
			answer.Words, err = s.keptWords(ctx, tx, profileID, attemptID, req.GetWrongAnswers(), req.Rung, true)
			return answer, err
		},
	}
	act := s.debugged(ctx, v1.DebugActionKind_DEBUG_ACTION_KIND_WORDS, attemptID)
	defer act.End()
	route := routeOf(act, category, req.GetOwnKey())
	var admitted bool
	if s.paperAttempt(ctx, profileID, attemptID) {
		admitted = s.paperAdmitted(ctx, category, req.GetOwnKey().GetProvider())
	} else {
		admitted = s.teller.Words(false, category, req.GetOwnKey().GetProvider())
	}
	prepare := func(tx pgx.Tx) (telling, error) {
		h, err := s.holdAny(ctx, tx, profileID, attemptID, s.clock())
		if err != nil {
			return telling{}, err
		}
		t, err := s.otherAsked(ctx, tx, h, req, route, admitted)
		if err == nil {
			t.day, err = s.familyDay(ctx, tx, route, req.ClockOffsetMinutes)
		}
		if err == nil && admitted {
			t.reserve, err = s.reserveFor(ctx, tx, profileID, route, wordsCall(t), t.day)
		}
		if err == nil && t.reserve.refused != nil {
			// "Explain differently" makes no call without the reserve, and the right stays.
			err = refusal(ctx, t.reserve.refused)
		}
		return t, err
	}
	var answer *v1.ExplainDifferentlyResponse
	switch {
	case admitted:
		answer, err = across(ctx, s, key, req, phases[telling, *v1.ExplainDifferentlyResponse]{
			Prepare: func(tx pgx.Tx, _ string) (telling, store.KeyTarget, error) {
				t, err := prepare(tx)
				return t, store.KeyTarget{ProfileID: profileID, AttemptID: t.h.row.ID}, err
			},
			Call: func(ctx context.Context, t telling) telling { return s.call(ctx, t, req.GetOwnKey().GetKey()) },
			Finish: func(s *Service, tx pgx.Tx, t telling) (*v1.ExplainDifferentlyResponse, store.KeyTarget, error) {
				return s.otherTold(ctx, tx, profileID, t)
			},
		})
	case req.GetOwnKey() == nil:
		// On platform AI no call goes without the admission, and the right stays.
		answer, err = rpc.Once(ctx, s.db, key, req, func(tx pgx.Tx, _ string) (*v1.ExplainDifferentlyResponse, store.KeyTarget, error) {
			if _, err := prepare(tx); err != nil {
				return nil, store.KeyTarget{}, err
			}
			return nil, store.KeyTarget{}, rpc.Refuse(ctx, connect.CodeFailedPrecondition, v1.Cause_CAUSE_NOT_ADMITTED)
		})
	default:
		// On the own key it is an outcome: the learner reads the same words, and
		// the right stays, since no call went.
		answer, err = rpc.Once(ctx, s.db, key, req, func(tx pgx.Tx, _ string) (*v1.ExplainDifferentlyResponse, store.KeyTarget, error) {
			t, err := prepare(tx)
			if err != nil {
				return nil, store.KeyTarget{}, err
			}
			return readAgain(profileID, t, &v1.Outcome{Cause: v1.Cause_CAUSE_NOT_ADMITTED})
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

// readAgain is the answer of "explain differently" of t that spends no right: the
// words the learner reads on the rung already, with the outcome o.
func readAgain(profileID string, t telling, o *v1.Outcome) (*v1.ExplainDifferentlyResponse, store.KeyTarget, error) {
	out := &v1.ExplainDifferentlyResponse{Words: t.read.Text, Outcome: o}
	return out, store.KeyTarget{ProfileID: profileID, AttemptID: t.h.row.ID, Response: noWords(out)}, nil
}

// noWords is what the record of a key holds of an answer of "explain
// differently": its outcome, and no words.
func noWords(answer *v1.ExplainDifferentlyResponse) []byte {
	// An answer of the contract always marshals.
	written, _ := proto.Marshal(&v1.ExplainDifferentlyResponse{Outcome: answer.GetOutcome()})
	return written
}

// otherAsked checks a request to explain the rung differently on the attempt h,
// before anything is called: the wrong answer it names, the rung when "More
// hint" raised it, and a rung where it was not asked for yet. It gives the words the learner reads on the rung, and, when
// the words are admitted, the call.
func (s *Service) otherAsked(ctx context.Context, tx pgx.Tx, h held, req *v1.ExplainDifferentlyRequest, route tutor.Route, admitted bool) (telling, error) {
	rung := rungOf(h.row)
	if err := named(ctx, h, req.WrongAnswers, true); err != nil {
		return telling{h: h}, err
	}
	if err := rungNamed(ctx, req.Rung, rung); err != nil {
		return telling{h: h}, err
	}
	t := telling{h: h, rung: rung, wrong: h.row.WrongAnswers, raised: h.row.RungsRaised}
	kept, found, err := store.RungOf(ctx, tx, req.GetProfileId(), h.row.ID, t.rung)
	switch {
	case err != nil:
		return t, err
	case found && kept.Explained:
		return t, rpc.Refuse(ctx, connect.CodeFailedPrecondition, v1.Cause_CAUSE_ALREADY_ASKED)
	}
	if t, err = spotted(ctx, tx, req.GetProfileId(), t); err != nil {
		return t, err
	}
	t.read = readWords(t, kept, found)
	if !admitted {
		return t, nil
	}
	return wordsCalled(ctx, tx, req.GetProfileId(), t, route, nil)
}

// readWords is the words the learner reads on the rung of t: those the attempt
// keeps, or its fallback text — on a task from paper, the rung of its ladder.
func readWords(t telling, kept store.Rung, found bool) store.Words {
	if found && kept.Words.Text != "" {
		return kept.Words
	}
	if p := t.paper; p != nil {
		return p.rung
	}
	return store.Words{Source: store.SourceFallback, Text: fallbackOf(t)}
}

// otherTold writes what came of "explain differently" of t, on the attempt held
// again, and answers it: the right on the rung is spent, since the call went,
// unless the own key closed the call, whose answer is the words read already. A
// request beside it that had the rung explained meanwhile takes the right, and
// this one is "already asked".
func (s *Service) otherTold(ctx context.Context, tx pgx.Tx, profileID string, t telling) (*v1.ExplainDifferentlyResponse, store.KeyTarget, error) {
	h, kept, found, err := s.heldAgain(ctx, tx, profileID, t)
	switch {
	case err != nil:
		return nil, store.KeyTarget{}, err
	case found && kept.Explained:
		return nil, store.KeyTarget{}, rpc.Refuse(ctx, connect.CodeFailedPrecondition, v1.Cause_CAUSE_ALREADY_ASKED)
	}
	t.read = readWords(t, kept, found)
	other, outcome := worded(ctx, t)
	if closedOwnKey(outcome) {
		return readAgain(profileID, t, outcome)
	}
	if outcome == nil && other.Text == t.read.Text {
		outcome = &v1.Outcome{Cause: v1.Cause_CAUSE_NO_OTHER_WORDS}
	}
	if err := store.ExplainRung(ctx, tx, profileID, h.row.ID, t.rung, t.read, other, s.clock()); err != nil {
		return nil, store.KeyTarget{}, err
	}
	answer := &v1.ExplainDifferentlyResponse{Words: other.Text, Outcome: outcome}
	return answer, store.KeyTarget{ProfileID: profileID, AttemptID: h.row.ID, Response: noWords(answer)}, nil
}

// correctPolicy is the version of the privacy policy from which the words after
// a correct answer go to a provider: the first that names what goes to AI for
// them — the key, the solution and the techniques of the task.
const correctPolicy = 3

// praising is a request for the words after a correct answer between the parts
// of its request: the attempt, the view of its package in the text language of
// the request, and its task in that language.
type praising struct {
	row     store.Attempt
	spoken  packages.Spoken
	task    formatv0.Task
	request tutor.CorrectRequest
	answer  tutor.CorrectAnswer
	// called says whether the words were called, between two transactions.
	called bool
	// day is the family day of the account on platform AI, and reserve what the
	// call took of its quota.
	day     quota.Day
	reserve reserve
}

// policyCovers says whether the words after a correct answer may go on the day
// of at, in UTC: on the stub always, since nothing reaches a provider; to a
// provider once the privacy policy in force on that day of the texts api serves
// is of version correctPolicy or later.
func (s *Service) policyCovers(at time.Time) bool {
	if s.stubbed {
		return true
	}
	version, ok := s.texts.On(at).Current(legal.PrivacyPolicy)
	return ok && version >= correctPolicy
}

// GetCorrectAnswerWords gives the tutor's words after a correct answer, once,
// on the attempt that the answer has just closed, while the profile has begun
// no other: an attempt closed otherwise, or open, one the profile left for
// another, and one whose words were given already get "no more words". The
// words are the model's praise and its question on the technique that helped,
// once they passed the leak check and the form check of tutor's words.Correct;
// words that fail a check, or a call that gives none, leave the answer without
// words, with the outcome of a call that gave none, and the right stays: a
// later request may ask again. The work goes when AI read the task, as the crop
// of a sheet, and only to the call. When the deployment admits the words and
// the privacy policy in force on the day covers them, the call runs between two
// transactions (across); otherwise the answer holds no words, with the
// outcome "not admitted", and nothing is spent. A repeat under the key gets the
// answer without words: the server keeps none.
func (a *AttemptService) GetCorrectAnswerWords(ctx context.Context, req *v1.GetCorrectAnswerWordsRequest) (*v1.GetCorrectAnswerWordsResponse, error) {
	s, err := a.s.load(ctx)
	if err != nil {
		return nil, err
	}
	category, err := s.learner(ctx, req.GetProfileId())
	if err != nil {
		return nil, err
	}
	if ctx, err = textAsked(ctx, req.GetTextLanguage(), "text_language"); err != nil {
		return nil, err
	}
	if err := ownKeySent(ctx, category, req.GetOwnKey()); err != nil {
		return nil, err
	}
	profileID := req.GetProfileId()
	key := rpc.Key{
		Method:   apiv1connect.AttemptServiceGetCorrectAnswerWordsProcedure,
		GoingFor: s.goingFor,
		Repeat: func(_ context.Context, _ pgx.Tx, record store.KeyRecord) (proto.Message, error) {
			answer := &v1.GetCorrectAnswerWordsResponse{}
			if err := proto.Unmarshal(record.Response, answer); err != nil {
				return nil, err
			}
			answer.Words, answer.Repeated = nil, true
			return answer, nil
		},
	}
	act := s.debugged(ctx, v1.DebugActionKind_DEBUG_ACTION_KIND_WORDS, req.GetAttemptId())
	defer act.End()
	route := routeOf(act, category, req.GetOwnKey())
	admitted := s.praiser.CorrectWords(category, req.GetOwnKey().GetProvider()) && s.policyCovers(s.clock())
	prepare := func(tx pgx.Tx) (praising, error) {
		p, err := s.praiseAsked(ctx, tx, req, route, admitted)
		if err == nil {
			p.day, err = s.familyDay(ctx, tx, route, req.ClockOffsetMinutes)
		}
		if err == nil && admitted {
			p.reserve, err = s.reserveFor(ctx, tx, profileID, route, tutor.CallCorrect, p.day)
		}
		return p, err
	}
	var answer *v1.GetCorrectAnswerWordsResponse
	if admitted {
		answer, err = across(ctx, s, key, req, phases[praising, *v1.GetCorrectAnswerWordsResponse]{
			Prepare: func(tx pgx.Tx, _ string) (praising, store.KeyTarget, error) {
				p, err := prepare(tx)
				return p, store.KeyTarget{ProfileID: profileID, AttemptID: p.row.ID}, err
			},
			Call: func(ctx context.Context, p praising) praising { return s.praise(ctx, p, req.GetOwnKey().GetKey()) },
			Finish: func(s *Service, tx pgx.Tx, p praising) (*v1.GetCorrectAnswerWordsResponse, store.KeyTarget, error) {
				return s.praised(ctx, tx, profileID, p)
			},
		})
	} else {
		answer, err = rpc.Once(ctx, s.db, key, req, func(tx pgx.Tx, _ string) (*v1.GetCorrectAnswerWordsResponse, store.KeyTarget, error) {
			p, err := prepare(tx)
			if err != nil {
				return nil, store.KeyTarget{}, err
			}
			// No model is admitted for the words, or the policy in force does not
			// cover them yet: no call, and nothing is spent.
			out := &v1.GetCorrectAnswerWordsResponse{Outcome: &v1.Outcome{Cause: v1.Cause_CAUSE_NOT_ADMITTED}}
			return out, store.KeyTarget{ProfileID: profileID, AttemptID: p.row.ID}, nil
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

// praiseAsked checks a request for the words after a correct answer on the
// attempt it names, held, before anything is called: an attempt the profile
// has, whose words may still be given, on a package the index knows, and the
// work, which goes when AI reads the task as a sheet, and only then, as its
// crop. When the words are admitted, it gives their call.
func (s *Service) praiseAsked(ctx context.Context, tx pgx.Tx, req *v1.GetCorrectAnswerWordsRequest, route tutor.Route, admitted bool) (praising, error) {
	profileID := req.GetProfileId()
	if !store.CanonicalID(req.GetAttemptId()) {
		return praising{}, store.ErrNotFound
	}
	row, err := store.HoldAttempt(ctx, tx, profileID, req.GetAttemptId())
	switch {
	case err != nil:
		return praising{}, err
	case row.Paper:
		// A task from paper has the Check's words after a correct answer.
		return praising{}, rpc.Refuse(ctx, connect.CodeFailedPrecondition, v1.Cause_CAUSE_NO_MORE_WORDS)
	}
	p := praising{row: row}
	if err := s.praisable(ctx, tx, profileID, row); err != nil {
		return p, err
	}
	pkg, ok := s.set.Packages[formatv0.Digest(row.PackageDigest)]
	if !ok {
		return p, errPackageUnknown
	}
	if p.spoken, err = spokenIn(ctx, pkg); err != nil {
		return p, err
	}
	if p.task, err = instanceAgain(p.spoken.View, formatv0.TaskID(row.TaskID), row.Instance); err != nil {
		return p, err
	}
	ai := sheetRead(p.task)
	if ai {
		// The correct answer of an option tapped had no work, and its words take none.
		tapped, err := optionAnswered(ctx, tx, profileID, p.task, row, lastOf)
		if err != nil {
			return p, err
		}
		ai = !tapped
	}
	var crop []byte
	if ai {
		crop = req.GetWork().GetSheet().GetCrop()
	}
	if ai != (req.GetWork() != nil) || (ai && !cropTaken(crop)) {
		return p, rpc.Malformed("work")
	}
	if !admitted {
		return p, nil
	}
	if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) < 2*finishReserve {
		return p, connect.NewError(connect.CodeDeadlineExceeded, "too little time to word the praise")
	}
	p.request, err = correctAsked(p.spoken, p.task, route, crop)
	return p, err
}

// praisable refuses the words after a correct answer on the attempt row, held,
// with "no more words": an attempt no correct answer closed, or open, one the
// profile has begun another after, one whose words were given already, and one
// whose task is stopped, of which nothing more is said.
func (s *Service) praisable(ctx context.Context, tx pgx.Tx, profileID string, row store.Attempt) error {
	last, err := store.LastAttempt(ctx, tx, profileID, row.ID)
	switch {
	case err != nil:
		return err
	case row.CloseReason == nil || *row.CloseReason != closeCorrect || !last || row.CorrectWordsGiven || s.stops.Has(row.ModuleID, row.TaskID):
		return rpc.Refuse(ctx, connect.CodeFailedPrecondition, v1.Cause_CAUSE_NO_MORE_WORDS)
	}
	return nil
}

// praise calls the words after a correct answer of p, when the quota holds the
// call, until finishReserve before the request's deadline; own is the value of
// the request's own key, for the stub. The crop goes no further than the call.
func (s *Service) praise(ctx context.Context, p praising, own string) praising {
	if p.reserve.refused != nil {
		return p
	}
	ctx, cancel := finishing(ctx)
	defer cancel()
	start := time.Now()
	p.answer, p.called = s.praiser.TellCorrectWords(ctx, p.request, own), true
	p.request.Crop = nil
	noteCall(ctx, p.answer.Outcome, time.Since(start))
	s.afterCall(ctx, p.reserve, p.answer.Outcome)
	return p
}

// praised answers what came of the words after a correct answer of p, on the
// attempt held again after the call: a request beside it that had the words
// given meanwhile, or a new attempt of the profile, leaves this one "no more
// words". Words that passed the checks are given, and the attempt records so;
// those that failed one go nowhere, and the request's line names the check. The
// record of the key holds no words.
func (s *Service) praised(ctx context.Context, tx pgx.Tx, profileID string, p praising) (*v1.GetCorrectAnswerWordsResponse, store.KeyTarget, error) {
	if p.called {
		row, err := store.HoldAttempt(ctx, tx, profileID, p.row.ID)
		if err == nil {
			err = s.praisable(ctx, tx, profileID, row)
		}
		if err != nil {
			return nil, store.KeyTarget{}, err
		}
	}
	answer := &v1.GetCorrectAnswerWordsResponse{}
	switch {
	case p.reserve.refused != nil:
		answer.Outcome = p.reserve.refused
	case p.answer.Outcome.Kind != tutor.Answered:
		answer.Outcome = outcomeOf(p.answer.Outcome, p.request.Route.AI)
	default:
		if check := turnedDown(p.spoken.Language, p.task, p.answer.Words, words.Correct); check != "" {
			rpc.NoteWordsCheck(ctx, check)
			break
		}
		if err := store.GiveCorrectWords(ctx, tx, profileID, p.row.ID); err != nil {
			return nil, store.KeyTarget{}, err
		}
		answer.Words = &p.answer.Words
	}
	// An answer of the contract always marshals.
	written, _ := proto.Marshal(&v1.GetCorrectAnswerWordsResponse{Outcome: answer.GetOutcome()})
	return answer, store.KeyTarget{ProfileID: profileID, AttemptID: p.row.ID, Response: written}, nil
}
