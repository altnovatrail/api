package rpc_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	"connectrpc.com/connect/v2/connectproto"
	v1 "github.com/altnovatrail/spec/contracts/novatrail/api/v1"
	"github.com/altnovatrail/spec/contracts/novatrail/api/v1/apiv1connect"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/altnovatrail/api/internal/authn"
	"github.com/altnovatrail/api/internal/authn/authntest"
	"github.com/altnovatrail/api/internal/authz"
	"github.com/altnovatrail/api/internal/logging"
	"github.com/altnovatrail/api/internal/rpc"
	"github.com/altnovatrail/api/internal/server"
	"github.com/altnovatrail/api/internal/store/storetest"
)

func TestMain(m *testing.M) { os.Exit(storetest.Main(m)) }

// syncBuffer is a log the server and the test may share.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// accounts is the tests' handler of AccountService: every method it defines
// answers once the checks let it through, and writes down whom they let through.
type accounts struct {
	apiv1connect.UnimplementedAccountServiceHandler
	mu      sync.Mutex
	callers []rpc.Caller
	// wait makes GetAccount wait for the end of its request's time.
	wait bool
	// bare makes GetAccount fail with an error that is no error of Connect.
	bare bool
	// ai makes CreateAccount note an outcome and two calls of AI, as a request
	// that calls AI does.
	ai bool
}

func (a *accounts) let(ctx context.Context) {
	caller, _ := rpc.CallerFrom(ctx)
	a.mu.Lock()
	defer a.mu.Unlock()
	a.callers = append(a.callers, caller)
}

func (a *accounts) last() (rpc.Caller, int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.callers) == 0 {
		return rpc.Caller{}, 0
	}
	return a.callers[len(a.callers)-1], len(a.callers)
}

func (a *accounts) GetAccount(ctx context.Context, _ *v1.GetAccountRequest) (*v1.GetAccountResponse, error) {
	if a.bare {
		return nil, errors.New("a handler's own failure")
	}
	if a.wait {
		<-ctx.Done()
		return nil, connect.NewError(connect.CodeDeadlineExceeded, "")
	}
	a.let(ctx)
	caller, _ := rpc.CallerFrom(ctx)
	return &v1.GetAccountResponse{Account: &v1.Account{AccountId: caller.AccountID, PinSet: true}}, nil
}

func (a *accounts) CreateAccount(ctx context.Context, _ *v1.CreateAccountRequest) (*v1.CreateAccountResponse, error) {
	a.let(ctx)
	if a.ai {
		rpc.NoteOutcome(ctx, v1.Cause_CAUSE_AI_FAILURE)
		rpc.NoteKeyCheck(ctx, logging.KeyCheckUnanswered)
		rpc.NoteAICall(ctx, rpc.AICall{Outcome: "answered", Duration: 1500 * time.Millisecond, Usage: []rpc.AIUsage{
			{Provider: "anthropic", Model: "claude-opus-5-5", InputTokens: 1200, CacheWriteTokens: 2100, CacheReadTokens: 700,
				OutputTokens: 40, ThinkingTokens: 300, Took: 1400 * time.Millisecond, Retries: 1, FirstToken: 900 * time.Millisecond},
		}})
		rpc.NoteAICall(ctx, rpc.AICall{Outcome: "not_admitted"})
		// The note of a later model, on a database that is down, fails nothing.
		rpc.NoteModel(rpc.WithGoing(ctx, downDB{}, "account", "key", time.Now()), 1, 3)
	}
	return &v1.CreateAccountResponse{}, nil
}

func (a *accounts) UpdateProfile(ctx context.Context, _ *v1.UpdateProfileRequest) (*v1.UpdateProfileResponse, error) {
	a.let(ctx)
	return &v1.UpdateProfileResponse{}, nil
}

func (a *accounts) DeleteProfile(ctx context.Context, _ *v1.DeleteProfileRequest) (*v1.DeleteProfileResponse, error) {
	a.let(ctx)
	return &v1.DeleteProfileResponse{}, nil
}

func (a *accounts) DeleteAccount(ctx context.Context, _ *v1.DeleteAccountRequest) (*v1.DeleteAccountResponse, error) {
	a.let(ctx)
	return &v1.DeleteAccountResponse{}, nil
}

// downDB is a database whose every transaction fails to begin.
type downDB struct{}

func (downDB) Begin(context.Context) (pgx.Tx, error) { return nil, errors.New("down") }

// world is a server of the contract on a database, a store of rights and a
// fake sign-in service of the test's own.
type world struct {
	pool     *pgxpool.Pool
	rights   *authz.Rights
	signin   *authntest.Fake
	accounts *accounts
	log      *syncBuffer
	url      string
	client   apiv1connect.AccountServiceClient
	packages apiv1connect.PackageServiceClient
}

func newWorld(t *testing.T, timeout time.Duration, adjust ...func(*rpc.Deps)) *world {
	t.Helper()

	rights, err := authz.Open(t.Context(), storetest.OpenFGAURL(t, true))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(rights.Close)
	w := &world{pool: storetest.DB(t), rights: rights, signin: &authntest.Fake{}, accounts: &accounts{}, log: &syncBuffer{}}
	log := logging.New(w.log, slog.LevelInfo)
	deps := rpc.Deps{Signin: w.signin, DB: w.pool, Rights: rights, Log: log, RequestTimeout: timeout}
	for _, change := range adjust {
		change(&deps)
	}
	srv := rpc.NewServer(deps, rpc.Handlers{Account: w.accounts})
	httpServer := httptest.NewServer(server.Routes(log, "", func(mux *http.ServeMux) { rpc.Mount(mux, srv) }))
	t.Cleanup(httpServer.Close)
	w.url = httpServer.URL
	transport := connecthttp.NewTransport(httpServer.Client(), httpServer.URL)
	w.client = apiv1connect.NewAccountServiceClient(connect.NewClient(transport))
	w.packages = apiv1connect.NewPackageServiceClient(connect.NewClient(transport))
	return w
}

