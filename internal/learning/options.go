package learning

import (
	"context"
	"math/rand/v2"
	"slices"

	"github.com/altnovatrail/module-kit/modulepackage"
	"github.com/altnovatrail/module-kit/observation"
	"github.com/altnovatrail/module-kit/verdict"
	v1 "github.com/altnovatrail/spec/contracts/novatrail/api/v1"
	observationv1 "github.com/altnovatrail/spec/contracts/novatrail/observation/v1"
	"github.com/altnovatrail/spec/types/formatv0"
	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/proto"

	"github.com/altnovatrail/api/internal/packages"
	"github.com/altnovatrail/api/internal/rpc"
	"github.com/altnovatrail/api/internal/store"
)

// fewestOptions is the fewest options left on the last answer: one is no
// choice.
const fewestOptions = 2

// optionsStream keeps the shuffle of the answer options apart from the other
// uses of an attempt's seed, so that the order says nothing of the instance;
// lastStream keeps the shuffle of the options left on the last answer apart
// from it, so that they stand in a new order.
const (
	optionsStream = 0x6f7074696f6e73
	lastStream    = 0x6c617374
)

// answerOptions is the options of the answer of task, an instance, in the order
// the attempt of seed shows them, the same at every read: those of
// packages.AnswerOptions, none on a task that has none.
func answerOptions(task formatv0.Task, seed uint64) []string {
	out := packages.AnswerOptions(task)
	r := rand.New(rand.NewPCG(seed, optionsStream))
	r.Shuffle(len(out), func(i, j int) { out[i], out[j] = out[j], out[i] })
	return out
}

// oneSlot is the one answer slot of task and its place, when it has exactly
// one.
func oneSlot(task formatv0.Task) (verdict.AnswerSlot, *observationv1.AnswerSlotPlace, bool) {
	slot, item, at, ok := packages.OneSlot(task)
	if !ok {
		return verdict.AnswerSlot{}, nil, false
	}
	return slot, placeOf(item, at), true
}

// tapped says whether the learner answers the task of pkg by a tap with no AI:
// its every slot is bound choice (byTap), or it is one sheet tutor reads whose
// every attempt shows answer options, which a program judges by the key. What
// the package says of a task never changes, so it is worked out once.
func (s *Service) tapped(pkg *modulepackage.Package, task formatv0.Task) bool {
	if byTap(task) {
		return true
	}
	if !sheetRead(task) {
		return false
	}
	if s.optioned == nil {
		return packages.HasAnswerOptions(pkg.View, task.ID)
	}
	key := optionedTask{pkg.Digest, task.ID}
	if known, ok := s.optioned.Load(key); ok {
		return known.(bool)
	}
	has := packages.HasAnswerOptions(pkg.View, task.ID)
	s.optioned.Store(key, has)
	return has
}

// optionedTask names a task of a package.
type optionedTask struct {
	digest formatv0.Digest
	task   formatv0.TaskID
}

// tapAlone says whether the answer of an attempt on task goes by a tap of its
// answer options alone, on a task that has them and whose slot AI reads: AI
// cannot read its sheet now, as readable tells, or the profile's setting says
// so. It is worked out at every read, and nothing keeps it.
func tapAlone(ctx context.Context, tx pgx.Tx, profileID string, task formatv0.Task, readable func() (bool, error)) (bool, error) {
	if byTap(task) || len(packages.AnswerOptions(task)) == 0 {
		return false, nil
	}
	if on, err := store.AnswersByTap(ctx, tx, profileID); err != nil || on {
		return on, err
	}
	reads, err := readable()
	return !reads && err == nil, err
}

// optionTapped is the value req taps of the answer options of the attempt h:
// a tap on the one answer slot of a task, not bound choice, with no work. Not
// such a request is false, for the other checks of a submission; one that taps
// more than once, another slot or a value that is none of the options is
// malformed — on the last answer, last, none of the options left.
func optionTapped(h held, req *v1.SubmitWorkRequest, last *v1.LastAnswer) (string, bool, error) {
	slot, place, ok := oneSlot(h.task)
	taps := req.GetTappedChoices()
	if !ok || slot.Binding == string(formatv0.AnswerSlotBindingChoice) || req.GetWork() != nil || len(taps) == 0 {
		return "", false, nil
	}
	tap := taps[0]
	if len(taps) != 1 || placeKey(tap.GetAnswerSlot()) != placeKey(place) ||
		!slices.Contains(shownOptions(h, last), tap.GetValue()) {
		return "", false, rpc.Malformed("tapped_choices")
	}
	return tap.GetValue(), true, nil
}

