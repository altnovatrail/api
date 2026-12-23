package learning_test

import (
	"bytes"
	"context"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	v1 "github.com/altnovatrail/spec/contracts/novatrail/api/v1"
	"github.com/altnovatrail/tutor"
	"github.com/google/uuid"

	"github.com/altnovatrail/api/internal/config"
	"github.com/altnovatrail/api/internal/learning"
	"github.com/altnovatrail/api/internal/packages/packagestest"
	"github.com/altnovatrail/api/internal/quota"
)

// familyDayOf is the offset and the end of the day the account keeps.
func (w *world) familyDayOf(t *testing.T, accountID string) (*int32, *time.Time) {
	t.Helper()
	var offset *int32
	var end *time.Time
	if err := w.pool.QueryRow(t.Context(), `SELECT utc_offset_minutes, day_ends_at FROM accounts WHERE id = $1`, accountID).
		Scan(&offset, &end); err != nil {
		t.Fatal(err)
	}
	return offset, end
}

// A request on platform AI that sends the offset of its device's clock gives
// the account its family day by it, which ends at a midnight of that clock; a
// request by an own key keeps nothing of its offset, and no line of the log
// names an offset.
func TestARequestOnPlatformAIGivesTheAccountItsFamilyDay(t *testing.T) {
	t.Parallel()

	ts := &tellers{}
	w := newWordsWorld(t, ts, nil)
	l := w.learner(t)
	ts.say("Which of the two numbers has more tens?", nil)
	trapped := []*v1.TappedChoice{tap(1, 1, "12"), tap(2, 1, "30")}

	own := w.begin(t, l, l.adult, "pairs").GetAttemptId()
	w.wrongs(t, l, l.adult, own, trapped)
	wrong, east := int32(1), int32(120)
	if _, err := w.attempts.GetRungWords(l.ctx, &v1.GetRungWordsRequest{ProfileId: l.adult, AttemptId: own,
		IdempotencyKey: uuid.NewString(), WrongAnswers: &wrong, OwnKey: &v1.OwnKey{Provider: "anthropic", Key: "k"},
		ClockOffsetMinutes: &east}); err != nil {
		t.Fatal(err)
	}
	if offset, end := w.familyDayOf(t, l.accountID); offset != nil || end != nil {
		t.Errorf("a request by an own key kept %v, %v", offset, end)
	}

	a := w.begin(t, l, l.child, "pairs").GetAttemptId()
	w.wrongs(t, l, l.child, a, trapped)
	west := int32(-300)
	if _, err := w.attempts.GetRungWords(l.ctx, &v1.GetRungWordsRequest{ProfileId: l.child, AttemptId: a,
		IdempotencyKey: uuid.NewString(), WrongAnswers: &wrong, ClockOffsetMinutes: &west}); err != nil {
		t.Fatal(err)
	}
	offset, end := w.familyDayOf(t, l.accountID)
	if offset == nil || *offset != west || end == nil || !end.After(w.clock.now()) || end.Add(-5*time.Hour).UTC().Hour() != 0 {
		t.Errorf("the account keeps %v, %v; want −300 and a midnight at −5 h ahead", offset, end)
	}
	if log := w.log.String(); strings.Contains(log, "offset") || strings.Contains(log, "-300") {
		t.Errorf("the log names an offset: %s", log)
	}
}

// expected is the price every call of a quota world is expected to cost.
const expected quota.Micro = 20_000

// newQuotaWorld is the world whose words are ts and whose handwriting rs reads,
// admitted for every learner, where every call costs the price expected.
func newQuotaWorld(t *testing.T, ts *tellers, rs *readers) *world {
	t.Helper()
	return writtenWorld(t, gate(t, adultFacts, config.RungAuthor), []learning.Option{learning.WithWords(ts.tell),
		learning.WithReader(rs.read), learning.WithPrice(func(tutor.Call, tutor.Route) tutor.CallPrice {
			return tutor.CallPrice{ExpectedUSD: expected.Dollars(), Expected: true}
		})})
}

// counted is what the counters of the quota hold, of the profile and of the
// account, over every day.
func (w *world) counted(t *testing.T, accountID, profileID string) (profile, account quota.Counter) {
	t.Helper()
	for _, read := range []struct {
		sql  string
		id   string
		into *quota.Counter
	}{
		{`SELECT coalesce(sum(spent_micro_usd), 0), coalesce(sum(reserved_micro_usd), 0) FROM profile_quota WHERE profile_id = $1`, profileID, &profile},
		{`SELECT coalesce(sum(spent_micro_usd), 0), coalesce(sum(reserved_micro_usd), 0) FROM account_quota WHERE account_id = $1`, accountID, &account},
	} {
		if err := w.pool.QueryRow(t.Context(), read.sql, read.id).Scan(&read.into.Spent, &read.into.Reserved); err != nil {
			t.Fatal(err)
		}
	}
	return profile, account
}