// person is an account of the world with its owner's profile and its tuple,
// signed in now: its token is "token-<uid>".
type person struct {
	uid, accountID, profileID, token string
}

func (w *world) person(t *testing.T, uid string) person {
	t.Helper()

	p := person{uid: uid, token: "token-" + uid}
	if err := w.pool.QueryRow(t.Context(), `INSERT INTO accounts (auth_uid) VALUES ($1) RETURNING id`, uid).Scan(&p.accountID); err != nil {
		t.Fatal(err)
	}
	err := w.pool.QueryRow(t.Context(), `INSERT INTO profiles
		(account_id, owner, pseudonym, age_category, country, voicing_enabled, default_mode, ask_before_showing)
		VALUES ($1, true, 'Owl', 'adult', 'US', false, 'self', false) RETURNING id`, p.accountID).Scan(&p.profileID)
	if err != nil {
		t.Fatal(err)
	}
	if err := w.rights.WriteOwner(t.Context(), p.accountID, p.profileID); err != nil {
		t.Fatal(err)
	}
	w.signin.Accept(p.token, authn.Token{UID: uid, AuthTime: time.Now()})
	return p
}

func (w *world) markDeleting(t *testing.T, accountID string) {
	t.Helper()
	if _, err := w.pool.Exec(t.Context(), `UPDATE accounts SET deleting_at = now() WHERE id = $1`, accountID); err != nil {
		t.Fatal(err)
	}
}

func (w *world) deleting(t *testing.T, accountID string) bool {
	t.Helper()
	var marked bool
	if err := w.pool.QueryRow(t.Context(), `SELECT deleting_at IS NOT NULL FROM accounts WHERE id = $1`, accountID).Scan(&marked); err != nil {
		t.Fatal(err)
	}
	return marked
}

// as is a context whose calls carry the token.
func as(t *testing.T, token string) context.Context {
	ctx, info := connect.NewClientContext(t.Context())
	if token != "" {
		info.RequestHeader().Set("Authorization", "Bearer "+token)
	}
	return ctx
}

// refusal is the code of err and the Refusal it carries, if any.
func refusal(t *testing.T, err error) (connect.Code, *v1.Refusal) {
	t.Helper()
	var connectErr *connect.Error
	if !errors.As(err, &connectErr) {
		t.Fatalf("error = %v, want an error of Connect", err)
	}
	for _, detail := range connectErr.Details() {
		msg, err := connectproto.UnmarshalErrorDetail(detail)
		if err != nil {
			t.Fatal(err)
		}
		if r, ok := msg.(*v1.Refusal); ok {
			return connectErr.Code(), r
		}
	}
	return connectErr.Code(), nil
}

// refusedAs fails the test unless err is code with cause; CAUSE_UNSPECIFIED is
// an error with no Refusal.
func refusedAs(t *testing.T, err error, code connect.Code, cause v1.Cause) *v1.Refusal {
	t.Helper()
	if err == nil {
		t.Fatalf("error = nil, want %v %v", code, cause)
	}
	gotCode, r := refusal(t, err)
	if r != nil && cause == v1.Cause_CAUSE_UNSPECIFIED {
		t.Fatalf("refusal = %v %v, want %v with no Refusal", gotCode, r, code)
	}
	gotCause := r.GetCause()
	if gotCode != code || gotCause != cause {
		t.Fatalf("refusal = %v %v, want %v %v", gotCode, gotCause, code, cause)
	}
	return r
}

func TestAnOwnersRequestReachesItsHandler(t *testing.T) {
	w := newWorld(t, time.Second)
	p := w.person(t, "uid-owner")

	if _, err := w.client.UpdateProfile(as(t, p.token), &v1.UpdateProfileRequest{ProfileId: p.profileID}); err != nil {
		t.Fatalf("UpdateProfile error = %v, want nil", err)
	}
	if caller, _ := w.accounts.last(); caller.UID != p.uid || caller.AccountID != p.accountID {
		t.Errorf("caller = %+v, want the owner's account", caller)
	}
	if _, err := w.client.GetAccount(as(t, p.token), &v1.GetAccountRequest{}); err != nil {
		t.Errorf("GetAccount error = %v, want nil", err)
	}
}

