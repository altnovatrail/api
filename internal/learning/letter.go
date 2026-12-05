package learning

import (
	"context"
	"slices"
	"time"

	"connectrpc.com/connect/v2"
	v1 "github.com/altnovatrail/spec/contracts/novatrail/api/v1"
	"github.com/altnovatrail/spec/contracts/novatrail/api/v1/apiv1connect"
	"github.com/altnovatrail/spec/types/admissionv0"
	"github.com/altnovatrail/spec/types/formatv0"
	"github.com/altnovatrail/tutor"
	"github.com/altnovatrail/tutor/words"
	"github.com/jackc/pgx/v5"
	"golang.org/x/text/language"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/altnovatrail/api/internal/consentage"
	"github.com/altnovatrail/api/internal/langtag"
	"github.com/altnovatrail/api/internal/quota"
	"github.com/altnovatrail/api/internal/rpc"
	"github.com/altnovatrail/api/internal/store"
)

// The threshold of a portrait: a letter is written once the profile is older
// than the window of the indicators and the window has this many tasks that a
// letter counts, the attempts the indicators count as answered.
const portraitTasks = 10

// letterWriter writes the portrait's letter, as the gate of admission does
// through tutor: whether it is admitted for a learner, by its kind of call,
// CallLetter, and the call. own is as wordsTeller has it.
type letterWriter interface {
	Letter(category formatv0.AgeCategory, ownKeyProvider string) bool
	WriteLetter(ctx context.Context, r tutor.LetterRequest, own string) tutor.LetterAnswer
}

// letterReader is who reads or writes the portrait's letter of a profile, by
// the rights of letterLearner: an adult's action with can_view, which the
// checks before the handler hold, or a learning action at a profile of the
// category adult alone. A profile whose consent is not confirmed, or whose age
// is to be given again, is refused for a learning action and for a write; an
// adult's reading gets the cause instead, as the first reason no letter may be
// written.
func (s *Service) letterReader(ctx context.Context, action v1.Action, profileID string, writes bool) (formatv0.AgeCategory, v1.Cause, error) {
	l, err := letterLearner(ctx, s.db, action, profileID)
	if err != nil {
		return "", 0, err
	}
	category := formatv0.AgeCategory(l.AgeCategory)
	var cause v1.Cause
	switch {
	case !l.Consented:
		cause = v1.Cause_CAUSE_NO_CONSENT
	case consentage.Spec().AskAgain(l.AgeCategory, l.Applied, l.Country, time.Now()):
		cause = v1.Cause_CAUSE_AGE_NEEDED
	}
	if cause != v1.Cause_CAUSE_UNSPECIFIED && (writes || action == v1.Action_ACTION_LEARNING) {
		return "", 0, rpc.Refuse(ctx, connect.CodeFailedPrecondition, cause)
	}
	return category, cause, nil
}

// letterLearner is the learner of the profile whose portrait's letter a
// request of action reads, writes or reports, read in q, by its rights: an adult's action
// at any profile of the account, a learning action at a profile of the
// category adult alone, which at another profile is permission_denied with no
// Refusal. An action of neither the checks before the handler refuse. Its
// consent it leaves to the caller.
func letterLearner(ctx context.Context, q store.Querier, action v1.Action, profileID string) (store.Learner, error) {
	caller, _ := rpc.CallerFrom(ctx)
	l, err := store.LearnerOf(ctx, q, caller.AccountID, profileID)
	if err != nil {
		return store.Learner{}, refused(ctx, err)
	}
	if action == v1.Action_ACTION_LEARNING && formatv0.AgeCategory(l.AgeCategory) != formatv0.AgeCategoryAdult {
		return store.Learner{}, connect.NewError(connect.CodePermissionDenied, "")
	}
	return l, nil
}

// letterState is where a profile's letter stands at a moment by a time zone:
// its last letter, whether it has one; whether the profile has a portrait —
// older than the window of the indicators, with portraitTasks answered in it —;
// whether the letter of the month is due — none, or the last written before
// the first day of the month —; whether a task a letter counts closed after the
// last letter, and whether the last was written that day.
type letterState struct {
	letter                           store.Letter
	has, portrait, due, newer, today bool
}

