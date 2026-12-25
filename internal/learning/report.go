package learning

import (
	"cmp"
	"context"
	"errors"
	"unicode/utf8"

	"connectrpc.com/connect/v2"
	v1 "github.com/altnovatrail/spec/contracts/novatrail/api/v1"
	"github.com/altnovatrail/spec/contracts/novatrail/api/v1/apiv1connect"
	"github.com/altnovatrail/spec/types/formatv0"
	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/altnovatrail/api/internal/rpc"
	"github.com/altnovatrail/api/internal/store"
)

// The bounds of a report, as the contract's ReportProblemRequest sets them: the
// words of the reply as app showed them, those of the portrait's letter — its
// paragraphs and books —, and what the person wrote, in code points.
const (
	maxReportWords = 4000
	maxLetterWords = 8000
	maxReportText  = 1000
)

// replies and kinds are the reply reported on and the kind of the problem, as
// the schema keeps them.
var (
	replies = map[v1.TutorReply]string{
		v1.TutorReply_TUTOR_REPLY_RUNG:                  "rung",
		v1.TutorReply_TUTOR_REPLY_EXPLAINED_DIFFERENTLY: "explained_differently",
		v1.TutorReply_TUTOR_REPLY_CORRECT_ANSWER:        "correct_answer",
		v1.TutorReply_TUTOR_REPLY_OPENING:               "opening",
		v1.TutorReply_TUTOR_REPLY_ANSWER:                "answer",
		v1.TutorReply_TUTOR_REPLY_CHECK:                 "check",
		v1.TutorReply_TUTOR_REPLY_PORTRAIT_LETTER:       "portrait_letter",
	}
	kinds = map[v1.ProblemKind]string{
		v1.ProblemKind_PROBLEM_KIND_WRONG:       "wrong",
		v1.ProblemKind_PROBLEM_KIND_UNCLEAR:     "unclear",
		v1.ProblemKind_PROBLEM_KIND_NOT_FOR_AGE: "not_for_age",
		v1.ProblemKind_PROBLEM_KIND_HARMFUL:     "harmful",
		v1.ProblemKind_PROBLEM_KIND_PERSONAL:    "personal",
		v1.ProblemKind_PROBLEM_KIND_OTHER:       "other",
	}
)

// ReportProblem records an adult's report of a problem with a reply of the
// tutor, on an attempt of the profile, open or closed, or with the profile's
// portrait's letter, which the operator reads by a command of api and reviews
// in 3 days. It keeps the words and the text as they were written, nothing of
// the work or the letter beyond them, and outlives the deletion of the profile
// and the account to its term, without their IDs. Neither a consent that waits
// nor an age to give again refuses it. A repeat under its key is the same
// report. The replies "opening", "answer" and "check" are of a task from paper alone: on
// an attempt of a module they are invalid_argument. A report of the letter
// names no attempt, and an attempt it names is invalid_argument; at a profile
// with no letter it is not found; who reports it is letterReporter's.
func (a *AttemptService) ReportProblem(ctx context.Context, req *v1.ReportProblemRequest) (*v1.ReportProblemResponse, error) {
	reply, ok := replies[req.GetReply()]
	if !ok {
		return nil, rpc.Malformed("reply")
	}
	kind, ok := kinds[req.GetKind()]
	if !ok {
		return nil, rpc.Malformed("kind")
	}
	r := store.Report{AttemptID: req.GetAttemptId(), Reply: reply, Words: req.GetWords(), Kind: kind, Text: req.GetText()}
	switch withRung := reply == "rung" || reply == "explained_differently"; {
	case withRung && (req.GetRung() < 1 || req.GetRung() > 3):
		return nil, rpc.Malformed("rung")
	case withRung:
		rung := int16(req.GetRung())
		r.Rung = &rung
	case req.GetRung() != 0:
		return nil, rpc.Malformed("rung")
	}
	letter := reply == "portrait_letter"
	maxWords := maxReportWords
	if letter {
		maxWords = maxLetterWords
	}
	if n := utf8.RuneCountInString(req.GetWords()); n < 1 || n > maxWords || !utf8.ValidString(req.GetWords()) {
		return nil, rpc.Malformed("words")
	}
	if utf8.RuneCountInString(req.GetText()) > maxReportText || !utf8.ValidString(req.GetText()) {
		return nil, rpc.Malformed("text")
	}
	s, err := a.s.load(ctx)
	if err != nil {
		return nil, err
	}
	profileID := req.GetProfileId()
	switch {
	case letter && req.GetAttemptId() != "":
		return nil, rpc.Malformed("attempt_id")
	case !letter && !store.CanonicalID(req.GetAttemptId()):
		return nil, refused(ctx, store.ErrNotFound)
	}
	answer, err := rpc.Once(ctx, s.db, rpc.Key{Method: apiv1connect.AttemptServiceReportProblemProcedure}, req,
		func(tx pgx.Tx, accountID string) (*v1.ReportProblemResponse, store.KeyTarget, error) {
			if letter {
				if err := letterReporter(ctx, tx, req.GetAction(), profileID); err != nil {
					return nil, store.KeyTarget{}, err
				}
				// A report names words that were read, and a profile with no letter has none.
				if _, has, err := store.LetterOf(ctx, tx, profileID); err != nil || !has {
					return nil, store.KeyTarget{}, cmp.Or(err, error(store.ErrNotFound))
				}
			} else {
				// The opening question, the answer to a question and a Check's words are a task
				// from paper's alone.
				_, _, err := store.AttemptTask(ctx, tx, profileID, req.GetAttemptId())
				switch {
				case err == nil && (reply == "opening" || reply == "answer" || reply == "check"):
					return nil, store.KeyTarget{}, rpc.Malformed("reply")
				case err != nil && !errors.Is(err, store.ErrPaper):
					return nil, store.KeyTarget{}, err
				}
			}
			r.CreatedAt = s.clock()
			id, err := store.WriteReport(ctx, tx, accountID, profileID, r)
			if err != nil {
				return nil, store.KeyTarget{}, err
			}
			return &v1.ReportProblemResponse{ReportId: id, ReviewBy: timestamppb.New(r.CreatedAt.Add(store.ReviewWithin))},
				store.KeyTarget{ProfileID: profileID}, nil
		})
	if err != nil {
		return nil, refused(ctx, err)
	}
	return answer, nil
}

// letterReporter lets through who reports a problem with the portrait's letter
// of the profile, read in q: an adult's action at any profile of the account,
// or a learning action at a profile of the category adult, the adult learner's
// own. A learning action at a profile of another category is permission_denied
// with no Refusal, though it reads the letter: a child tells a grown-up of a
// letter that seems wrong, and the adult reports it. An action of neither the
// checks before the handler refuse, and no report waits for the consent.
func letterReporter(ctx context.Context, q store.Querier, action v1.Action, profileID string) error {
	caller, _ := rpc.CallerFrom(ctx)
	l, err := store.LearnerOf(ctx, q, caller.AccountID, profileID)
	if err != nil {
		return refused(ctx, err)
	}
	if action == v1.Action_ACTION_LEARNING && formatv0.AgeCategory(l.AgeCategory) != formatv0.AgeCategoryAdult {
		return connect.NewError(connect.CodePermissionDenied, "")
	}
	return nil
}