// Each class of a refused token is its answer.
func TestEachClassOfATokenIsItsAnswer(t *testing.T) {
	w := newWorld(t, time.Second)
	marked := w.person(t, "uid-marked")
	w.markDeleting(t, marked.accountID)
	alive := w.person(t, "uid-alive")

	for _, tc := range []struct {
		name  string
		class authn.Class
		uid   string
		code  connect.Code
		cause v1.Cause
	}{
		{"expired", authn.Expired, "", connect.CodeUnauthenticated, v1.Cause_CAUSE_UNSPECIFIED},
		{"invalid", authn.Invalid, "", connect.CodeUnauthenticated, v1.Cause_CAUSE_UNSPECIFIED},
		{"disabled", authn.Disabled, "", connect.CodeUnauthenticated, v1.Cause_CAUSE_UNSPECIFIED},
		{"revoked, of an account not marked", authn.Revoked, alive.uid, connect.CodeUnauthenticated, v1.Cause_CAUSE_UNSPECIFIED},
		{"revoked, of no account", authn.Revoked, "uid-none", connect.CodeUnauthenticated, v1.Cause_CAUSE_UNSPECIFIED},
		{"revoked, of a marked account", authn.Revoked, marked.uid, connect.CodeUnauthenticated, v1.Cause_CAUSE_ACCOUNT_GONE},
		{"of a user who is gone, with no account", authn.NoUser, "uid-none", connect.CodeUnauthenticated, v1.Cause_CAUSE_ACCOUNT_GONE},
		{"of a user who is gone, marked", authn.NoUser, marked.uid, connect.CodeUnauthenticated, v1.Cause_CAUSE_ACCOUNT_GONE},
		{"failed", authn.Failed, "", connect.CodeUnavailable, v1.Cause_CAUSE_UNSPECIFIED},
	} {
		t.Run(tc.name, func(t *testing.T) {
			token := "token-" + strings.ReplaceAll(tc.name, " ", "-")
			w.signin.Refuse(token, tc.class, tc.uid)
			_, err := w.client.GetAccount(as(t, token), &v1.GetAccountRequest{})
			refusedAs(t, err, tc.code, tc.cause)
		})
	}
	_, err := w.client.GetAccount(as(t, ""), &v1.GetAccountRequest{})
	refusedAs(t, err, connect.CodeUnauthenticated, v1.Cause_CAUSE_UNSPECIFIED)
	if w.deleting(t, alive.accountID) {
		t.Error("a revoked token marked its account")
	}
	if _, n := w.accounts.last(); n != 0 {
		t.Errorf("%d refused requests reached the handler", n)
	}
}

// A user deleted past api takes its account with it, by the path of
// DeleteAccount, in the request that finds it gone.
func TestAUserGonePastAPIDeletesTheAccount(t *testing.T) {
	w := newWorld(t, time.Second)
	p := w.person(t, "uid-gone")
	w.signin.Refuse(p.token, authn.NoUser, p.uid)

	_, err := w.client.GetAccount(as(t, p.token), &v1.GetAccountRequest{})
	refusedAs(t, err, connect.CodeUnauthenticated, v1.Cause_CAUSE_ACCOUNT_GONE)
	var accounts, profiles int
	if err := w.pool.QueryRow(t.Context(), `SELECT (SELECT count(*) FROM accounts), (SELECT count(*) FROM profiles)`).
		Scan(&accounts, &profiles); err != nil {
		t.Fatal(err)
	}
	if accounts != 0 || profiles != 0 {
		t.Errorf("accounts %d, profiles %d after the user went; want none", accounts, profiles)
	}
	if can, err := w.rights.Can(t.Context(), p.accountID, authz.CanManage, p.profileID); err != nil || can {
		t.Errorf("the tuple after the user went: %v, %v; want it deleted", can, err)
	}
	// A repeat with the token still alive is told the same.
	_, err = w.client.GetAccount(as(t, p.token), &v1.GetAccountRequest{})
	refusedAs(t, err, connect.CodeUnauthenticated, v1.Cause_CAUSE_ACCOUNT_GONE)
}

// A marked account gets "the account is gone" on every request, creating the
// account among them.
func TestAMarkedAccountIsGoneOnEveryRequest(t *testing.T) {
	w := newWorld(t, time.Second)
	p := w.person(t, "uid-leaving")
	w.markDeleting(t, p.accountID)

	for name, call := range map[string]func(context.Context) error{
		"GetAccount": func(ctx context.Context) error {
			_, err := w.client.GetAccount(ctx, &v1.GetAccountRequest{})
			return err
		},
		"CreateAccount": func(ctx context.Context) error {
			_, err := w.client.CreateAccount(ctx, &v1.CreateAccountRequest{})
			return err
		},
		"UpdateProfile": func(ctx context.Context) error {
			_, err := w.client.UpdateProfile(ctx, &v1.UpdateProfileRequest{ProfileId: p.profileID})
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			refusedAs(t, call(as(t, p.token)), connect.CodeUnauthenticated, v1.Cause_CAUSE_ACCOUNT_GONE)
		})
	}
}