// letterStateOf reads where the profile's letter stands at now by zone, in tx.
func (s *Service) letterStateOf(ctx context.Context, tx pgx.Tx, profileID string, now time.Time, zone *time.Location) (letterState, error) {
	var st letterState
	var err error
	if st.letter, st.has, err = store.LetterOf(ctx, tx, profileID); err != nil {
		return letterState{}, err
	}
	created, err := store.ProfileCreated(ctx, tx, profileID)
	if err != nil {
		return letterState{}, err
	}
	win := windowOf(now, zone, created)
	if win.older {
		practice, err := store.PracticeOf(ctx, tx, profileID, win.start, win.end)
		if err != nil {
			return letterState{}, err
		}
		st.portrait = s.practised(practice, win.start, win.end, zone).GetAnsweredAttempts() >= portraitTasks
	}
	year, month, day := now.In(zone).Date()
	st.due = !st.has || st.letter.WrittenAt.Before(time.Date(year, month, 1, 0, 0, 0, 0, zone))
	if !st.has {
		return st, nil
	}
	st.today = !st.letter.WrittenAt.Before(time.Date(year, month, day, 0, 0, 0, 0, zone))
	after, err := store.AnsweredAfter(ctx, tx, profileID, st.letter.WrittenAt)
	if err != nil {
		return letterState{}, err
	}
	st.newer = slices.ContainsFunc(after, func(p store.Practice) bool { return s.model.Reads(p.PackageDigest, p.Journaled) })
	return st, nil
}

// refreshClosed is why "Refresh" is closed beside a letter of st, but for the
// AI: no task a letter counts closed after it, then one written that day; none
// while the letter is due or the profile has none.
func refreshClosed(st letterState) v1.Cause {
	switch {
	case !st.has || st.due:
		return v1.Cause_CAUSE_UNSPECIFIED
	case !st.newer:
		return v1.Cause_CAUSE_NO_NEW_TASKS
	case st.today:
		return v1.Cause_CAUSE_LETTER_TODAY
	}
	return v1.Cause_CAUSE_UNSPECIFIED
}

// GetPortraitLetter is the profile's last letter, whether the letter of the
// month is due, and why no letter may be written now, the first that holds:
// the consent or the age, at an adult's reading; no portrait yet; the AI
// closed to the profile on the route the request names — not admitted, and on
// platform AI the limit of the provider or the quota of the day, with when the
// next family day begins, which it reads as the reserve of the letter would
// take it —; and beside a letter not due, no new task since, then a letter
// written today. It reads in one read-only snapshot and writes nothing, and the
// time zone goes nowhere but to the count of the month and the day.
func (p *ProgressService) GetPortraitLetter(ctx context.Context, req *v1.GetPortraitLetterRequest) (*v1.GetPortraitLetterResponse, error) {
	s := p.s
	zone, err := timeZone(req.GetTimeZone())
	if err != nil {
		return nil, err
	}
	profileID := req.GetProfileId()
	category, consent, err := s.letterReader(ctx, req.GetAction(), profileID, false)
	if err != nil {
		return nil, err
	}
	provider := req.GetOwnKeyProvider()
	if err := ownKeyFits(ctx, category, provider != ""); err != nil {
		return nil, err
	}
	answer := &v1.GetPortraitLetterResponse{}
	err = pgx.BeginTxFunc(ctx, s.db, snapshot, func(tx pgx.Tx) error {
		now := s.clock()
		st, err := s.letterStateOf(ctx, tx, profileID, now, zone)
		if err != nil {
			return err
		}
		if st.has {
			answer.Letter = letterProto(st.letter)
		}
		answer.Closed = consent
		if answer.Closed == v1.Cause_CAUSE_UNSPECIFIED && !st.portrait {
			answer.Closed = v1.Cause_CAUSE_NO_PORTRAIT
		}
		if answer.Closed == v1.Cause_CAUSE_UNSPECIFIED {
			closed, err := s.letterAIClosed(ctx, tx, profileID, category, provider, now)
			if err != nil {
				return err
			}
			answer.Closed, answer.NextFamilyDay = closed.GetCause(), closed.GetNextFamilyDay()
		}
		if answer.Closed == v1.Cause_CAUSE_UNSPECIFIED {
			answer.Closed = refreshClosed(st)
		}
		answer.Due = st.due && answer.Closed == v1.Cause_CAUSE_UNSPECIFIED
		return nil
	})
	if err != nil {
		return nil, refused(ctx, err)
	}
	return answer, nil
}