// stopped is the profile's counter once the server is done with a request its
// client called off under key: the client's call ends as the context goes, the
// server's handler a moment later, which settles the reserve and frees the key.
// It fails the test if that takes more than five seconds.
func (w *world) stopped(t *testing.T, accountID, profileID, key string) quota.Counter {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		profile, _ := w.counted(t, accountID, profileID)
		var going int
		if err := w.pool.QueryRow(t.Context(), `SELECT count(*) FROM idempotency_keys WHERE key = $1 AND response IS NULL`, key).Scan(&going); err != nil {
			t.Fatal(err)
		}
		if (profile.Reserved == 0 && going == 0) || time.Now().After(deadline) {
			return profile
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// spend gives the account a family day that holds now, with spent on its
// counter, as the requests of the day would have: the day it gives.
func (w *world) spend(t *testing.T, accountID string, spent quota.Micro) quota.Day {
	t.Helper()
	now := w.clock.now().UTC().Truncate(time.Microsecond)
	day := quota.Day{Start: now.Add(-time.Hour), End: now.Add(23 * time.Hour)}
	w.exec(t, `UPDATE accounts SET utc_offset_minutes = 0, day_starts_at = $2, day_ends_at = $3 WHERE id = $1`, accountID, day.Start, day.End)
	w.exec(t, `INSERT INTO account_quota (account_id, day_start, day_end, spent_micro_usd) VALUES ($1, $2, $3, $4)
		ON CONFLICT (account_id, day_start) DO UPDATE SET spent_micro_usd = EXCLUDED.spent_micro_usd`, accountID, day.Start, day.End, int64(spent))
	return day
}

// A call of platform AI reserves its expected price on the counters of the
// profile and the account before it goes, and settles it after by what it cost:
// an exact record its price, one at its worst the reserve, none at all the
// reserve, and no call — the admission refused it — nothing. The line of each
// model's usage says what it cost and whether that is its whole bill.
func TestACallReservesItsPriceAndSettlesWhatItCost(t *testing.T) {
	t.Parallel()

	ts, rs := &tellers{}, &readers{}
	w := newQuotaWorld(t, ts, rs)
	l := w.learner(t)
	trapped := []*v1.TappedChoice{tap(1, 1, "12"), tap(2, 1, "30")}
	opus := tutor.Usage{Provider: "anthropic", Model: "claude-opus-5-5", InputTokens: 2300, OutputTokens: 400}
	exact, worst := opus, opus
	exact.Billed, exact.Priced, exact.USD = true, true, 0.0151
	worst.Priced, worst.USD = true, 0.68
	var spent quota.Micro
	for _, tc := range []struct {
		name    string
		outcome tutor.Outcome
		cost    quota.Micro
	}{
		{"an exact record", tutor.Outcome{Kind: tutor.Answered, Usage: []tutor.Usage{exact}}, 15_100},
		{"a record at its worst", tutor.Outcome{Kind: tutor.Failed, Usage: []tutor.Usage{worst}}, expected},
		{"no record at all", tutor.Outcome{Kind: tutor.Failed}, expected},
		{"no call", tutor.Outcome{Kind: tutor.NotAdmitted}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var during quota.Counter
			ts.mu.Lock()
			ts.next = func(context.Context, tutor.WordsRequest) tutor.WordsAnswer {
				during, _ = w.counted(t, l.accountID, l.child)
				return tutor.WordsAnswer{Question: "Which of the two numbers has more tens?", Outcome: tc.outcome}
			}
			ts.mu.Unlock()
			a := w.begin(t, l, l.child, "pairs").GetAttemptId()
			w.wrongs(t, l, l.child, a, trapped)
			if _, err := w.rungWords(l, l.child, a, 1); err != nil {
				t.Fatal(err)
			}
			if during != (quota.Counter{Spent: spent, Reserved: expected}) {
				t.Errorf("the profile's counter during the call = %+v, want the reserve of $0.02", during)
			}
			spent += tc.cost
			profile, account := w.counted(t, l.accountID, l.child)
			if profile != (quota.Counter{Spent: spent}) || account != profile {
				t.Errorf("the counters after = %+v, %+v; want %d spent and nothing in reserve", profile, account, spent)
			}
		})
	}
	if log := w.log.String(); !strings.Contains(log, `"cost_micro_usd":15100,"billed":true`) ||
		!strings.Contains(log, `"cost_micro_usd":680000,"billed":false`) {
		t.Errorf("the log = %s, want each model's cost and whether it is its bill", log)
	}
}

// The words of a rung and "explain differently" reserve by tutor's kind of
// call, by the request they send: the words of a handwriting sheet, with its
// crop, the words with the work; of a task a tap checks, with no work, the hint
// without it, as "explain differently" is.
func TestTheWordsReserveByTheirKindOfCall(t *testing.T) {
	t.Parallel()

	ts, rs := &tellers{}, &readers{}
	ts.say("Which of the two numbers has more tens?", nil)
	rs.give(answered(read("6"), read("6")))
	var mu sync.Mutex
	var priced []tutor.Call
	w := worldOf(t, gate(t, adultFacts, config.RungAuthor), []learning.Option{learning.WithWords(ts.tell),
		learning.WithReader(rs.read), learning.WithPrice(func(call tutor.Call, _ tutor.Route) tutor.CallPrice {
			mu.Lock()
			defer mu.Unlock()
			priced = append(priced, call)
			return tutor.CallPrice{ExpectedUSD: expected.Dollars(), Expected: true}
		})})
	l := w.learner(t)
	png, wrong := crop(t), int32(1)
	sheetTask := w.begin(t, l, l.adult, "apples").GetAttemptId()
	if _, err := w.attempts.SubmitWork(l.ctx, &v1.SubmitWorkRequest{ProfileId: l.adult, AttemptId: sheetTask,
		IdempotencyKey: uuid.NewString(), Work: sheet(png)}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.attempts.GetRungWords(l.ctx, &v1.GetRungWordsRequest{ProfileId: l.adult, AttemptId: sheetTask,
		IdempotencyKey: uuid.NewString(), WrongAnswers: &wrong, Work: sheet(png)}); err != nil {
		t.Fatal(err)
	}
	a := w.begin(t, l, l.child, "pairs").GetAttemptId()
	w.wrongs(t, l, l.child, a, []*v1.TappedChoice{tap(1, 1, "12"), tap(2, 1, "30")})
	if _, err := w.rungWords(l, l.child, a, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := w.explain(l, l.child, a, 1); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if want := []tutor.Call{tutor.CallSheet, tutor.CallWords, tutor.CallHint, tutor.CallHint}; !slices.Equal(priced, want) {
		t.Errorf("the calls reserved by %v, want %v", priced, want)
	}
}

// A reading by two readers reserves both together and settles the sum of
// their records; when one reader was refused, the record of the one that
// answered alone.
func TestAReadingSettlesTheReadersThatAnswered(t *testing.T) {
	t.Parallel()

	ts, rs := &tellers{}, &readers{}
	w := newQuotaWorld(t, ts, rs)
	l := w.learner(t)
	both := answered(read("6"), read("6"))
	both.Outcome.Usage[0].Billed, both.Outcome.Usage[0].Priced, both.Outcome.Usage[0].USD = true, true, 0.0083
	both.Outcome.Usage[1].Billed, both.Outcome.Usage[1].Priced, both.Outcome.Usage[1].USD = true, true, 0.0003
	one := tutor.SheetRead{Outcome: tutor.Outcome{Kind: tutor.LimitReached, Usage: both.Outcome.Usage[:1]}}
	var spent quota.Micro
	for _, tc := range []struct {
		read tutor.SheetRead
		cost quota.Micro
	}{{both, 8600}, {one, 8300}} {
		rs.give(tc.read)
		a := w.begin(t, l, l.adult, "apples").GetAttemptId()
		if _, err := w.attempts.SubmitWork(l.ctx, &v1.SubmitWorkRequest{ProfileId: l.adult, AttemptId: a,
			IdempotencyKey: uuid.NewString(), Work: sheet(crop(t))}); err != nil {
			t.Fatal(err)
		}
		spent += tc.cost
		if profile, account := w.counted(t, l.accountID, l.adult); profile != (quota.Counter{Spent: spent}) || account != profile {
			t.Errorf("the counters = %+v, %+v; want %d spent", profile, account, spent)
		}
	}
}

// A quota spent makes no call: the reading leaves its slots unchecked with the
// outcome "quota" and when the next family day begins, and the wrong answers do
// not grow; the words of a rung are its fallback text with the same outcome;
// and "explain differently" is refused so, and its right stays for the next
// day. Each is a line of its own in the log, with the cap it met and no ID.
func TestASpentQuotaMakesNoCall(t *testing.T) {
	t.Parallel()

	ts, rs := &tellers{}, &readers{}
	w := newQuotaWorld(t, ts, rs)
	l := w.learner(t)
	ts.say("Which of the two numbers has more tens?", nil)
	trapped := []*v1.TappedChoice{tap(1, 1, "12"), tap(2, 1, "30")}
	// The attempt of handwriting begins with room for a typical task, and waits
	// once the quota is spent.
	sheetAttempt := w.begin(t, l, l.adult, "apples").GetAttemptId()
	day := w.spend(t, l.accountID, 3_000_000)
	calls := ts.count()

	rs.give(answered(read("7"), read("7")))
	res, err := w.attempts.SubmitWork(l.ctx, &v1.SubmitWorkRequest{ProfileId: l.adult, AttemptId: sheetAttempt,
		IdempotencyKey: uuid.NewString(), Work: sheet(crop(t))})
	if err != nil {
		t.Fatal(err)
	}
	if res.GetOutcome().GetCause() != v1.Cause_CAUSE_QUOTA || !res.GetOutcome().GetNextFamilyDay().AsTime().Equal(day.End) ||
		res.GetWrongAnswers() != 0 || res.GetSolved() != nil || res.GetItems()[0].GetAnswerSlots()[0].GetVerdict() != "unchecked" || rs.count() != 0 {
		t.Errorf("a reading on a spent quota = %v, read %d times; want unchecked, the quota and the next day", res, rs.count())
	}

	b := w.begin(t, l, l.child, "pairs").GetAttemptId()
	w.wrongs(t, l, l.child, b, trapped)
	words, err := w.rungWords(l, l.child, b, 1)
	if err != nil || words.GetWords() != trapText || words.GetOutcome().GetCause() != v1.Cause_CAUSE_QUOTA ||
		!words.GetOutcome().GetNextFamilyDay().AsTime().Equal(day.End) || ts.count() != calls {
		t.Errorf("the words on a spent quota = %v (%v); want the fallback text, the quota and the next day, and no call", words, err)
	}

	_, err = w.explain(l, l.child, b, 1)
	refusal := refusedAs(t, err, connect.CodeResourceExhausted, v1.Cause_CAUSE_QUOTA)
	if !refusal.GetNextFamilyDay().AsTime().Equal(day.End) || ts.count() != calls {
		t.Errorf("explain differently on a spent quota = %v, %v; want the quota and the next day, and no call", err, refusal)
	}
	_, err = w.raise(l, l.child, b, 1, nil, uuid.NewString())
	refusedAs(t, err, connect.CodeResourceExhausted, v1.Cause_CAUSE_QUOTA)
	if w.raised(t, b) != 0 || ts.count() != calls {
		t.Errorf("More hint on a spent quota raised %d rungs with %d calls, want the rung kept and no call", w.raised(t, b), ts.count()-calls)
	}
	if log := w.log.String(); strings.Count(log, `"message":"quota_exhausted"`) != 4 || !strings.Contains(log, `"quota_cap":"account"`) ||
		strings.Contains(log, l.accountID) || strings.Contains(log, l.child) {
		t.Errorf("the log = %s, want four lines of the quota spent, with the cap and no ID", log)
	}

	// A new task of handwriting does not begin; the engine gives what a tap checks.
	_, err = w.learning.BeginAttempt(l.ctx, &v1.BeginAttemptRequest{ProfileId: l.adult, IdempotencyKey: uuid.NewString(),
		Start: &v1.BeginAttemptRequest_PreviousAttemptId{PreviousAttemptId: sheetAttempt}})
	if r := refusedAs(t, err, connect.CodeResourceExhausted, v1.Cause_CAUSE_QUOTA); !r.GetNextFamilyDay().AsTime().Equal(day.End) {
		t.Errorf("the beginning's refusal = %v, want the next day", r)
	}
	if open, err := w.learning.GetOpenAttempt(l.ctx, &v1.GetOpenAttemptRequest{ProfileId: l.adult, AttemptId: sheetAttempt}); err != nil || open == nil {
		t.Errorf("the attempt that waits = %v (%v), want it open", open, err)
	}
	choice, err := w.learning.ChooseNext(l.ctx, &v1.ChooseNextRequest{ProfileId: l.adult, IdempotencyKey: uuid.NewString()})
	var limited bool
	if err == nil {
		err = w.pool.QueryRow(t.Context(), `SELECT pool_limited FROM engine_choices WHERE profile_id = $1 ORDER BY chosen_at DESC LIMIT 1`, l.adult).Scan(&limited)
	}
	if err != nil || !limited || choice.GetChoice().GetKind() == v1.ChoiceKind_CHOICE_KIND_UNSPECIFIED {
		t.Errorf("the choice on a spent quota = %v (%v), limited %v; want a pool of taps", choice, err, limited)
	}

	// The next day the right is there still.
	w.exec(t, `UPDATE account_quota SET spent_micro_usd = 0 WHERE account_id = $1`, l.accountID)
	if other, err := w.explain(l, l.child, b, 1); err != nil || ts.count() != calls+1 || other.GetWords() == "" {
		t.Errorf("explain differently with the quota back = %v (%v), called %d times", other, err, ts.count()-calls)
	}
}

// An own key spends no quota; a repeat under the key reserves nothing again;
// and an account whose tariff has no caps has platform AI closed: "not
// admitted", with no next day.
func TestAnOwnKeyARepeatAndNoTariff(t *testing.T) {
	t.Parallel()

	ts, rs := &tellers{}, &readers{}
	w := newQuotaWorld(t, ts, rs)
	l := w.learner(t)
	ts.give(tutor.WordsAnswer{Question: "Which of the two numbers has more tens?", Outcome: tutor.Outcome{Kind: tutor.Answered,
		Usage: []tutor.Usage{{Provider: "anthropic", Model: "claude-opus-5-5", Billed: true, Priced: true, USD: 0.015}}}})
	trapped := []*v1.TappedChoice{tap(1, 1, "12"), tap(2, 1, "30")}

	a := w.begin(t, l, l.adult, "pairs").GetAttemptId()
	w.wrongs(t, l, l.adult, a, trapped)
	wrong := int32(1)
	if _, err := w.attempts.GetRungWords(l.ctx, &v1.GetRungWordsRequest{ProfileId: l.adult, AttemptId: a,
		IdempotencyKey: uuid.NewString(), WrongAnswers: &wrong, OwnKey: &v1.OwnKey{Provider: "anthropic", Key: "k"}}); err != nil {
		t.Fatal(err)
	}
	if profile, account := w.counted(t, l.accountID, l.adult); profile != (quota.Counter{}) || account != profile {
		t.Errorf("an own key spent %+v, %+v", profile, account)
	}

	b := w.begin(t, l, l.child, "pairs").GetAttemptId()
	w.wrongs(t, l, l.child, b, trapped)
	req := &v1.GetRungWordsRequest{ProfileId: l.child, AttemptId: b, IdempotencyKey: uuid.NewString(), WrongAnswers: &wrong}
	for range 2 {
		if _, err := w.attempts.GetRungWords(l.ctx, req); err != nil {
			t.Fatal(err)
		}
	}
	if profile, _ := w.counted(t, l.accountID, l.child); profile != (quota.Counter{Spent: 15_000}) {
		t.Errorf("a request and its repeat spent %+v, want one call", profile)
	}

	w.exec(t, `UPDATE accounts SET tariff = NULL WHERE id = $1`, l.accountID)
	start := w.begin(t, l, l.child, "pairs")
	c := start.GetAttemptId()
	if !start.GetWordsNotAdmitted() || !w.startOf(t, l, l.child, c, "").GetWordsNotAdmitted() {
		t.Error("the words are open to an account with no tariff")
	}
	w.wrongs(t, l, l.child, c, trapped)
	words, err := w.rungWords(l, l.child, c, 1)
	if err != nil || words.GetOutcome().GetCause() != v1.Cause_CAUSE_NOT_ADMITTED || words.GetOutcome().GetNextFamilyDay() != nil {
		t.Errorf("the words of an account with no tariff = %v (%v); want not admitted", words, err)
	}
	// "More hint" gives the last rung at once, as where no model is admitted.
	calls := ts.count()
	last, err := w.raise(l, l.child, c, 1, nil, uuid.NewString())
	if err != nil || last.GetRung() != 3 || last.GetWords() == "" || last.GetOutcome().GetCause() != v1.Cause_CAUSE_NOT_ADMITTED || ts.count() != calls {
		t.Errorf("More hint of an account with no tariff = %v (%v); want the last rung, not admitted, and no call", last, err)
	}
	if !strings.Contains(w.log.String(), `"quota_cap":"tariff"`) {
		t.Error("the log does not say the tariff had no caps")
	}
	_, err = w.learning.BeginAttempt(l.ctx, &v1.BeginAttemptRequest{ProfileId: l.adult, IdempotencyKey: uuid.NewString(),
		Start: &v1.BeginAttemptRequest_ChoiceId{ChoiceId: w.choice(t, l.adult, "apples")}})
	refusedAs(t, err, connect.CodeFailedPrecondition, v1.Cause_CAUSE_NOT_ADMITTED)
}

// The tariff of dev-check opens platform AI off a deployment, and deployed it is
// a tariff with no caps: the words are the fallback text "not admitted", and a
// new task of handwriting is refused so.
func TestTheTariffOfDevCheckIsClosedDeployed(t *testing.T) {
	t.Parallel()

	trapped := []*v1.TappedChoice{tap(1, 1, "12"), tap(2, 1, "30")}
	for _, deployed := range []bool{false, true} {
		ts, rs := &tellers{}, &readers{}
		opts := []learning.Option{learning.WithWords(ts.tell), learning.WithReader(rs.read),
			learning.WithPrice(func(tutor.Call, tutor.Route) tutor.CallPrice {
				return tutor.CallPrice{ExpectedUSD: expected.Dollars(), Expected: true}
			})}
		if !deployed {
			opts = append(opts, learning.OffDeployment())
		}
		w := writtenWorld(t, gate(t, adultFacts, config.RungAuthor), opts)
		l := w.learner(t)
		w.exec(t, `UPDATE accounts SET tariff = $2 WHERE id = $1`, l.accountID, quota.DevCheck)
		ts.give(tutor.WordsAnswer{Question: "Which of the two numbers has more tens?", Outcome: tutor.Outcome{Kind: tutor.Answered,
			Usage: []tutor.Usage{{Provider: "anthropic", Model: "claude-opus-5-5", Billed: true, Priced: true, USD: 0.015}}}})

		a := w.begin(t, l, l.adult, "pairs").GetAttemptId()
		w.wrongs(t, l, l.adult, a, trapped)
		words, err := w.rungWords(l, l.adult, a, 1)
		_, began := w.learning.BeginAttempt(l.ctx, &v1.BeginAttemptRequest{ProfileId: l.adult, IdempotencyKey: uuid.NewString(),
			Start: &v1.BeginAttemptRequest_ChoiceId{ChoiceId: w.choice(t, l.adult, "apples")}})
		if !deployed {
			if err != nil || words.GetOutcome() != nil || ts.count() != 1 {
				t.Errorf("the words on dev_check off a deployment = %v (%v), called %d times; want the model's", words, err, ts.count())
			}
			if profile, _ := w.counted(t, l.accountID, l.adult); profile != (quota.Counter{Spent: 15_000}) {
				t.Errorf("the words on dev_check off a deployment spent %+v", profile)
			}
			if began != nil {
				t.Errorf("a task of handwriting on dev_check off a deployment = %v", began)
			}
			continue
		}
		if err != nil || words.GetOutcome().GetCause() != v1.Cause_CAUSE_NOT_ADMITTED || ts.count() != 0 {
			t.Errorf("the words on dev_check deployed = %v (%v), called %d times; want not admitted", words, err, ts.count())
		}
		refusedAs(t, began, connect.CodeFailedPrecondition, v1.Cause_CAUSE_NOT_ADMITTED)
	}
}

// A refusal of the provider by its limit on the platform's key closes platform
// AI to all, and says so once in the log: then no call goes — the words are the
// fallback text with the outcome "platform limit", "explain differently" and a
// new task of handwriting are refused so, and the engine's pool is of taps —
// until the operator opens it again. An own key goes on.
func TestThePlatformsLimitClosesPlatformAIToAll(t *testing.T) {
	t.Parallel()

	ts, rs := &tellers{}, &readers{}
	w := newQuotaWorld(t, ts, rs)
	l := w.learner(t)
	trapped := []*v1.TappedChoice{tap(1, 1, "12"), tap(2, 1, "30")}
	sheetAttempt := w.begin(t, l, l.adult, "apples").GetAttemptId()
	ts.give(tutor.WordsAnswer{Outcome: tutor.Outcome{Kind: tutor.LimitReached}})
	a := w.begin(t, l, l.child, "pairs").GetAttemptId()
	w.wrongs(t, l, l.child, a, trapped)
	if words, err := w.rungWords(l, l.child, a, 1); err != nil || words.GetOutcome().GetCause() != v1.Cause_CAUSE_PLATFORM_LIMIT {
		t.Fatalf("the words the provider refused = %v (%v)", words, err)
	}
	if log := w.log.String(); strings.Count(log, `"message":"platform_limit"`) != 1 || !strings.Contains(log, `"severity":"WARNING","message":"platform_limit"`) {
		t.Errorf("the log = %s, want one warning of the platform's limit", log)
	}
	calls := ts.count()

	ts.say("Which of the two numbers has more tens?", nil)
	b := w.begin(t, l, l.child, "pairs").GetAttemptId()
	w.wrongs(t, l, l.child, b, trapped)
	words, err := w.rungWords(l, l.child, b, 1)
	if err != nil || words.GetOutcome().GetCause() != v1.Cause_CAUSE_PLATFORM_LIMIT || words.GetWords() != trapText || ts.count() != calls {
		t.Errorf("the words with platform AI closed = %v (%v); want the fallback text and no call", words, err)
	}
	_, err = w.explain(l, l.child, b, 1)
	refusedAs(t, err, connect.CodeResourceExhausted, v1.Cause_CAUSE_PLATFORM_LIMIT)
	rs.give(answered(read("7"), read("7")))
	res, err := w.attempts.SubmitWork(l.ctx, &v1.SubmitWorkRequest{ProfileId: l.adult, AttemptId: sheetAttempt,
		IdempotencyKey: uuid.NewString(), Work: sheet(crop(t))})
	if err != nil || res.GetOutcome().GetCause() != v1.Cause_CAUSE_PLATFORM_LIMIT || rs.count() != 0 {
		t.Errorf("a reading with platform AI closed = %v (%v), read %d times", res, err, rs.count())
	}
	// An own key is not platform AI.
	res, err = w.attempts.SubmitWork(l.ctx, &v1.SubmitWorkRequest{ProfileId: l.adult, AttemptId: sheetAttempt,
		IdempotencyKey: uuid.NewString(), Work: sheet(crop(t)), OwnKey: &v1.OwnKey{Provider: "anthropic", Key: "k"}})
	if err != nil || res.GetSolved() == nil || rs.count() != 1 {
		t.Errorf("a reading by an own key = %v (%v)", res, err)
	}
	_, err = w.learning.BeginAttempt(l.ctx, &v1.BeginAttemptRequest{ProfileId: l.adult, IdempotencyKey: uuid.NewString(),
		Start: &v1.BeginAttemptRequest_PreviousAttemptId{PreviousAttemptId: sheetAttempt}})
	refusedAs(t, err, connect.CodeResourceExhausted, v1.Cause_CAUSE_PLATFORM_LIMIT)

	w.exec(t, `UPDATE platform_ai SET closed_at = NULL`)
	if again := w.begin(t, l, l.adult, "apples"); again.GetAttemptId() == "" {
		t.Error("a new task of handwriting did not begin once platform AI was opened")
	}
}

// A lesson run whose next task segment a beginning refuses — of handwriting,
// with platform AI closed by the quota or the platform's limit, or not admitted
// for the learner — is not what comes next: the engine gives a task that
// begins, or nothing to give with why, and the run waits, open, until the
// segment begins again, when the engine gives it again.
func TestARunWhoseNextSegmentDoesNotBeginWaits(t *testing.T) {
	t.Parallel()

	built(t)
	// basics on a sheet of a tap, then of handwriting; grown, the adult's other
	// lesson, of handwriting, so that no new lesson begins with platform AI closed.
	edit := func(path string, data []byte) []byte {
		switch path {
		case "lessons/basics.yaml":
			return bytes.Replace(data, []byte("task: pairs"), []byte("task: apples"), 1)
		case "lessons/grown.yaml":
			data = bytes.Replace(data, []byte("skills: [comparing]"), []byte("skills: [adding]"), 1)
			return bytes.Replace(data, []byte("task: grown-ups"), []byte("task: apples"), 1)
		}
		return data
	}
	handwritten, withdrawn := packagestest.OwnEdited(t, "choices", "1.1.0", packagestest.Then(packagestest.Written, edit)),
		packagestest.OwnEdited(t, "choices", "1.0.5", packagestest.Then(packagestest.Written, edit))
	w := worldOn(t, packagestest.Set(t, packagestest.Entry{Pkg: handwritten, Release: "v0.2.0"},
		packagestest.Entry{Pkg: withdrawn, Release: "v0.1.0", Withdrawn: "wrong_key"}), gate(t, adultFacts, config.RungAuthor), nil)
	w.current, w.earlier, w.connected = handwritten, withdrawn, []string{module}
	l := w.learner(t)
	// begun opens the run of the lesson for the profile and ends its first task
	// segment, of a tap.
	begun := func(profile string) string {
		t.Helper()
		run := w.open(t, l, profile, "basics").GetLessonRunId()
		pick, err := w.segment(l, profile, run, 2)
		if err != nil {
			t.Fatal(err)
		}
		if res, err := w.submit(l, profile, pick.GetAttemptId(), tap(1, 1, "three and four")); err != nil || res.GetSolved() == nil {
			t.Fatalf("the segment of a tap = %v (%v), want it solved", res, err)
		}
		return run
	}
	// gives says that what comes next for the profile is the run, by OpenLesson.
	gives := func(profile, run string) {
		t.Helper()
		c, err := w.chooseNext(l, profile)
		if err != nil || c.GetKind() != v1.ChoiceKind_CHOICE_KIND_LESSON {
			t.Fatalf("what comes next = %v (%v), want the lesson of the run", c, err)
		}
		res, err := w.learning.OpenLesson(l.ctx, &v1.OpenLessonRequest{ProfileId: profile, ChoiceId: c.GetChoiceId()})
		if err != nil || res.GetRun().GetLessonRunId() != run {
			t.Fatalf("the lesson opened = %v (%v), want the run %s", res.GetRun(), err, run)
		}
	}
	// waits says, twice, that what comes next for the profile is no lesson: a
	// task that begins, or nothing to give for cause.
	waits := func(profile string, cause v1.Cause) {
		t.Helper()
		for range 2 {
			c, err := w.chooseNext(l, profile)
			switch {
			case err != nil:
				t.Fatal(err)
			case c.GetKind() == v1.ChoiceKind_CHOICE_KIND_TASK:
				if _, err := w.learning.BeginAttempt(l.ctx, &v1.BeginAttemptRequest{ProfileId: profile, IdempotencyKey: uuid.NewString(),
					Start: &v1.BeginAttemptRequest_ChoiceId{ChoiceId: c.GetChoiceId()}}); err != nil {
					t.Fatalf("the task chosen does not begin: %v", err)
				}
				if limited := w.choiceRow(t, c.GetChoiceId()).poolLimited; limited == nil || !*limited {
					t.Error("the choice of a task with the AI closed does not say its pool was limited")
				}
			case c.GetKind() != v1.ChoiceKind_CHOICE_KIND_NOTHING || c.GetOutcome().GetCause() != cause:
				t.Fatalf("what comes next = %v, want a task that begins or nothing to give for %v", c, cause)
			}
		}
	}

	run := begun(l.adult)
	gives(l.adult, run)
	day := w.spend(t, l.accountID, 3_000_000)
	waits(l.adult, v1.Cause_CAUSE_QUOTA)
	if w.endOf(t, run) != "" {
		t.Error("the run that waits has ended")
	}
	w.clock.move(day.End.Sub(w.clock.now()) + time.Minute)
	gives(l.adult, run)

	w.exec(t, `UPDATE platform_ai SET closed_at = now()`)
	waits(l.adult, v1.Cause_CAUSE_PLATFORM_LIMIT)
	w.exec(t, `UPDATE platform_ai SET closed_at = NULL`)
	gives(l.adult, run)

	// A run whose every task segment has ended waits only for "lesson done", which
	// no AI checks.
	apples, err := w.segment(l, l.adult, run, 4)
	if err != nil {
		t.Fatal(err)
	}
	w.exec(t, `UPDATE attempts SET close_reason = 'correct', closed_at = now() WHERE id = $1`, apples.GetAttemptId())
	w.exec(t, `UPDATE platform_ai SET closed_at = now()`)
	gives(l.adult, run)
	if _, err := w.complete(l, l.adult, run); err != nil {
		t.Errorf("lesson done with platform AI closed: %v", err)
	}
	w.exec(t, `UPDATE platform_ai SET closed_at = NULL`)

	// No AI is admitted to read a child's handwriting. A run on a package the
	// image does not give does not wait: the lesson opened, it ends "unchecked",
	// and a new run begins.
	stale := w.id(t, `INSERT INTO lesson_runs (profile_id, lesson_id, module_id, module_version, package_digest, choice_id)
		VALUES ($1, $2, $3, '1.0.5', $4, $5) RETURNING id`, l.child, module+"/lesson/basics", module, string(withdrawn.Digest), w.lessonChoice(t, l.child, "basics"))
	w.exec(t, `INSERT INTO attempts (profile_id, package_digest, module_id, module_version, module_format_version,
			module_kit_version, task_id, seed, lesson_run_id, segment, close_reason, closed_at)
		VALUES ($1, $2, $3, '1.0.5', '0.4', 'v0.3.0', 'pick', 7, $4, 2, 'correct', now())`, l.child, string(withdrawn.Digest), module, stale)
	c, err := w.chooseNext(l, l.child)
	if err != nil || c.GetKind() != v1.ChoiceKind_CHOICE_KIND_LESSON {
		t.Fatalf("what comes next = %v (%v), want the lesson of the run on a package withdrawn", c, err)
	}
	res, err := w.learning.OpenLesson(l.ctx, &v1.OpenLessonRequest{ProfileId: l.child, ChoiceId: c.GetChoiceId()})
	if err != nil || res.GetRun().GetLessonRunId() == stale || w.endOf(t, stale) != "unchecked" {
		t.Fatalf("the lesson opened = %v (%v), the run on a package withdrawn ended %q; want a new run, and it unchecked",
			res.GetRun(), err, w.endOf(t, stale))
	}
	fresh := res.GetRun().GetLessonRunId()
	pick, err := w.segment(l, l.child, fresh, 2)
	if err != nil {
		t.Fatal(err)
	}
	if res, err := w.submit(l, l.child, pick.GetAttemptId(), tap(1, 1, "three and four")); err != nil || res.GetSolved() == nil {
		t.Fatalf("the segment of a tap = %v (%v), want it solved", res, err)
	}
	waits(l.child, v1.Cause_CAUSE_NOT_ADMITTED)
}

// Every choice of the engine goes by the route the request names: with platform
// AI closed by the quota or the platform's limit, the owner's profile that
// names the provider of its own key gets what a beginning by that key takes —
// the run whose next segment is of handwriting, and a pool not limited to taps
// in "something else", in next and at the end of a run alike —, while platform
// AI's route waits; a provider whose models are not admitted gives a task that
// begins or nothing to give, "not admitted" alone.
func TestAnOwnKeyChoosesByItsRoute(t *testing.T) {
	t.Parallel()

	built(t)
	// basics on a sheet of a tap, then of handwriting; grown, the adult's other
	// lesson, of handwriting, so that no new lesson begins on platform AI closed.
	handwritten := packagestest.OwnEdited(t, "choices", "1.1.0", packagestest.Then(packagestest.Written, func(path string, data []byte) []byte {
		switch path {
		case "lessons/basics.yaml":
			return bytes.Replace(data, []byte("task: pairs"), []byte("task: apples"), 1)
		case "lessons/grown.yaml":
			data = bytes.Replace(data, []byte("skills: [comparing]"), []byte("skills: [adding]"), 1)
			return bytes.Replace(data, []byte("task: grown-ups"), []byte("task: apples"), 1)
		}
		return data
	}))
	w := worldOn(t, packagestest.Set(t, packagestest.Entry{Pkg: handwritten, Release: "v0.2.0"}), gate(t, adultFacts, config.RungAuthor), nil)
	w.current, w.connected = handwritten, []string{module}
	l := w.learner(t)
	const own = "anthropic"
	choose := func(provider string) *v1.EngineChoice {
		t.Helper()
		res, err := w.learning.ChooseNext(l.ctx, &v1.ChooseNextRequest{ProfileId: l.adult, IdempotencyKey: uuid.NewString(), OwnKeyProvider: provider})
		if err != nil {
			t.Fatal(err)
		}
		return res.GetChoice()
	}
	// byPlatformAI says the choice is what platform AI closed by cause gives: a
	// task from a pool limited to taps, or nothing to give for cause.
	byPlatformAI := func(c *v1.EngineChoice, causes ...v1.Cause) {
		t.Helper()
		switch {
		case c.GetKind() == v1.ChoiceKind_CHOICE_KIND_TASK:
			if limited := w.choiceRow(t, c.GetChoiceId()).poolLimited; limited == nil || !*limited {
				t.Errorf("the choice %v with the AI closed does not say its pool was limited", c)
			}
		case c.GetKind() != v1.ChoiceKind_CHOICE_KIND_NOTHING || !slices.Contains(causes, c.GetOutcome().GetCause()):
			t.Errorf("the choice = %v, want a task of a tap or nothing to give for %v", c, causes)
		}
	}
	// byOwnKey says the choice went by the own key: something to give, from a
	// pool no closed AI limited.
	byOwnKey := func(c *v1.EngineChoice) {
		t.Helper()
		if c.GetKind() == v1.ChoiceKind_CHOICE_KIND_NOTHING {
			t.Fatalf("the choice by the own key = %v, want something to give", c)
		}
		if limited := w.choiceRow(t, c.GetChoiceId()).poolLimited; limited == nil || *limited {
			t.Errorf("the choice %v by the own key says its pool was limited", c)
		}
	}

	run := w.open(t, l, l.adult, "basics").GetLessonRunId()
	pick, err := w.segment(l, l.adult, run, 2)
	if err != nil {
		t.Fatal(err)
	}
	if res, err := w.submit(l, l.adult, pick.GetAttemptId(), tap(1, 1, "three and four")); err != nil || res.GetSolved() == nil {
		t.Fatalf("the segment of a tap = %v (%v), want it solved", res, err)
	}
	w.spend(t, l.accountID, 3_000_000)

	// On platform AI the run waits; by the own key it comes next, and its segment
	// of handwriting begins by that key.
	byPlatformAI(choose(""), v1.Cause_CAUSE_QUOTA)
	c := choose(own)
	if c.GetKind() != v1.ChoiceKind_CHOICE_KIND_LESSON {
		t.Fatalf("the choice by the own key = %v, want the lesson of the run", c)
	}
	opened, err := w.learning.OpenLesson(l.ctx, &v1.OpenLessonRequest{ProfileId: l.adult, ChoiceId: c.GetChoiceId(), OwnKeyProvider: own})
	if err != nil || opened.GetRun().GetLessonRunId() != run {
		t.Fatalf("the lesson opened = %v (%v), want the run %s", opened.GetRun(), err, run)
	}
	if _, err := w.learning.GetLessonRun(l.ctx, &v1.GetLessonRunRequest{ProfileId: l.adult, LessonRunId: run, OwnKeyProvider: own}); err != nil {
		t.Fatal(err)
	}
	apples, err := w.learning.BeginAttempt(l.ctx, &v1.BeginAttemptRequest{ProfileId: l.adult, IdempotencyKey: uuid.NewString(),
		Start: &v1.BeginAttemptRequest_Segment{Segment: &v1.SegmentPlace{LessonRunId: run, Segment: 4}}, OwnKeyProvider: own})
	if err != nil {
		t.Fatalf("the segment of handwriting by the own key: %v", err)
	}
	w.exec(t, `UPDATE attempts SET close_reason = 'correct', closed_at = now() WHERE id = $1`, apples.GetAttempt().GetAttemptId())
	done, err := w.learning.CompleteLesson(l.ctx, &v1.CompleteLessonRequest{ProfileId: l.adult, LessonRunId: run, OwnKeyProvider: own})
	if err != nil {
		t.Fatal(err)
	}
	byOwnKey(done.GetEnd().GetChoice())

	// What comes next outside a lesson goes by the route too: a submission that AI
	// does not read names it without the key.
	w.exec(t, `UPDATE platform_ai SET closed_at = now()`)
	solved, err := w.attempts.SubmitWork(l.ctx, &v1.SubmitWorkRequest{ProfileId: l.adult, AttemptId: w.begin(t, l, l.adult, "pick").GetAttemptId(),
		IdempotencyKey: uuid.NewString(), TappedChoices: []*v1.TappedChoice{tap(1, 1, "three and four")}, OwnKeyProvider: own})
	if err != nil || solved.GetSolved() == nil {
		t.Fatalf("a task of a tap = %v (%v), want it solved", solved, err)
	}
	byOwnKey(solved.GetNext().GetChoice())
	onPlatformAI, err := w.submit(l, l.adult, w.begin(t, l, l.adult, "pick").GetAttemptId(), tap(1, 1, "three and four"))
	if err != nil {
		t.Fatal(err)
	}
	byPlatformAI(onPlatformAI.GetNext().GetChoice(), v1.Cause_CAUSE_PLATFORM_LIMIT)
	byOwnKey(choose(own))

	// The end of a run that a request finds goes by its route too: a run with no
	// action for 30 days ends "abandoned", opened by its choice, by its ID, or by
	// the beginning of its segment.
	abandoned := func() (run, choice string) {
		t.Helper()
		choice = w.lessonChoice(t, l.adult, "basics")
		run = w.id(t, `INSERT INTO lesson_runs (profile_id, lesson_id, module_id, module_version, package_digest, choice_id, last_action_at)
			VALUES ($1, $2, $3, '1.1.0', $4, $5, now() - interval '31 days') RETURNING id`, l.adult, module+"/lesson/basics", module,
			string(handwritten.Digest), choice)
		return run, choice
	}
	_, lesson := abandoned()
	_, err = w.learning.OpenLesson(l.ctx, &v1.OpenLessonRequest{ProfileId: l.adult, ChoiceId: lesson, OwnKeyProvider: own})
	byOwnKey(endedAs(t, err, v1.RunEndReason_RUN_END_REASON_ABANDONED))
	run, _ = abandoned()
	_, err = w.learning.GetLessonRun(l.ctx, &v1.GetLessonRunRequest{ProfileId: l.adult, LessonRunId: run, OwnKeyProvider: own})
	byOwnKey(endedAs(t, err, v1.RunEndReason_RUN_END_REASON_ABANDONED))
	run, _ = abandoned()
	_, err = w.learning.BeginAttempt(l.ctx, &v1.BeginAttemptRequest{ProfileId: l.adult, IdempotencyKey: uuid.NewString(),
		Start: &v1.BeginAttemptRequest_Segment{Segment: &v1.SegmentPlace{LessonRunId: run, Segment: 2}}, OwnKeyProvider: own})
	byOwnKey(endedAs(t, err, v1.RunEndReason_RUN_END_REASON_ABANDONED))
	run, _ = abandoned()
	_, err = w.learning.GetLessonRun(l.ctx, &v1.GetLessonRunRequest{ProfileId: l.adult, LessonRunId: run})
	byPlatformAI(endedAs(t, err, v1.RunEndReason_RUN_END_REASON_ABANDONED), v1.Cause_CAUSE_PLATFORM_LIMIT)

	// Neither the quota nor the limit closes an own key: one whose models are not
	// admitted is "not admitted".
	byPlatformAI(choose("openai"), v1.Cause_CAUSE_NOT_ADMITTED)
}
