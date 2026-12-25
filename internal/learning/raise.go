package learning

import (
	"context"

	"connectrpc.com/connect/v2"
	v1 "github.com/altnovatrail/spec/contracts/novatrail/api/v1"
	"github.com/altnovatrail/spec/contracts/novatrail/api/v1/apiv1connect"
	"github.com/altnovatrail/tutor"
	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/proto"

	"github.com/altnovatrail/api/internal/rpc"
	"github.com/altnovatrail/api/internal/store"
)

// RaiseRung is "More hint": the words of the next rung with no new wrong
// answer, which raises the rung the request names, the attempt's, by one, up to
// the last of its ladder; the wrong answers and the outcome stay, and the
// attempt counts the rung raised for its evidence. The raised rung speaks of
// the answer slot of the rung before it. A task from paper gives the next rung
// of the ladder its latest Check gave, with no AI (paperRaise). A task of a
// module words it by one call of AI, as GetRungWords does, with the work of the
// last submission when the request sends it, and then with the line marker
// under "Show where", between two transactions (rpc.Across); on platform AI a
// quota that does not hold the call refuses, and the rung stays. A call that
// gives no words still raises the rung, with its fallback text and the outcome.
// Where no model may word it, on either route — none is admitted, or the
// account's tariff has no caps on platform AI —, no call is made, and
// the attempt goes to the last rung at once, with its fallback text, the
// simpler case, and that outcome: without AI the rungs between say again what
// the learner reads. A work that no model is admitted to read beside the words
// stays out of the call. A repeat under the key gets the
// words the attempt keeps, with no AI and no marks.
func (a *AttemptService) RaiseRung(ctx context.Context, req *v1.RaiseRungRequest) (*v1.RaiseRungResponse, error) {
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
		Method:   apiv1connect.AttemptServiceRaiseRungProcedure,
		GoingFor: s.goingFor,
		Repeat: func(ctx context.Context, tx pgx.Tx, record store.KeyRecord) (proto.Message, error) {
			answer := &v1.RaiseRungResponse{}
			if err := proto.Unmarshal(record.Response, answer); err != nil {
				return nil, err
			}
			words, err := s.raisedKept(ctx, tx, profileID, attemptID, answer.GetRung())
			answer.Words, answer.Repeated = words, true
			return answer, err
		},
	}
	_, paper, known := s.attemptOf(ctx, profileID, attemptID)
	if paper {
		answer, err := s.paperRaise(ctx, req, key)
		if err != nil {
			return nil, refused(ctx, err)
		}
		return answer, nil
	}
	act := s.debugged(ctx, v1.DebugActionKind_DEBUG_ACTION_KIND_WORDS, attemptID)
	defer act.End()
	route := routeOf(act, category, req.GetOwnKey())
	withWork := known && req.GetWork() != nil
	admitted := s.teller.Words(withWork, category, req.GetOwnKey().GetProvider())
	if withWork && !admitted {
		withWork = false
		admitted = s.teller.Words(false, category, req.GetOwnKey().GetProvider())
	}
	prepare := func(tx pgx.Tx) (telling, error) {
		h, err := s.holdAny(ctx, tx, profileID, attemptID, s.clock())
		if err != nil {
			return telling{}, err
		}
		t, err := s.raiseAsked(ctx, tx, h, req, route, admitted, withWork)
		if err == nil {
			t.day, err = s.familyDay(ctx, tx, route, req.ClockOffsetMinutes)
		}
		if err == nil && admitted {
			t.reserve, err = s.reserveFor(ctx, tx, profileID, route, wordsCall(t), t.day)
		}
		switch refused := t.reserve.refused; {
		case err != nil || refused == nil:
			return t, err
		case refused.GetCause() == v1.Cause_CAUSE_NOT_ADMITTED:
			// No next day opens a tariff with no caps: the last rung, with no call,
			// as where no model is admitted.
			last, err := s.raiseAsked(ctx, tx, h, req, route, false, false)
			last.day, last.reserve = t.day, t.reserve
			return last, err
		}
		// No call goes without the reserve, and the rung stays.
		return t, refusal(ctx, t.reserve.refused)
	}
	var answer *v1.RaiseRungResponse
	switch {
	case admitted:
		answer, err = rpc.Across(ctx, s.db, key, req, rpc.Phases[telling, *v1.RaiseRungResponse]{
			Prepare: func(tx pgx.Tx, _ string) (telling, store.KeyTarget, error) {
				t, err := prepare(tx)
				return t, store.KeyTarget{ProfileID: profileID, AttemptID: t.h.row.ID}, err
			},
			Call: func(ctx context.Context, t telling) telling { return s.call(ctx, t, req.GetOwnKey().GetKey()) },
			Finish: func(tx pgx.Tx, t telling) (*v1.RaiseRungResponse, store.KeyTarget, error) {
				return s.raiseTold(ctx, tx, profileID, t)
			},
		})
	default:
		answer, err = rpc.Once(ctx, s.db, key, req, func(tx pgx.Tx, _ string) (*v1.RaiseRungResponse, store.KeyTarget, error) {
			t, err := prepare(tx)
			if err != nil {
				return nil, store.KeyTarget{}, err
			}
			return s.raiseTold(ctx, tx, profileID, t)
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

// raisable checks "More hint" on the attempt h, whose ladder ends at last, for
// the rung the request names, and gives the attempt's rung now: no wrong answer
// yet has no rung, a rung that is not the attempt's is "not current" with the
// attempt's, and the last rung has no more words.
func raisable(ctx context.Context, h held, named int32, last int) (int, error) {
	if h.row.WrongAnswers == 0 {
		return 0, rpc.Refuse(ctx, connect.CodeFailedPrecondition, v1.Cause_CAUSE_NO_RUNG)
	}
	rung := rungOf(h.row)
	if int(named) != rung {
		return rung, notCurrentRung(ctx, rung)
	}
	if rung >= last {
		return rung, rpc.Refuse(ctx, connect.CodeFailedPrecondition, v1.Cause_CAUSE_NO_MORE_WORDS)
	}
	return rung, nil
}

// raiseAsked checks "More hint" on the attempt h of a task of a module before
// anything is called (raisable), and the work of the last submission, the
// strokes on the sheet of a task of any kind, as its crop. The next rung, the last
// when the words are not admitted, speaks of the answer slot of the rung before
// it. When the words are admitted, it gives their call, with the crop when
// withWork; when not, the answer "not admitted" that takes its place.
func (s *Service) raiseAsked(ctx context.Context, tx pgx.Tx, h held, req *v1.RaiseRungRequest, route tutor.Route, admitted, withWork bool) (telling, error) {
	rung, err := raisable(ctx, h, req.GetRung(), lastRung)
	t := telling{h: h, rung: rung + 1, wrong: h.row.WrongAnswers, raised: h.row.RungsRaised}
	if err != nil {
		return t, err
	}
	if !admitted {
		t.rung, t.answer = lastRung, tutor.WordsAnswer{Outcome: tutor.Outcome{Kind: tutor.NotAdmitted}}
	}
	var crop []byte
	if work := req.GetWork(); work != nil {
		if crop = work.GetSheet().GetCrop(); !cropTaken(crop) {
			return t, rpc.Malformed("work")
		}
	}
	if !withWork {
		crop = nil
	}
	if t.at, err = spotOf(ctx, tx, req.GetProfileId(), h, rung); err != nil || !admitted {
		return t, err
	}
	return wordsCalled(ctx, tx, req.GetProfileId(), t, route, crop)
}

// raiseTold writes what came of "More hint" of t and answers it, on the
// attempt held again after a call (heldAgain): the rung raised, and its words,
// those that came or its fallback text, with the outcome of a call that gave
// none, and the line marker of words that came with the work. The rung stays
// raised when the own key closed the call, and its words may be asked for again
// (keepRung). The record of the key holds no words: a repeat reads those the
// attempt keeps, or the fallback text.
func (s *Service) raiseTold(ctx context.Context, tx pgx.Tx, profileID string, t telling) (*v1.RaiseRungResponse, store.KeyTarget, error) {
	kept, found, again := store.Rung{}, false, t.h
	if t.called {
		var err error
		if again, kept, found, err = s.heldAgain(ctx, tx, profileID, t); err != nil {
			return nil, store.KeyTarget{}, err
		}
	}
	if err := store.RaiseRung(ctx, tx, profileID, t.h.row.ID, t.rung-rungOf(t.h.row)); err != nil {
		return nil, store.KeyTarget{}, err
	}
	var answer *v1.RaiseRungResponse
	if found {
		said, err := keptSaid(ctx, tx, profileID, again, t.rung, kept)
		if err != nil {
			return nil, store.KeyTarget{}, err
		}
		answer = &v1.RaiseRungResponse{Rung: int32(t.rung), Words: said, LastRung: lastRung, Repeated: true}
	} else {
		words, outcome := worded(ctx, t)
		if err := keepRung(ctx, tx, profileID, t, words, outcome); err != nil {
			return nil, store.KeyTarget{}, err
		}
		marks, err := modelMarks(ctx, tx, profileID, t, words)
		if err != nil {
			return nil, store.KeyTarget{}, err
		}
		answer = &v1.RaiseRungResponse{Rung: int32(t.rung), Words: words.Text, LastRung: lastRung, Marks: marks, Outcome: outcome}
	}
	// An answer of the contract always marshals.
	written, _ := proto.Marshal(&v1.RaiseRungResponse{Rung: answer.GetRung(), LastRung: answer.GetLastRung(), Outcome: answer.GetOutcome()})
	return answer, store.KeyTarget{ProfileID: profileID, AttemptID: t.h.row.ID, Response: written}, nil
}

// paperRaise is "More hint" on a task from paper, with no call of AI and no
// work, under the request's idempotency key: the next rung of the ladder the
// latest Check gave, which the attempt keeps as given, with the line marker
// under the box of the first mistake of the Check (paperMarks).
func (s *Service) paperRaise(ctx context.Context, req *v1.RaiseRungRequest, key rpc.Key) (*v1.RaiseRungResponse, error) {
	profileID := req.GetProfileId()
	return rpc.Once(ctx, s.db, key, req, func(tx pgx.Tx, _ string) (*v1.RaiseRungResponse, store.KeyTarget, error) {
		h, err := s.holdAny(ctx, tx, profileID, req.GetAttemptId(), s.clock())
		if err != nil {
			return nil, store.KeyTarget{}, err
		}
		target := store.KeyTarget{ProfileID: profileID, AttemptID: h.row.ID}
		check, err := keptCheck(h.row)
		if err != nil {
			return nil, target, err
		}
		last := ladderLast(check)
		if _, err := raisable(ctx, h, req.GetRung(), last); err != nil {
			return nil, target, err
		}
		if err := store.RaiseRung(ctx, tx, profileID, h.row.ID, 1); err != nil {
			return nil, target, err
		}
		h.row.RungsRaised++
		rung, words, kept, found, err := paperRung(ctx, tx, profileID, h)
		if err != nil {
			return nil, target, err
		}
		answer := &v1.RaiseRungResponse{Rung: int32(rung), Words: kept.Current().Text, LastRung: int32(last), Repeated: true}
		if !found {
			if err := store.WriteRung(ctx, tx, profileID, h.row.ID, rung, words); err != nil {
				return nil, target, err
			}
			answer = &v1.RaiseRungResponse{Rung: int32(rung), Words: words.Text, LastRung: int32(last)}
			if answer.Marks, err = paperMarks(ctx, tx, profileID, h, words); err != nil {
				return nil, target, err
			}
		}
		// An answer of the contract always marshals; the record keeps no words.
		target.Response, _ = proto.Marshal(&v1.RaiseRungResponse{Rung: answer.GetRung(), LastRung: answer.GetLastRung()})
		return answer, target, nil
	})
}

// raisedKept is the words of the rung "More hint" raised to, held in tx: what a
// repeat gets, while the attempt is open and the rung is still its rung.
func (s *Service) raisedKept(ctx context.Context, tx pgx.Tx, profileID, attemptID string, rung int32) (string, error) {
	h, err := s.holdAny(ctx, tx, profileID, attemptID, s.clock())
	if refusal, ok := rpc.Kept(err); ok {
		// The close is the next request's to write: a repeat answers from the record.
		return "", refusal
	}
	if err != nil {
		return "", err
	}
	if err := rungNamed(ctx, &rung, rungOf(h.row)); err != nil {
		return "", err
	}
	hint, _, err := rungHint(ctx, tx, profileID, h)
	return hint.GetWords(), err
}