// letterAIClosed is why the AI is closed to the letter of the profile, of
// category, on the route of the own key of provider, or of platform AI when it
// names none, read in q at now, writing nothing: not admitted; and on platform
// AI the limit of its provider, or a quota of the day that does not hold the
// letter's reserve, as reserveFor would refuse it. None while it is open.
func (s *Service) letterAIClosed(ctx context.Context, q store.Querier, profileID string, category formatv0.AgeCategory,
	provider string, now time.Time) (*v1.Outcome, error) {
	if !s.letters.Letter(category, provider) {
		return &v1.Outcome{Cause: v1.Cause_CAUSE_NOT_ADMITTED}, nil
	}
	if provider != "" {
		return nil, nil
	}
	route := tutor.Route{AI: admissionv0.AiRoutePlatformAi, Category: admissionv0.AgeCategory(category)}
	return s.closedTo(ctx, q, profileID, quota.Reserve(tutor.CallLetter, s.price(tutor.CallLetter, route)), now)
}

// lettering is a request to write the portrait's letter between the parts of
// its request: the answer with no call — the month's letter written already,
// or the AI closed or the request refused before any call —; or the call, the
// letter it read before it, the moment it was asked at, and what came of it.
type lettering struct {
	ready   *v1.WritePortraitLetterResponse
	letter  *store.Letter
	request tutor.LetterRequest
	at      time.Time
	tasks   int
	day     quota.Day
	reserve reserve
	answer  tutor.LetterAnswer
}

// readyWith is the answer with no call: the letter of st, with the outcome,
// when there is one.
func readyWith(st letterState, outcome *v1.Outcome) *v1.WritePortraitLetterResponse {
	answer := &v1.WritePortraitLetterResponse{Outcome: outcome}
	if st.has {
		answer.Letter = letterProto(st.letter)
	}
	return answer
}

// WritePortraitLetter writes the portrait's letter: the month's, which the
// answer is with no AI when the month by the request's time zone has one
// already, or "Refresh", while the profile has a letter, a task a letter counts
// closed after it, and none was written that day. The profile needs a
// portrait. The causes but those of AI refuse it; the AI closed — not admitted,
// the limit of its provider or the quota of the day — and a call that gave no
// letter are an outcome, with the last letter standing, and spend nothing but
// what a call that went cost. tutor checks the request before the quota is
// reserved: one it refuses calls nothing and spends nothing, an outcome "AI
// failure". The call runs between two transactions (rpc.Across); a letter
// written in its place meanwhile — another device's of the month — stays and is
// the answer. A repeat under the key gets the profile's letter as it stands and
// the outcome the record keeps, with no AI: the record keeps no letter.
func (p *ProgressService) WritePortraitLetter(ctx context.Context, req *v1.WritePortraitLetterRequest) (*v1.WritePortraitLetterResponse, error) {
	s := p.s
	zone, err := timeZone(req.GetTimeZone())
	if err != nil {
		return nil, err
	}
	occasion := req.GetOccasion()
	if occasion != v1.LetterOccasion_LETTER_OCCASION_MONTH && occasion != v1.LetterOccasion_LETTER_OCCASION_REFRESH {
		return nil, rpc.Malformed("occasion")
	}
	if tag := req.GetLanguage(); tag != "" && !langtag.WellFormed(tag) {
		return nil, rpc.Malformed("language")
	}
	profileID := req.GetProfileId()
	category, _, err := s.letterReader(ctx, req.GetAction(), profileID, true)
	if err != nil {
		return nil, err
	}
	if err := ownKeySent(ctx, category, req.GetOwnKey()); err != nil {
		return nil, err
	}
	key := rpc.Key{
		Method:   apiv1connect.ProgressServiceWritePortraitLetterProcedure,
		GoingFor: s.goingFor,
		Repeat: func(ctx context.Context, tx pgx.Tx, record store.KeyRecord) (proto.Message, error) {
			answer := &v1.WritePortraitLetterResponse{}
			if err := proto.Unmarshal(record.Response, answer); err != nil {
				return nil, err
			}
			l, has, err := store.LetterOf(ctx, tx, profileID)
			if err != nil {
				return nil, err
			}
			if has {
				answer.Letter = letterProto(l)
			}
			answer.Repeated = true
			return answer, nil
		},
	}
	act := s.debugged(ctx, v1.DebugActionKind_DEBUG_ACTION_KIND_LETTER, "")
	defer act.End()
	route := routeOf(act, category, req.GetOwnKey())
	admitted := s.letters.Letter(category, req.GetOwnKey().GetProvider())
	answer, err := rpc.Across(ctx, s.db, key, req, rpc.Phases[lettering, *v1.WritePortraitLetterResponse]{
		Prepare: func(tx pgx.Tx, _ string) (lettering, store.KeyTarget, error) {
			l, err := s.letterAsked(ctx, tx, req, category, zone, route, admitted)
			return l, store.KeyTarget{ProfileID: profileID}, err
		},
		Call: func(ctx context.Context, l lettering) lettering {
			return s.writeLetter(ctx, l, req.GetOwnKey().GetKey())
		},
		Finish: func(tx pgx.Tx, l lettering) (*v1.WritePortraitLetterResponse, store.KeyTarget, error) {
			return s.letterWritten(ctx, tx, profileID, l)
		},
	})
	if err != nil {
		return nil, refused(ctx, err)
	}
	if c := answer.GetOutcome().GetCause(); c != v1.Cause_CAUSE_UNSPECIFIED {
		rpc.NoteOutcome(ctx, c)
	}
	return answer, nil
}