// A deactivated account, and a deactivated child's profile, are refused
// "deactivated" but for what the contract leaves open, which reaches its
// handler.
func TestADeactivatedAccountOrProfileGoesOnlyWhereOpen(t *testing.T) {
	w := newWorld(t, time.Second)
	p := w.person(t, "uid-paused")
	var child string
	if err := w.pool.QueryRow(t.Context(), `INSERT INTO profiles
		(account_id, owner, pseudonym, age_category, country, voicing_enabled, default_mode, ask_before_showing, deactivated_at)
		VALUES ($1, false, 'Fox', 'under_13', 'US', false, 'self', false, now()) RETURNING id`, p.accountID).Scan(&child); err != nil {
		t.Fatal(err)
	}
	if err := w.rights.WriteOwner(t.Context(), p.accountID, child); err != nil {
		t.Fatal(err)
	}
	ctx := func() context.Context { return as(t, p.token) }

	// The child's profile alone: refused on it, open on the owner's.
	_, err := w.client.UpdateProfile(ctx(), &v1.UpdateProfileRequest{ProfileId: child})
	refusedAs(t, err, connect.CodeFailedPrecondition, v1.Cause_CAUSE_DEACTIVATED)
	if _, err := w.client.UpdateProfile(ctx(), &v1.UpdateProfileRequest{ProfileId: p.profileID}); err != nil {
		t.Errorf("UpdateProfile of the owner's = %v, want it to go", err)
	}
	if _, err := w.client.DeleteProfile(ctx(), &v1.DeleteProfileRequest{ProfileId: child}); err != nil {
		t.Errorf("DeleteProfile of the deactivated = %v, want it open", err)
	}

	// The whole account.
	if _, err := w.pool.Exec(t.Context(), `UPDATE accounts SET deactivated_at = now() WHERE id = $1`, p.accountID); err != nil {
		t.Fatal(err)
	}
	_, n := w.accounts.last()
	for _, call := range []func() error{
		func() error { _, err := w.client.GetAccount(ctx(), &v1.GetAccountRequest{}); return err },
		func() error { _, err := w.client.DeleteAccount(ctx(), &v1.DeleteAccountRequest{}); return err },
	} {
		if err := call(); err != nil {
			t.Errorf("a request left open = %v, want it to reach its handler", err)
		}
	}
	for _, call := range []func() error{
		func() error { _, err := w.client.CreateAccount(ctx(), &v1.CreateAccountRequest{}); return err },
		func() error {
			_, err := w.client.UpdateProfile(ctx(), &v1.UpdateProfileRequest{ProfileId: p.profileID})
			return err
		},
	} {
		refusedAs(t, call(), connect.CodeFailedPrecondition, v1.Cause_CAUSE_DEACTIVATED)
	}
	if _, m := w.accounts.last(); m != n+2 {
		t.Errorf("%d requests reached the handlers, want the 2 left open", m-n)
	}
}

// A UID with no account may only create one: anything else is "no access".
func TestAUIDWithNoAccountMayOnlyCreateOne(t *testing.T) {
	w := newWorld(t, time.Second)
	w.signin.Accept("token-new", authn.Token{UID: "uid-new", AuthTime: time.Now()})

	_, err := w.client.GetAccount(as(t, "token-new"), &v1.GetAccountRequest{})
	refusedAs(t, err, connect.CodePermissionDenied, v1.Cause_CAUSE_NO_ACCESS)
	if _, err := w.client.CreateAccount(as(t, "token-new"), &v1.CreateAccountRequest{}); err != nil {
		t.Fatalf("CreateAccount error = %v, want nil", err)
	}
	if caller, _ := w.accounts.last(); caller.UID != "uid-new" || caller.AccountID != "" {
		t.Errorf("caller = %+v, want the UID with no account", caller)
	}
}

// Another account's profile, one that is not there, one that is no UUID and one
// whose tuple dangles get one and the same refusal, before anything is read by
// the ID.
func TestAProfileNotOfTheAccountIsNone(t *testing.T) {
	w := newWorld(t, time.Second)
	p := w.person(t, "uid-me")
	other := w.person(t, "uid-other")
	dangling := w.person(t, "uid-dangling")
	if _, err := w.pool.Exec(t.Context(), `DELETE FROM profiles WHERE id = $1`, dangling.profileID); err != nil {
		t.Fatal(err)
	}

	for name, tc := range map[string]struct{ token, profile string }{
		"another account's":     {p.token, other.profileID},
		"one that is not there": {p.token, "00000000-0000-4000-8000-000000000000"},
		"one that is no UUID":   {p.token, "../profiles"},
		"one written as a URN":  {p.token, "urn:uuid:" + p.profileID},
		"one in uppercase":      {p.token, strings.ToUpper(p.profileID)},
		"a dangling tuple's":    {dangling.token, dangling.profileID},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := w.client.UpdateProfile(as(t, tc.token), &v1.UpdateProfileRequest{ProfileId: tc.profile})
			refusedAs(t, err, connect.CodeNotFound, v1.Cause_CAUSE_NO_PROFILE)
		})
	}
	if _, n := w.accounts.last(); n != 0 {
		t.Errorf("%d refused requests reached the handler", n)
	}
}

// The fresh sign-in is checked last, after the right: a stale one on a profile
// that is not the account's is "no profile", and on its own profile it is "a
// fresh sign-in is needed", with how old one may be.
func TestTheFreshSignInIsCheckedLast(t *testing.T) {
	w := newWorld(t, time.Second)
	p := w.person(t, "uid-stale")
	other := w.person(t, "uid-someone")
	w.signin.Accept(p.token, authn.Token{UID: p.uid, AuthTime: time.Now().Add(-10 * time.Minute)})

	_, err := w.client.DeleteProfile(as(t, p.token), &v1.DeleteProfileRequest{ProfileId: other.profileID})
	refusedAs(t, err, connect.CodeNotFound, v1.Cause_CAUSE_NO_PROFILE)
	_, err = w.client.DeleteProfile(as(t, p.token), &v1.DeleteProfileRequest{ProfileId: p.profileID})
	r := refusedAs(t, err, connect.CodeUnauthenticated, v1.Cause_CAUSE_FRESH_SIGN_IN_NEEDED)
	if r.GetMaxAuthAgeSeconds() != 300 {
		t.Errorf("max_auth_age_seconds = %d, want 300", r.GetMaxAuthAgeSeconds())
	}
	_, err = w.client.DeleteAccount(as(t, p.token), &v1.DeleteAccountRequest{})
	refusedAs(t, err, connect.CodeUnauthenticated, v1.Cause_CAUSE_FRESH_SIGN_IN_NEEDED)

	w.signin.Accept(p.token, authn.Token{UID: p.uid, AuthTime: time.Now()})
	if _, err := w.client.DeleteProfile(as(t, p.token), &v1.DeleteProfileRequest{ProfileId: p.profileID}); err != nil {
		t.Errorf("DeleteProfile freshly signed in: error = %v, want nil", err)
	}
	if _, err := w.client.DeleteAccount(as(t, p.token), &v1.DeleteAccountRequest{}); err != nil {
		t.Errorf("DeleteAccount freshly signed in: error = %v, want nil", err)
	}
}

