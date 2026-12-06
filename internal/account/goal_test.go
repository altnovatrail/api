package account_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	v1 "github.com/altnovatrail/spec/contracts/novatrail/api/v1"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/altnovatrail/api/internal/account"
	"github.com/altnovatrail/api/internal/rpc"
	"github.com/altnovatrail/api/internal/store"
)

// goals is what sets the goals: it gives the profile it holds, with the goal
// named, or its refusal.
type goals struct {
	profile store.Profile
	refusal error
	got     *v1.Goal
}

func (g *goals) SetGoal(_ context.Context, profileID string, goal *v1.Goal) (store.Profile, error) {
	g.got = goal
	if g.refusal != nil {
		return store.Profile{}, g.refusal
	}
	p := g.profile
	p.ID = profileID
	return p, nil
}

func (g *goals) EndGoal(context.Context, string) (bool, error) { return false, nil }

// The goal is set by what sets the goals, and the answer is the profile with
// its goal, its area with its month, and the ends of its goals of the last 30
// days, the newest first, each reason in the contract's words; its refusal is
// the answer's. With nothing that sets goals, as a server that holds no packages,
// setting a goal is unimplemented.
func TestAGoalIsSetByTheGoalsAndAnsweredWithTheProfile(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	setAt, until := now.Add(-time.Hour), time.Date(2027, 1, 5, 9, 0, 0, 0, time.UTC)
	g := &goals{profile: store.Profile{Pseudonym: "Owl", AgeCategory: "adult",
		Goal: &store.Goal{Area: "numbers", SetAt: setAt, Until: until},
		GoalEnds: []store.GoalEnd{
			{Area: "logic", Reason: store.GoalRemoved, EndedAt: now.Add(-2 * time.Hour)},
			{Area: "creativity", Reason: store.GoalNothingLeft, EndedAt: now.Add(-3 * time.Hour)},
			{Area: "numbers", Reason: store.GoalReached, EndedAt: now.Add(-24 * time.Hour)},
			{Area: "space", Reason: store.GoalMonthOver, EndedAt: now.Add(-29 * 24 * time.Hour)},
			{Area: "space", Reason: store.GoalReached, EndedAt: now.Add(-30 * 24 * time.Hour)},
		}}}
	s := account.New(nil, nil, nil, account.WithGoals(g), account.WithClock(func() time.Time { return now }))
	goal := &v1.Goal{Items: []*v1.GoalItem{{Item: &v1.GoalItem_Area{Area: "numbers"}}}}
	got, err := s.SetGoal(t.Context(), &v1.SetGoalRequest{ProfileId: "p", Goal: goal})
	if err != nil {
		t.Fatal(err)
	}
	want := &v1.Goal{Items: goal.Items, SetAt: timestamppb.New(setAt), Until: timestamppb.New(until)}
	if !proto.Equal(got.GetProfile().GetGoal(), want) || got.GetProfile().GetProfileId() != "p" || !proto.Equal(g.got, goal) {
		t.Errorf("the answer = %v, the goal given = %v; want the profile p with %v", got, g.got, want)
	}
	ends := []*v1.GoalEnd{
		{Area: "logic", Reason: v1.GoalEndReason_GOAL_END_REASON_REMOVED, EndedAt: timestamppb.New(now.Add(-2 * time.Hour))},
		{Area: "creativity", Reason: v1.GoalEndReason_GOAL_END_REASON_NOTHING_LEFT, EndedAt: timestamppb.New(now.Add(-3 * time.Hour))},
		{Area: "numbers", Reason: v1.GoalEndReason_GOAL_END_REASON_REACHED, EndedAt: timestamppb.New(now.Add(-24 * time.Hour))},
		{Area: "space", Reason: v1.GoalEndReason_GOAL_END_REASON_MONTH_OVER, EndedAt: timestamppb.New(now.Add(-29 * 24 * time.Hour))},
	}
	if e := got.GetProfile().GetGoalEnds(); !slices.EqualFunc(e, ends, func(a, b *v1.GoalEnd) bool { return proto.Equal(a, b) }) {
		t.Errorf("the ends = %v, want those of 30 days, %v", e, ends)
	}

	g.profile.Goal = nil
	if got, err := s.SetGoal(t.Context(), &v1.SetGoalRequest{ProfileId: "p"}); err != nil || got.GetProfile().Goal != nil {
		t.Errorf("the goal removed = %v, %v; want a profile with none", got, err)
	}

	g.refusal = connect.NewError(connect.CodeInvalidArgument, "goal")
	if _, err := s.SetGoal(t.Context(), &v1.SetGoalRequest{ProfileId: "p", Goal: goal}); !errors.Is(err, g.refusal) {
		t.Errorf("a refusal = %v, want %v", err, g.refusal)
	}

	_, err = account.New(nil, nil, nil).SetGoal(t.Context(), &v1.SetGoalRequest{})
	if connect.CodeOf(err) != connect.CodeUnimplemented {
		t.Errorf("SetGoal with nothing that sets goals = %v, want unimplemented", err)
	}
}