// letterAsked checks a request to write the letter in tx, before anything is
// called, and gives its call, or the answer with none: the month's letter
// written already; then no portrait, and on "Refresh" no letter, no new task
// since it and one written today, each a refusal; then the AI not admitted;
// the request tutor refuses; and the quota of the day, which the call reserves.
func (s *Service) letterAsked(ctx context.Context, tx pgx.Tx, req *v1.WritePortraitLetterRequest, category formatv0.AgeCategory,
	zone *time.Location, route tutor.Route, admitted bool) (lettering, error) {
	profileID := req.GetProfileId()
	now := s.clock()
	st, err := s.letterStateOf(ctx, tx, profileID, now, zone)
	if err != nil {
		return lettering{}, err
	}
	refresh := req.GetOccasion() == v1.LetterOccasion_LETTER_OCCASION_REFRESH
	switch {
	case !refresh && st.has && !st.due:
		return lettering{ready: readyWith(st, nil)}, nil
	case !st.portrait:
		return lettering{}, rpc.Refuse(ctx, connect.CodeFailedPrecondition, v1.Cause_CAUSE_NO_PORTRAIT)
	case refresh && !st.has:
		return lettering{}, rpc.Refuse(ctx, connect.CodeNotFound, v1.Cause_CAUSE_NOT_FOUND)
	case refresh && !st.newer:
		return lettering{}, rpc.Refuse(ctx, connect.CodeFailedPrecondition, v1.Cause_CAUSE_NO_NEW_TASKS)
	case refresh && st.today:
		return lettering{}, rpc.Refuse(ctx, connect.CodeFailedPrecondition, v1.Cause_CAUSE_LETTER_TODAY)
	case !admitted:
		return lettering{ready: readyWith(st, &v1.Outcome{Cause: v1.Cause_CAUSE_NOT_ADMITTED})}, nil
	}
	if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) < 2*finishReserve {
		return lettering{}, connect.NewError(connect.CodeDeadlineExceeded, "too little time to write the letter")
	}
	l := lettering{at: now}
	if st.has {
		l.letter = &st.letter
	}
	language, err := s.letterLanguage(ctx, tx, profileID, req.GetLanguage())
	if err != nil {
		return lettering{}, err
	}
	got, err := s.portraitOf(ctx, tx, profileID, category, now, zone)
	if err != nil {
		return lettering{}, err
	}
	l.tasks = int(got.answer.GetCurrent().GetAnsweredAttempts())
	if l.request, err = s.letterRequestOf(ctx, tx, profileID, category, got, now, language, route); err != nil {
		return lettering{}, err
	}
	if err := l.request.Check(); err != nil {
		// What tutor would refuse before any call is no call: nothing is spent.
		rpc.NoteFailure(ctx, err)
		return lettering{ready: readyWith(st, &v1.Outcome{Cause: v1.Cause_CAUSE_AI_FAILURE})}, nil
	}
	if l.day, err = s.familyDay(ctx, tx, route, req.ClockOffsetMinutes); err != nil {
		return lettering{}, err
	}
	if l.reserve, err = s.reserveFor(ctx, tx, profileID, route, tutor.CallLetter, l.day); err != nil {
		return lettering{}, err
	}
	if l.reserve.refused != nil {
		l.ready = readyWith(st, l.reserve.refused)
	}
	return l, nil
}