// An open view goes with no token; a method whose service the server was built
// without answers unimplemented, once its checks let it through.
func TestOpenViewsNeedNoTokenAndTheRestIsUnimplemented(t *testing.T) {
	w := newWorld(t, time.Second)
	p := w.person(t, "uid-reader")

	_, err := w.packages.GetManifest(as(t, ""), &v1.GetManifestRequest{})
	refusedAs(t, err, connect.CodeUnimplemented, v1.Cause_CAUSE_UNSPECIFIED)
	_, err = w.packages.CheckPackages(as(t, ""), &v1.CheckPackagesRequest{})
	refusedAs(t, err, connect.CodeUnauthenticated, v1.Cause_CAUSE_UNSPECIFIED)
	_, err = w.client.ExportAccount(as(t, p.token), &v1.ExportAccountRequest{})
	refusedAs(t, err, connect.CodeUnimplemented, v1.Cause_CAUSE_UNSPECIFIED)
	// A method with a rule on a server with no handler of its service — this one
	// has the account's alone —: its right is checked first.
	progress := apiv1connect.NewProgressServiceClient(connect.NewClient(connecthttp.NewTransport(http.DefaultClient, w.url)))
	_, err = progress.GetSkillMap(as(t, p.token), &v1.GetSkillMapRequest{ProfileId: "00000000-0000-4000-8000-000000000000"})
	refusedAs(t, err, connect.CodeNotFound, v1.Cause_CAUSE_NO_PROFILE)
	_, err = progress.GetSkillMap(as(t, p.token), &v1.GetSkillMapRequest{ProfileId: p.profileID})
	refusedAs(t, err, connect.CodeUnimplemented, v1.Cause_CAUSE_UNSPECIFIED)
}

// A request runs no longer than its time limit. The limit is the second the
// other tests take, which the checks before the handler fit in: one of 50 ms
// can run out in them on a slow runner, and the answer is then the checks'
// unavailable, by the contract, not the handler's deadline_exceeded.
func TestARequestEndsAtItsTimeLimit(t *testing.T) {
	w := newWorld(t, time.Second)
	p := w.person(t, "uid-slow")
	w.accounts.wait = true

	_, err := w.client.GetAccount(as(t, p.token), &v1.GetAccountRequest{})
	refusedAs(t, err, connect.CodeDeadlineExceeded, v1.Cause_CAUSE_UNSPECIFIED)
}