// ending is what checks the ends of the goals: it ends each goal it is asked
// of, as reached at its moment, or fails.
type ending struct {
	goals
	pool  *pgxpool.Pool
	at    time.Time
	fails error
	asked []string
}

func (e *ending) EndGoal(ctx context.Context, profileID string) (bool, error) {
	e.asked = append(e.asked, profileID)
	if e.fails != nil {
		return false, e.fails
	}
	if _, err := e.pool.Exec(ctx, `WITH g AS (DELETE FROM goals WHERE profile_id = $1 RETURNING area)
		INSERT INTO goal_ends (profile_id, area, reason, ended_at) SELECT $1, area, 'reached', $2 FROM g`, profileID, e.at); err != nil {
		return false, err
	}
	return true, nil
}

// endsFail is the database whose deletion of the old ends of the goals fails.
type endsFail struct{ *pgxpool.Pool }

func (d endsFail) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	if strings.Contains(sql, "DELETE FROM goal_ends") {
		return pgconn.CommandTag{}, errOwner
	}
	return d.Pool.Exec(ctx, sql, args...)
}

// GetAccount checks the end of each goal before it gives it: a goal that ended
// is read again with its end, and a profile with no goal is not checked; a
// check that fails leaves the goal as it is, none once its month is over. The
// ends kept 30 days are deleted first, and a deletion that fails is
// unavailable.
func TestTheAccountGivesTheGoalsOnceTheirEndsAreChecked(t *testing.T) {
	t.Parallel()

	e := &ending{at: time.Now().UTC().Truncate(time.Second)}
	w := newWorldWith(t, []account.Option{account.WithGoals(e)})
	e.pool = w.pool
	w.allow(t, "US")
	ctx := w.owner(t, "uid-owner")
	id := w.ownerProfile(t, ctx).GetProfileId()
	if _, err := w.client.GetAccount(ctx, &v1.GetAccountRequest{}); err != nil || len(e.asked) != 0 {
		t.Fatalf("GetAccount with no goal = %v, asked %v; want no check", err, e.asked)
	}
	old := e.at.Add(-31 * 24 * time.Hour)
	if _, err := w.pool.Exec(t.Context(), `WITH g AS (INSERT INTO goals (profile_id, area, set_at, until) VALUES ($1, 'logic', $2, $3))
		INSERT INTO goal_ends (profile_id, area, reason, ended_at) VALUES ($1, 'numbers', 'removed', $4)`,
		id, e.at.Add(-time.Hour), e.at.Add(24*time.Hour), old); err != nil {
		t.Fatal(err)
	}
	got, err := w.client.GetAccount(ctx, &v1.GetAccountRequest{})
	if err != nil {
		t.Fatal(err)
	}
	p := got.GetAccount().GetProfiles()[0]
	want := []*v1.GoalEnd{{Area: "logic", Reason: v1.GoalEndReason_GOAL_END_REASON_REACHED, EndedAt: timestamppb.New(e.at)}}
	if p.GetGoal() != nil || len(p.GetGoalEnds()) != 1 || !proto.Equal(p.GetGoalEnds()[0], want[0]) {
		t.Errorf("the profile's goal = %v, ends %v; want none, and %v", p.GetGoal(), p.GetGoalEnds(), want)
	}
	var kept int
	if err := w.pool.QueryRow(t.Context(), `SELECT count(*) FROM goal_ends WHERE profile_id = $1`, id).Scan(&kept); err != nil || kept != 1 {
		t.Errorf("the ends kept = %d, %v; want 1", kept, err)
	}

	if _, err := w.pool.Exec(t.Context(), `INSERT INTO goals (profile_id, area, set_at, until) VALUES ($1, 'logic', $2, $3)`,
		id, e.at, e.at.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	e.fails = connect.NewError(connect.CodeUnavailable, "the check fails")
	got, err = w.client.GetAccount(ctx, &v1.GetAccountRequest{})
	if err != nil || got.GetAccount().GetProfiles()[0].GetGoal() == nil {
		t.Errorf("GetAccount with a check that fails = %v, %v; want the account with its goal", got, err)
	}
	if _, err := w.pool.Exec(t.Context(), `UPDATE goals SET set_at = $2, until = $3 WHERE profile_id = $1`,
		id, e.at.Add(-48*time.Hour), e.at.Add(-time.Second)); err != nil {
		t.Fatal(err)
	}
	got, err = w.client.GetAccount(ctx, &v1.GetAccountRequest{})
	if err != nil || got.GetAccount().GetProfiles()[0].GetGoal() != nil {
		t.Errorf("GetAccount with a check that fails, the month over = %v, %v; want the account with no goal", got, err)
	}

	broken := newWorld(t, func(pool *pgxpool.Pool) rpc.DB { return endsFail{pool} })
	broken.allow(t, "US")
	ctx = broken.owner(t, "uid-owner")
	broken.ownerProfile(t, ctx)
	if _, err := broken.client.GetAccount(ctx, &v1.GetAccountRequest{}); connect.CodeOf(err) != connect.CodeUnavailable {
		t.Errorf("GetAccount with the ends not deleted = %v, want unavailable", err)
	}
}