// letterLanguage is the language a letter is written in, by the tag the
// request names, or, with none, the profile's interface_language, else
// English: the tag as it is when its language is one tutor writes a letter in
// and the tag one tutor reads — a known tag the checks of words read —, its
// language alone when the tag is not, and English when the language is not.
func (s *Service) letterLanguage(ctx context.Context, tx pgx.Tx, profileID, tag string) (string, error) {
	if tag == "" {
		var err error
		if tag, _, err = store.PaperWordsOf(ctx, tx, profileID); err != nil {
			return "", err
		}
	}
	base := baseLanguage(tag)
	switch _, err := language.Parse(tag); {
	case !slices.Contains(tutor.LetterLanguages(), base):
		return "en", nil
	case err != nil || !words.Readable(tag):
		return base, nil
	}
	return tag, nil
}

// writeLetter calls the letter of l, when it has no answer ready, until
// finishReserve before the request's deadline; own is the value of the
// request's own key, for the stub.
func (s *Service) writeLetter(ctx context.Context, l lettering, own string) lettering {
	if l.ready != nil {
		return l
	}
	ctx, cancel := finishing(ctx)
	defer cancel()
	start := time.Now()
	l.answer = s.letters.WriteLetter(ctx, l.request, own)
	noteCall(ctx, l.answer.Outcome, time.Since(start))
	s.afterCall(ctx, l.reserve, l.answer.Outcome)
	return l
}

// letterWritten answers what came of the letter of l, in tx: the letter
// written replaces the one it was asked beside, unless another was written in
// its place meanwhile, which stays and is the answer; a call that gave none
// answers its outcome beside the letter as it stands. The record of the key
// holds the outcome alone.
func (s *Service) letterWritten(ctx context.Context, tx pgx.Tx, profileID string, l lettering) (*v1.WritePortraitLetterResponse, store.KeyTarget, error) {
	answer := l.ready
	if answer == nil {
		answer = &v1.WritePortraitLetterResponse{}
		wrote := false
		if l.answer.Outcome.Kind == tutor.Answered {
			written := letterOf(l)
			var basedOn *time.Time
			if l.letter != nil {
				basedOn = &l.letter.WrittenAt
			}
			var err error
			if wrote, err = store.ReplaceLetter(ctx, tx, profileID, basedOn, written); err != nil {
				return nil, store.KeyTarget{}, err
			}
			if wrote {
				answer.Letter = letterProto(written)
			}
		} else {
			answer.Outcome = outcomeOf(l.answer.Outcome, l.request.Route.AI)
		}
		if !wrote {
			stands, has, err := store.LetterOf(ctx, tx, profileID)
			if err != nil {
				return nil, store.KeyTarget{}, err
			}
			if has {
				answer.Letter = letterProto(stands)
			}
		}
	}
	// An answer of the contract always marshals.
	written, _ := proto.Marshal(&v1.WritePortraitLetterResponse{Outcome: answer.GetOutcome()})
	return answer, store.KeyTarget{ProfileID: profileID, Response: written}, nil
}

// letterOf is the letter the call of l wrote, as api keeps it.
func letterOf(l lettering) store.Letter {
	out := store.Letter{HardSkill: l.answer.HardSkill, WrittenAt: l.at, Language: l.request.Language, TaskCount: l.tasks,
		EssayCount: l.request.Essays}
	for _, para := range l.answer.Paragraphs {
		pieces := make([]store.LetterPiece, 0, len(para))
		for _, pc := range para {
			pieces = append(pieces, store.LetterPiece(pc))
		}
		out.Paragraphs = append(out.Paragraphs, pieces)
	}
	for _, b := range l.answer.Books {
		out.Books = append(out.Books, store.LetterBook(b))
	}
	return out
}

// letterProto is a letter as the contract gives it.
func letterProto(l store.Letter) *v1.PortraitLetter {
	out := &v1.PortraitLetter{HardSkill: l.HardSkill, WrittenAt: timestamppb.New(l.WrittenAt), TaskCount: int32(l.TaskCount),
		EssayCount: int32(l.EssayCount), Language: l.Language}
	for _, para := range l.Paragraphs {
		p := &v1.LetterParagraph{}
		for _, pc := range para {
			piece := &v1.LetterPiece{Text: pc.Text}
			switch {
			case pc.Skill != "":
				piece.Name = &v1.LetterPiece_Skill{Skill: pc.Skill}
			case pc.Area != "":
				piece.Name = &v1.LetterPiece_Area{Area: pc.Area}
			}
			p.Pieces = append(p.Pieces, piece)
		}
		out.Paragraphs = append(out.Paragraphs, p)
	}
	for _, b := range l.Books {
		out.Books = append(out.Books, &v1.LetterBook{ModuleId: b.Module, Title: b.Title, Author: b.Author, Why: b.Why})
	}
	return out
}