// shownOptions is the answer options the attempt h shows, in the text language
// of the request: on the last answer, last, the options left; else all of them.
func shownOptions(h held, last *v1.LastAnswer) []string {
	if last != nil {
		return last.GetAnswerOptions()
	}
	return h.saidAll(answerOptions(h.task, h.row.Seed))
}

// lastAnswerOf is the last answer of the profile's attempt h, when it is on it:
// the one its first wrong option tapped gave, which that submission's answer
// keeps, in the text language of the request. None on a task with no answer
// options, and before that tap.
func lastAnswerOf(ctx context.Context, tx pgx.Tx, profileID string, h held) (*v1.LastAnswer, error) {
	if h.row.WrongAnswers == 0 || len(answerOptions(h.task, h.row.Seed)) == 0 {
		return nil, nil
	}
	answers, err := store.Answers(ctx, tx, profileID, h.row.ID)
	if err != nil {
		return nil, err
	}
	for _, a := range answers {
		answer := &v1.SubmitWorkResponse{}
		if proto.Unmarshal(a.Answer, answer) == nil && answer.GetLastAnswer() != nil {
			return h.lastSaid(answer.GetLastAnswer()), nil
		}
	}
	return nil, nil
}

// optionOf is the option of the answer options of its attempt that the
// submission out tapped: an option of a task not bound choice, or the one tap
// of the one slot bound choice of a task whose options are its own. None for
// a Check of what AI reads, and on a task with no answer options.
func optionOf(h held, out sending) (string, bool) {
	if out.option != nil {
		return *out.option, true
	}
	if len(out.tapped) == 1 && len(answerOptions(h.task, h.row.Seed)) > 0 {
		return out.tapped[0].Value, true
	}
	return "", false
}

// leftOf is what a wrong option tapped first leaves the attempt h, in the text
// language of the request: the options but that one, in a new order its seed
// shuffles, the same at every read and in every language; none when fewer than
// two would be left, and the answers are used up then.
func leftOf(h held, wrong string) []string {
	var left []string
	for _, o := range h.saidAll(answerOptions(h.task, h.row.Seed)) {
		if o != wrong {
			left = append(left, o)
		}
	}
	if len(left) < fewestOptions {
		return nil
	}
	r := rand.New(rand.NewPCG(h.row.Seed, lastStream))
	r.Shuffle(len(left), func(i, j int) { left[i], left[j] = left[j], left[i] })
	return left
}

// verdictsOf is the verdicts of the submission out on task, which the learner
// reads in language, where a decimal may stand with a comma: of an option
// tapped, by the key as the value of the one answer slot; else of the options
// tapped of the slots bound choice and of what AI read, joined.
func verdictsOf(ctx context.Context, language formatv0.LanguageTag, task formatv0.Task, joined *observationv1.Observation, out sending) ([]verdict.ItemVerdict, error) {
	if out.option == nil {
		return observation.VerdictsIn(ctx, task.Items, language, joined, out.tapped)
	}
	v, err := verdict.OfItemIn(ctx, task.Items[0], language, []*string{out.option})
	return []verdict.ItemVerdict{v}, err
}

// optionAnswered says whether the submission of the attempt row, on task, that
// picks finds in its answers was an option of its answer options tapped: one on
// a task that has them, which kept no observation, as only a tap keeps none of
// a task whose one slot AI reads and gives a verdict.
func optionAnswered(ctx context.Context, tx pgx.Tx, profileID string, task formatv0.Task, row store.Attempt, picks func([]store.Answer) (store.Answer, bool)) (bool, error) {
	if len(answerOptions(task, row.Seed)) == 0 {
		return false, nil
	}
	answers, err := store.Answers(ctx, tx, profileID, row.ID)
	if err != nil {
		return false, err
	}
	a, ok := picks(answers)
	return ok && !a.Observed, nil
}

// wrongOf picks the submission whose wrong answer brought the attempt to wrong
// wrong answers: the first whose answer counts them, as only a wrong answer
// raises the count.
func wrongOf(wrong int) func([]store.Answer) (store.Answer, bool) {
	return func(answers []store.Answer) (store.Answer, bool) {
		for _, a := range answers {
			answer := &v1.SubmitWorkResponse{}
			if proto.Unmarshal(a.Answer, answer) == nil && answer.GetWrongAnswers() == int32(wrong) {
				return a, true
			}
		}
		return store.Answer{}, false
	}
}

// lastOf picks the last submission: of an attempt closed correct, the correct
// one.
func lastOf(answers []store.Answer) (store.Answer, bool) {
	if len(answers) == 0 {
		return store.Answer{}, false
	}
	return answers[len(answers)-1], true
}