// JSON is taken and written with the protobuf names.
func TestJSONHasTheProtobufNames(t *testing.T) {
	w := newWorld(t, time.Second)
	p := w.person(t, "uid-json")

	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost,
		w.url+apiv1connect.AccountServiceGetAccountProcedure, strings.NewReader(`{"unknown_field": 1}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+p.token)
	answer, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer answer.Body.Close()
	var body map[string]map[string]any
	if err := json.NewDecoder(answer.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	if answer.StatusCode != http.StatusOK || body["account"]["account_id"] != p.accountID || body["account"]["pin_set"] != true {
		t.Errorf("GetAccount in JSON = %d %v, want the account by the protobuf names", answer.StatusCode, body)
	}
}

// The date of the last request is today after a request, written once a day.
func TestARequestTouchesItsAccount(t *testing.T) {
	w := newWorld(t, time.Second)
	p := w.person(t, "uid-touch")
	if _, err := w.pool.Exec(t.Context(), `UPDATE accounts SET last_request_on = DATE '2026-01-01' WHERE id = $1`, p.accountID); err != nil {
		t.Fatal(err)
	}

	if _, err := w.client.GetAccount(as(t, p.token), &v1.GetAccountRequest{}); err != nil {
		t.Fatal(err)
	}
	var today bool
	if err := w.pool.QueryRow(t.Context(),
		`SELECT last_request_on = (now() AT TIME ZONE 'UTC')::date FROM accounts WHERE id = $1`, p.accountID).Scan(&today); err != nil {
		t.Fatal(err)
	}
	if !today {
		t.Error("the date of the last request is not today")
	}
}

// The request's line names its method, code, cause and token class, and nothing
// of who asked: no UID, token or ID.
func TestTheLogLineHoldsNoIdentifier(t *testing.T) {
	w := newWorld(t, time.Second)
	p := w.person(t, "uid-logged-person")
	w.signin.Refuse("token-revoked-one", authn.Revoked, p.uid)

	_, _ = w.client.UpdateProfile(as(t, p.token), &v1.UpdateProfileRequest{ProfileId: p.profileID})
	_, _ = w.client.GetAccount(as(t, "token-revoked-one"), &v1.GetAccountRequest{})
	_, _ = w.client.UpdateProfile(as(t, p.token), &v1.UpdateProfileRequest{ProfileId: "00000000-0000-4000-8000-000000000000"})

	log := w.log.String()
	for _, secret := range []string{p.uid, p.token, p.accountID, p.profileID, "token-revoked-one"} {
		if strings.Contains(log, secret) {
			t.Errorf("the log holds %q:\n%s", secret, log)
		}
	}
	var lines []map[string]any
	for line := range strings.Lines(log) {
		var decoded map[string]any
		if err := json.Unmarshal([]byte(line), &decoded); err != nil {
			t.Fatalf("a line is not JSON: %q", line)
		}
		if _, lost := decoded["dropped_fields"]; lost {
			t.Errorf("a line lost fields to the guard: %v", decoded)
		}
		lines = append(lines, decoded)
	}
	want := []map[string]any{
		{"message": "request", "method": apiv1connect.AccountServiceUpdateProfileProcedure, "code": "ok"},
		{"message": "request", "method": apiv1connect.AccountServiceGetAccountProcedure, "code": "unauthenticated", "token_class": "revoked"},
		{"message": "request", "method": apiv1connect.AccountServiceUpdateProfileProcedure, "code": "not_found", "cause": "CAUSE_NO_PROFILE"},
	}
	if len(lines) != len(want) {
		t.Fatalf("lines = %v, want %d", lines, len(want))
	}
	for i, fields := range want {
		for name, value := range fields {
			if lines[i][name] != value {
				t.Errorf("line %d: %s = %v, want %v", i, name, lines[i][name], value)
			}
		}
		if _, timed := lines[i]["duration_ms"]; !timed {
			t.Errorf("line %d has no duration", i)
		}
	}
}

// A learning request asks for the profile's consent: none confirmed is "no
// consent"; a confirmed one lets it on; a database that does not answer is
// "unavailable".
func TestALearningRequestNeedsItsConsent(t *testing.T) {
	w := newWorld(t, time.Second)
	p := w.person(t, "uid-consent")

	ctx := rpc.WithCaller(t.Context(), rpc.Caller{AccountID: p.accountID})
	_, err := rpc.Learner(ctx, w.pool, p.profileID)
	refusedAs(t, err, connect.CodeFailedPrecondition, v1.Cause_CAUSE_NO_CONSENT)
	_, err = rpc.Learner(rpc.WithCaller(t.Context(), rpc.Caller{AccountID: "00000000-0000-0000-0000-000000000000"}), w.pool, p.profileID)
	refusedAs(t, err, connect.CodeNotFound, v1.Cause_CAUSE_NO_PROFILE)
	if _, err := w.pool.Exec(t.Context(), `INSERT INTO consents
		(account_id, profile_id, subject, state, age_category, country, confirmed_at)
		VALUES ($1, $2, 'adult', 'confirmed', 'adult', 'US', now())`, p.accountID, p.profileID); err != nil {
		t.Fatal(err)
	}
	if category, err := rpc.Learner(ctx, w.pool, p.profileID); err != nil || category != "adult" {
		t.Errorf("Learner with a confirmed consent = %q, %v; want adult", category, err)
	}
	// A learner who consents themselves in a country whose age rose above the one
	// the category was given by gives the age again first.
	if _, err := w.pool.Exec(t.Context(), `UPDATE profiles SET age_category = 'from_consent_to_18', country = 'AT', owner = false, ask_before_showing = true
		WHERE id = $1`, p.profileID); err != nil {
		t.Fatal(err)
	}
	if _, err := w.pool.Exec(t.Context(), `UPDATE consents SET applied = 13 WHERE profile_id = $1`, p.profileID); err != nil {
		t.Fatal(err)
	}
	_, err = rpc.Learner(ctx, w.pool, p.profileID)
	refusedAs(t, err, connect.CodeFailedPrecondition, v1.Cause_CAUSE_AGE_NEEDED)
	down := &flaky{DB: w.pool, failOn: "JOIN consents"}
	_, err = rpc.Learner(ctx, down, p.profileID)
	refusedAs(t, err, connect.CodeUnavailable, v1.Cause_CAUSE_UNSPECIFIED)
}

// panicking is a handler of AccountService that panics.
type panicking struct {
	apiv1connect.UnimplementedAccountServiceHandler
}

func (panicking) GetAccount(context.Context, *v1.GetAccountRequest) (*v1.GetAccountResponse, error) {
	panic("a handler's fault")
}

// A handler's panic is answered by the server's recovery, and its request still
// has its line, beside the line of the panic.
func TestAPanicOfAHandlerHasItsLine(t *testing.T) {
	rights, err := authz.Open(t.Context(), storetest.OpenFGAURL(t, true))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(rights.Close)
	pool := storetest.DB(t)
	signin := &authntest.Fake{}
	var buf syncBuffer
	log := logging.New(&buf, slog.LevelInfo)
	srv := rpc.NewServer(rpc.Deps{Signin: signin, DB: pool, Rights: rights, Log: log}, rpc.Handlers{Account: panicking{}})
	httpServer := httptest.NewServer(server.Routes(log, "", func(mux *http.ServeMux) { rpc.Mount(mux, srv) }))
	t.Cleanup(httpServer.Close)
	if _, err := pool.Exec(t.Context(), `INSERT INTO accounts (auth_uid) VALUES ('uid-panics')`); err != nil {
		t.Fatal(err)
	}
	signin.Accept("token-panics", authn.Token{UID: "uid-panics", AuthTime: time.Now()})

	client := apiv1connect.NewAccountServiceClient(connect.NewClient(connecthttp.NewTransport(httpServer.Client(), httpServer.URL)))
	if _, err := client.GetAccount(as(t, "token-panics"), &v1.GetAccountRequest{}); err == nil {
		t.Fatal("a panicking handler answered with no error")
	}
	log2 := buf.String()
	if !strings.Contains(log2, `"message":"request"`) || !strings.Contains(log2, `"code":"internal"`) ||
		!strings.Contains(log2, `"message":"panic"`) {
		t.Errorf("the log of a panic:\n%s", log2)
	}
}

// A request on a profile is its activity, written once a day.
func TestARequestOnAProfileTouchesIt(t *testing.T) {
	w := newWorld(t, time.Second)
	p := w.person(t, "uid-touch-profile")
	if _, err := w.pool.Exec(t.Context(), `UPDATE profiles SET active_on = DATE '2026-01-01' WHERE id = $1`, p.profileID); err != nil {
		t.Fatal(err)
	}
	version := func() string {
		t.Helper()
		var xmin string
		if err := w.pool.QueryRow(t.Context(), `SELECT xmin::text FROM profiles WHERE id = $1`, p.profileID).Scan(&xmin); err != nil {
			t.Fatal(err)
		}
		return xmin
	}
	for range 2 {
		if _, err := w.client.UpdateProfile(as(t, p.token), &v1.UpdateProfileRequest{ProfileId: p.profileID}); err != nil {
			t.Fatal(err)
		}
	}
	var today bool
	if err := w.pool.QueryRow(t.Context(),
		`SELECT active_on = (now() AT TIME ZONE 'UTC')::date FROM profiles WHERE id = $1`, p.profileID).Scan(&today); err != nil {
		t.Fatal(err)
	}
	if !today {
		t.Error("the date of the profile's activity is not today")
	}
	before := version()
	if _, err := w.client.UpdateProfile(as(t, p.token), &v1.UpdateProfileRequest{ProfileId: p.profileID}); err != nil {
		t.Fatal(err)
	}
	if version() != before {
		t.Error("a second request of the day wrote the profile's date again")
	}
}

// The repeat of a deletion whose tuple was left deletes the tuple, and is told
// "no profile"; another request on a dangling tuple leaves it to the job.
func TestADeletionsRepeatDropsTheDanglingTuple(t *testing.T) {
	w := newWorld(t, time.Second)
	p := w.person(t, "uid-dangling")
	if _, err := w.pool.Exec(t.Context(), `DELETE FROM profiles WHERE id = $1`, p.profileID); err != nil {
		t.Fatal(err)
	}
	_, err := w.client.UpdateProfile(as(t, p.token), &v1.UpdateProfileRequest{ProfileId: p.profileID})
	refusedAs(t, err, connect.CodeNotFound, v1.Cause_CAUSE_NO_PROFILE)
	if can, err := w.rights.Can(t.Context(), p.accountID, authz.CanManage, p.profileID); err != nil || !can {
		t.Fatalf("the tuple after a change = %v, %v; want it left", can, err)
	}
	_, err = w.client.DeleteProfile(as(t, p.token), &v1.DeleteProfileRequest{ProfileId: p.profileID})
	refusedAs(t, err, connect.CodeNotFound, v1.Cause_CAUSE_NO_PROFILE)
	if can, err := w.rights.Can(t.Context(), p.accountID, authz.CanManage, p.profileID); err != nil || can {
		t.Errorf("the tuple after the deletion's repeat = %v, %v; want it deleted", can, err)
	}
}

// A dangling tuple is the deletion's to drop only with its fresh sign-in.
func TestADanglingTupleIsNotDroppedWithoutAFreshSignIn(t *testing.T) {
	w := newWorld(t, time.Second)
	p := w.person(t, "uid-dangling-stale")
	if _, err := w.pool.Exec(t.Context(), `DELETE FROM profiles WHERE id = $1`, p.profileID); err != nil {
		t.Fatal(err)
	}
	w.signin.Accept(p.token, authn.Token{UID: p.uid, AuthTime: time.Now().Add(-time.Hour)})
	_, err := w.client.DeleteProfile(as(t, p.token), &v1.DeleteProfileRequest{ProfileId: p.profileID})
	refusedAs(t, err, connect.CodeNotFound, v1.Cause_CAUSE_NO_PROFILE)
	if can, err := w.rights.Can(t.Context(), p.accountID, authz.CanManage, p.profileID); err != nil || !can {
		t.Errorf("the tuple = %v, %v; want it left for a fresh sign-in or the job", can, err)
	}
}

// A message larger than MaxMessage is refused resource_exhausted before it is
// decoded, whatever its method, with no Refusal.
func TestAMessageLargerThanTheLimitIsRefused(t *testing.T) {
	t.Parallel()

	w := newWorld(t, time.Second)
	digest := "sha256:" + strings.Repeat("0", 64)
	digests := make([]string, rpc.MaxMessage/len(digest)+1)
	for i := range digests {
		digests[i] = digest
	}
	p := w.person(t, "uid-large")
	_, err := w.packages.CheckPackages(as(t, p.token), &v1.CheckPackagesRequest{PackageDigests: digests})
	refusedAs(t, err, connect.CodeResourceExhausted, v1.Cause_CAUSE_UNSPECIFIED)
}

// A request that called AI names the cause of its outcome in its line, and each
// model of each call has a line of its usage, with its own time, retries and
// first text — or, when no model answered, one line of how the call ended.
func TestTheCallsOfAIAreLoggedBesideTheirRequest(t *testing.T) {
	t.Parallel()

	w := newWorld(t, time.Second)
	w.accounts.ai = true
	p := w.person(t, "uid-ai")
	if _, err := w.client.CreateAccount(as(t, p.token), &v1.CreateAccountRequest{}); err != nil {
		t.Fatal(err)
	}
	log := w.log.String()
	for _, want := range []string{
		`"outcome_cause":"CAUSE_AI_FAILURE"`,
		`"key_check":"unanswered"`,
		`"message":"ai_usage","method":"/novatrail.api.v1.AccountService/CreateAccount","provider":"anthropic","model":"claude-opus-5-5","input_tokens":1200,"cache_write_tokens":2100,"cache_read_tokens":700,"output_tokens":40,"thinking_tokens":300,"ai_outcome":"answered","duration_ms":1500,"cost_micro_usd":0,"billed":false,"model_ms":1400,"retries":1,"first_token_ms":900`,
		`"message":"ai_usage","method":"/novatrail.api.v1.AccountService/CreateAccount","ai_outcome":"not_admitted","duration_ms":0`,
		`"severity":"WARNING","message":"failure","moment":"check_progress","error_kind":`,
	} {
		if !strings.Contains(log, want) {
			t.Errorf("the log has no %s:\n%s", want, log)
		}
	}
}

// viewerRights is a store of rights by which the account holds can_view on its
// profiles and never can_learn, as a viewer does; viewFails makes the asking of
// can_view fail.
type viewerRights struct {
	*authz.Rights
	viewFails atomic.Bool
}

func (r *viewerRights) Can(ctx context.Context, accountID string, right authz.Right, profileID string) (bool, error) {
	switch {
	case right == authz.CanLearn:
		return false, nil
	case right == authz.CanView && r.viewFails.Load():
		return false, errDown
	}
	return r.Rights.Can(ctx, accountID, right, profileID)
}

// The cognitive map takes its right by the action its request names: a viewer
// who holds can_view alone gets through as an adult, and is denied the
// learner's action; an action of neither is malformed, and with no right at
// all there is no profile to see.
func TestARightByTheActionIsTheActions(t *testing.T) {
	var viewer viewerRights
	w := newWorld(t, time.Second, func(d *rpc.Deps) {
		viewer.Rights = d.Rights.(*authz.Rights)
		d.Rights = &viewer
	})
	p := w.person(t, "uid-viewer")
	other := w.person(t, "uid-not-viewed")
	progress := apiv1connect.NewProgressServiceClient(connect.NewClient(connecthttp.NewTransport(http.DefaultClient, w.url)))
	mapOf := func(profile string, action v1.Action) error {
		_, err := progress.GetCognitiveMap(as(t, p.token), &v1.GetCognitiveMapRequest{ProfileId: profile, Action: action})
		return err
	}

	// Let through, the handler of the test's server answers unimplemented.
	refusedAs(t, mapOf(p.profileID, v1.Action_ACTION_ADULT), connect.CodeUnimplemented, v1.Cause_CAUSE_UNSPECIFIED)
	refusedAs(t, mapOf(p.profileID, v1.Action_ACTION_LEARNING), connect.CodePermissionDenied, v1.Cause_CAUSE_UNSPECIFIED)
	refusedAs(t, mapOf(p.profileID, v1.Action_ACTION_UNSPECIFIED), connect.CodeInvalidArgument, v1.Cause_CAUSE_UNSPECIFIED)
	for _, action := range []v1.Action{v1.Action_ACTION_ADULT, v1.Action_ACTION_LEARNING} {
		refusedAs(t, mapOf(other.profileID, action), connect.CodeNotFound, v1.Cause_CAUSE_NO_PROFILE)
	}
	if _, err := w.pool.Exec(t.Context(), `DELETE FROM profiles WHERE id = $1`, p.profileID); err != nil {
		t.Fatal(err)
	}
	refusedAs(t, mapOf(p.profileID, v1.Action_ACTION_LEARNING), connect.CodeNotFound, v1.Cause_CAUSE_NO_PROFILE)
	viewer.viewFails.Store(true)
	refusedAs(t, mapOf(other.profileID, v1.Action_ACTION_LEARNING), connect.CodeUnavailable, v1.Cause_CAUSE_UNSPECIFIED)
}

// A report of a problem goes by its action beside the portrait's letter alone:
// a viewer who holds can_view alone reports the letter as an adult, and is
// denied the learner's action; an action of neither is malformed. Beside an
// attempt the action is not read: the report takes can_learn, and the viewer
// has no profile to report on.
func TestAReportOfTheLetterGoesByTheAction(t *testing.T) {
	var viewer viewerRights
	w := newWorld(t, time.Second, func(d *rpc.Deps) {
		viewer.Rights = d.Rights.(*authz.Rights)
		d.Rights = &viewer
	})
	p := w.person(t, "uid-letter-viewer")
	attempts := apiv1connect.NewAttemptServiceClient(connect.NewClient(connecthttp.NewTransport(http.DefaultClient, w.url)))
	report := func(reply v1.TutorReply, action v1.Action) error {
		_, err := attempts.ReportProblem(as(t, p.token), &v1.ReportProblemRequest{ProfileId: p.profileID, Reply: reply, Action: action})
		return err
	}

	// Let through, the handler of the test's server answers unimplemented.
	letter := v1.TutorReply_TUTOR_REPLY_PORTRAIT_LETTER
	refusedAs(t, report(letter, v1.Action_ACTION_ADULT), connect.CodeUnimplemented, v1.Cause_CAUSE_UNSPECIFIED)
	refusedAs(t, report(letter, v1.Action_ACTION_LEARNING), connect.CodePermissionDenied, v1.Cause_CAUSE_UNSPECIFIED)
	refusedAs(t, report(letter, v1.Action_ACTION_UNSPECIFIED), connect.CodeInvalidArgument, v1.Cause_CAUSE_UNSPECIFIED)
	for _, action := range []v1.Action{v1.Action_ACTION_ADULT, v1.Action_ACTION_UNSPECIFIED} {
		refusedAs(t, report(v1.TutorReply_TUTOR_REPLY_RUNG, action), connect.CodeNotFound, v1.Cause_CAUSE_NO_PROFILE)
	}
}
