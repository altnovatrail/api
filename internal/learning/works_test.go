package learning_test

import (
	"encoding/base64"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	v1 "github.com/altnovatrail/spec/contracts/novatrail/api/v1"
	"github.com/altnovatrail/spec/types/formatv0"
	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/altnovatrail/api/internal/config"
	"github.com/altnovatrail/api/internal/learning"
	"github.com/altnovatrail/api/internal/packages/packagestest"
	"github.com/altnovatrail/api/internal/rpc"
)

// signature is what the picture of a stored work begins with: PNG's.
const signature = "\x89PNG\r\n\x1a\n"

// storedWork is a synthetic work of the attempt with the history, one
// submission and a picture.
func storedWork(attempt, history string) *v1.StoredWork {
	return &v1.StoredWork{AttemptId: attempt, History: []byte(history),
		Submissions: []*v1.WorkSubmission{{Context: []byte(`{"answer_slot":1}`), HistoryLength: 2}},
		Picture:     []byte(signature + "the strokes")}
}

// sizeOf is the size of the work, as StoredWork counts it.
func sizeOf(work *v1.StoredWork) int64 {
	size := len(work.GetHistory()) + len(work.GetPicture())
	for _, s := range work.GetSubmissions() {
		size += len(s.GetContext())
	}
	return int64(size)
}

// asked opens the record of the consent to the storage of works that was asked
// on its own before, of whoever consents for the profile now.
func (w *world) asked(t *testing.T, profile string) {
	t.Helper()
	w.exec(t, `INSERT INTO work_storage_consents (profile_id, giver, text_version, on_at)
		SELECT profile_id, giver, 1, now() FROM consents WHERE profile_id = $1`, profile)
}

// named makes version the one the profile's consent stands on: of the policy, at
// the owner's profile, and of the text of the consent at a learner's.
func (w *world) named(t *testing.T, l learner, profile string, version int) {
	t.Helper()
	if profile == l.adult {
		w.exec(t, `UPDATE account_texts SET version = $2 WHERE account_id = $1 AND text_id = 'privacy-policy'`, l.accountID, version)
		return
	}
	w.exec(t, `UPDATE consents SET text_version = $2 WHERE profile_id = $1`, profile, version)
}

func (w *world) put(l learner, profile string, work *v1.StoredWork) (*v1.StoredWorkInfo, error) {
	res, err := w.works.PutWork(l.ctx, &v1.PutWorkRequest{ProfileId: profile, Work: work})
	return res.GetWork(), err
}

func (w *world) list(t *testing.T, l learner, profile string) []string {
	t.Helper()
	res, err := w.works.ListWorks(l.ctx, &v1.ListWorksRequest{ProfileId: profile, Action: v1.Action_ACTION_LEARNING})
	if err != nil {
		t.Fatal(err)
	}
	var attempts []string
	for _, work := range res.GetWorks() {
		attempts = append(attempts, work.GetAttemptId())
	}
	return attempts
}

// kept is how many works of the profile the database keeps.
func (w *world) kept(t *testing.T, profile string) int {
	t.Helper()
	var n int
	if err := w.pool.QueryRow(t.Context(), `SELECT count(*) FROM works WHERE profile_id = $1`, profile).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// A work is kept as it was put, with its kind by the attempt's task and when it
// was kept, and with no field the contract does not name; the last one put
// stands. It is listed newest first and read whole, by the learner and by the
// adult with can_manage, and no request erases it; neither its history nor its
// picture reaches the log.
func TestAWorkIsKeptListedAndRead(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	l := w.learner(t)
	w.asked(t, l.adult)
	digest := string(w.current.Digest)
	apples := w.attempt(t, l.adult, digest, "apples")
	grownUps := w.attempt(t, l.adult, digest, "grown-ups")
	sent := storedWork(apples, `[{"mark":"of the history"}]`)
	sent.Kind, sent.StoredAt = v1.WorkKind_WORK_KIND_DRAWING, timestamppb.New(time.Unix(0, 0))
	sent.ProtoReflect().SetUnknown(protowire.AppendBytes(protowire.AppendTag(nil, 99, protowire.BytesType), []byte("not named")))
	before := time.Now().Add(-time.Second)
	first, err := w.put(l, l.adult, sent)
	if err != nil || first.GetAttemptId() != apples || first.GetKind() != v1.WorkKind_WORK_KIND_HANDWRITING ||
		first.GetSizeBytes() != sizeOf(sent) || first.GetStoredAt().AsTime().Before(before) {
		t.Fatalf("PutWork = %v, %v; want a handwriting of %d bytes kept now", first, err, sizeOf(sent))
	}
	w.clock.move(time.Minute)
	second, err := w.put(l, l.adult, storedWork(grownUps, `[]`))
	if err != nil || second.GetKind() != v1.WorkKind_WORK_KIND_HANDWRITING {
		t.Fatalf("PutWork of grown-ups = %v, %v; want a handwriting", second, err)
	}
	listed, err := w.works.ListWorks(l.ctx, &v1.ListWorksRequest{ProfileId: l.adult, Action: v1.Action_ACTION_LEARNING})
	if err != nil || len(listed.GetWorks()) != 2 || !proto.Equal(listed.GetWorks()[0], second) || !proto.Equal(listed.GetWorks()[1], first) {
		t.Fatalf("ListWorks = %v, %v; want grown-ups, then apples", listed, err)
	}
	got, err := w.works.GetWork(l.ctx, &v1.GetWorkRequest{ProfileId: l.adult, AttemptId: apples, Action: v1.Action_ACTION_LEARNING})
	want := storedWork(apples, `[{"mark":"of the history"}]`)
	want.Kind, want.StoredAt = v1.WorkKind_WORK_KIND_HANDWRITING, first.GetStoredAt()
	if err != nil || !proto.Equal(got.GetWork(), want) {
		t.Fatalf("GetWork = %v, %v; want %v, with no field the contract does not name", got, err, want)
	}

	// The last one put stands, and is the newest.
	w.clock.move(time.Minute)
	if _, err := w.put(l, l.adult, storedWork(apples, `[1, 2]`)); err != nil {
		t.Fatal(err)
	}
	if got := w.list(t, l, l.adult); len(got) != 2 || got[0] != apples || got[1] != grownUps {
		t.Errorf("the works = %v, want the handwriting put again first", got)
	}
	got, err = w.works.GetWork(l.ctx, &v1.GetWorkRequest{ProfileId: l.adult, AttemptId: apples, Action: v1.Action_ACTION_ADULT})
	if err != nil || string(got.GetWork().GetHistory()) != `[1, 2]` || !got.GetWork().GetStoredAt().AsTime().After(first.GetStoredAt().AsTime()) {
		t.Errorf("GetWork by the adult = %v, %v; want the last one put", got, err)
	}
	if res, err := w.works.ListWorks(l.ctx, &v1.ListWorksRequest{ProfileId: l.adult, Action: v1.Action_ACTION_ADULT}); err != nil || len(res.GetWorks()) != 2 {
		t.Errorf("ListWorks by the adult = %v, %v; want both", res, err)
	}

	// An adult without can_manage is refused with no Refusal, and an action not
	// named is malformed.
	w.denyManage.Store(true)
	_, err = w.works.ListWorks(l.ctx, &v1.ListWorksRequest{ProfileId: l.adult, Action: v1.Action_ACTION_ADULT})
	refusedAs(t, err, connect.CodePermissionDenied, v1.Cause_CAUSE_UNSPECIFIED)
	_, err = w.works.GetWork(l.ctx, &v1.GetWorkRequest{ProfileId: l.adult, AttemptId: apples, Action: v1.Action_ACTION_ADULT})
	refusedAs(t, err, connect.CodePermissionDenied, v1.Cause_CAUSE_UNSPECIFIED)
	w.denyManage.Store(false)
	_, err = w.works.ListWorks(l.ctx, &v1.ListWorksRequest{ProfileId: l.adult})
	refusedAs(t, err, connect.CodeInvalidArgument, v1.Cause_CAUSE_UNSPECIFIED)

	// The build in production before asks to erase one work: no request does.
	_, err = w.works.DeleteWork(l.ctx, &v1.DeleteWorkRequest{ProfileId: l.adult, AttemptId: apples, Action: v1.Action_ACTION_ADULT})
	if connect.CodeOf(err) != connect.CodeUnimplemented || w.kept(t, l.adult) != 2 {
		t.Errorf("DeleteWork = %v, %d kept; want it unimplemented and both kept", err, w.kept(t, l.adult))
	}
	other := w.attempt(t, l.child, digest, "apples")
	for _, attempt := range []string{"not an ID", "00000000-0000-0000-0000-000000000000", other} {
		_, err := w.works.GetWork(l.ctx, &v1.GetWorkRequest{ProfileId: l.adult, AttemptId: attempt, Action: v1.Action_ACTION_LEARNING})
		refusedAs(t, err, connect.CodeNotFound, v1.Cause_CAUSE_NOT_FOUND)
	}

	log := w.log.String()
	if strings.Contains(log, "of the history") || strings.Contains(log, "answer_slot") ||
		strings.Contains(log, base64.StdEncoding.EncodeToString(sent.GetPicture())) || strings.Contains(log, "the strokes") {
		t.Errorf("the log holds a stored work: %s", log)
	}
	if !strings.Contains(log, `"method":"/novatrail.api.v1.WorkService/PutWork","code":"ok"`) {
		t.Errorf("the log has no line of PutWork: %s", log)
	}
}

// A work is refused by its size, 4 MiB at most, before its form, which the
// contract names; the work kept before stays. A work of an attempt that is not
// the profile's is "not found", one the consent does not name "not in the
// consent", and one of a package whose digest the index does not know is unavailable.
func TestAWorkIsRefusedBySizeFormAndState(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	l := w.learner(t)
	digest := string(w.current.Digest)
	a := w.attempt(t, l.adult, digest, "apples")
	w.named(t, l, l.adult, 6)
	_, err := w.put(l, l.adult, storedWork(a, `[]`))
	refusedAs(t, err, connect.CodeFailedPrecondition, v1.Cause_CAUSE_NOT_IN_CONSENT)
	w.named(t, l, l.adult, 7)

	largest := storedWork(a, `[]`)
	largest.Picture = append(largest.Picture, make([]byte, learning.MaxWork-sizeOf(largest))...)
	if info, err := w.put(l, l.adult, largest); err != nil || info.GetSizeBytes() != learning.MaxWork {
		t.Fatalf("PutWork of 4 MiB = %v, %v; want it kept", info, err)
	}
	for name, over := range map[string]func(*v1.StoredWork){
		"a picture a byte over": func(work *v1.StoredWork) { work.Picture = append(work.Picture, 0) },
		"a context more": func(work *v1.StoredWork) {
			work.Submissions = append(work.Submissions, &v1.WorkSubmission{Context: []byte(`{}`)})
		},
		"a malformed one over": func(work *v1.StoredWork) { work.History = []byte("[ \n") },
	} {
		work := proto.Clone(largest).(*v1.StoredWork)
		over(work)
		_, err := w.put(l, l.adult, work)
		t.Run(name, func(t *testing.T) { refusedAs(t, err, connect.CodeInvalidArgument, v1.Cause_CAUSE_WORK_TOO_LARGE) })
	}
	got, err := w.works.GetWork(l.ctx, &v1.GetWorkRequest{ProfileId: l.adult, AttemptId: a, Action: v1.Action_ACTION_LEARNING})
	if err != nil || sizeOf(got.GetWork()) != learning.MaxWork {
		t.Errorf("GetWork after the refusals = %v; want the work of 4 MiB", err)
	}

	for name, malform := range map[string]func(*v1.StoredWork){
		"a history not JSON":   func(work *v1.StoredWork) { work.History = []byte(`[`) },
		"a history an object":  func(work *v1.StoredWork) { work.History = []byte(`{}`) },
		"no history":           func(work *v1.StoredWork) { work.History = nil },
		"a history not UTF-8":  func(work *v1.StoredWork) { work.History = []byte("[\"\xff\"]") },
		"a context an array":   func(work *v1.StoredWork) { work.Submissions[0].Context = []byte(`[]`) },
		"a context not JSON":   func(work *v1.StoredWork) { work.Submissions[0].Context = []byte(`{"a"`) },
		"a context not UTF-8":  func(work *v1.StoredWork) { work.Submissions[0].Context = []byte("{\"a\":\"\xff\"}") },
		"a count below zero":   func(work *v1.StoredWork) { work.Submissions[0].HistoryLength = -1 },
		"no picture":           func(work *v1.StoredWork) { work.Picture = nil },
		"a width below zero":   func(work *v1.StoredWork) { work.StatementWidth = -1 },
		"a picture not of PNG": func(work *v1.StoredWork) { work.Picture = []byte("GIF89a, the strokes") },
	} {
		work := storedWork(a, `[]`)
		malform(work)
		_, err := w.put(l, l.adult, work)
		t.Run(name, func(t *testing.T) { refusedAs(t, err, connect.CodeInvalidArgument, v1.Cause_CAUSE_UNSPECIFIED) })
	}
	if _, err := w.put(l, l.adult, &v1.StoredWork{AttemptId: a, History: []byte(" [] "), Picture: []byte(signature)}); err != nil {
		t.Errorf("PutWork of a work with no submission = %v, want it kept", err)
	}

	other := w.attempt(t, l.child, digest, "apples")
	for _, attempt := range []string{"", "not an ID", "00000000-0000-0000-0000-000000000000", other} {
		_, err := w.put(l, l.adult, storedWork(attempt, `[]`))
		refusedAs(t, err, connect.CodeNotFound, v1.Cause_CAUSE_NOT_FOUND)
	}
	_, err = w.put(l, l.adult, storedWork(w.attempt(t, l.adult, unknown, "apples"), `[]`))
	refusedAs(t, err, connect.CodeUnavailable, v1.Cause_CAUSE_PACKAGE_UNKNOWN)
	waiting := w.child(t, l, "under_13", false)
	_, err = w.put(l, waiting, storedWork(a, `[]`))
	refusedAs(t, err, connect.CodeFailedPrecondition, v1.Cause_CAUSE_NO_CONSENT)
	kept, err := w.works.ListWorks(l.ctx, &v1.ListWorksRequest{ProfileId: waiting, Action: v1.Action_ACTION_ADULT})
	if err != nil || len(kept.GetWorks()) != 0 {
		t.Errorf("ListWorks of the profile that waits = %v, %v; want none", kept, err)
	}
}

// Two devices with one attempt open: each goes on from the work the server
// keeps, and neither writes over the other's. The second, which has not seen
// what the first put, is refused and reads it, with the width its statement was
// drawn at, by the time the open attempt names; and a work gone meanwhile does
// not come back by a device that knew it.
func TestTwoDevicesDoNotWriteOverEachOthersWork(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	l := w.learner(t)
	w.asked(t, l.adult)
	a := w.attempt(t, l.adult, string(w.current.Digest), "apples")
	over := func(history string, replaces *v1.PutWorkRequest) (*timestamppb.Timestamp, error) {
		work := storedWork(a, history)
		work.StatementWidth = 800
		req := &v1.PutWorkRequest{ProfileId: l.adult, Work: work}
		if replaces != nil {
			req.Replaces = replaces.Replaces
		}
		res, err := w.works.PutWork(l.ctx, req)
		return res.GetWork().GetStoredAt(), err
	}
	none := &v1.PutWorkRequest{Replaces: &v1.PutWorkRequest_ReplacesNone{ReplacesNone: true}}
	at := func(ts *timestamppb.Timestamp) *v1.PutWorkRequest {
		return &v1.PutWorkRequest{Replaces: &v1.PutWorkRequest_ReplacesStoredAt{ReplacesStoredAt: ts}}
	}
	storedAt := func() *timestamppb.Timestamp {
		res, err := w.learning.GetOpenAttempt(l.ctx, &v1.GetOpenAttemptRequest{ProfileId: l.adult, AttemptId: a})
		if err != nil {
			t.Fatal(err)
		}
		return res.GetAttempt().GetWorkStoredAt()
	}
	if got := storedAt(); got != nil {
		t.Errorf("work_stored_at with no work kept = %v, want none", got)
	}

	tablet, err := over(`[1]`, none)
	if err != nil {
		t.Fatal(err)
	}
	if got := storedAt(); !proto.Equal(got, tablet) {
		t.Errorf("work_stored_at = %v, want %v", got, tablet)
	}
	// The computer never saw the tablet's work: it is refused, and reads it.
	_, err = over(`[2]`, none)
	refusedAs(t, err, connect.CodeFailedPrecondition, v1.Cause_CAUSE_WORK_CHANGED)
	got, err := w.works.GetWork(l.ctx, &v1.GetWorkRequest{ProfileId: l.adult, AttemptId: a, Action: v1.Action_ACTION_LEARNING})
	if err != nil || string(got.GetWork().GetHistory()) != `[1]` || got.GetWork().GetStatementWidth() != 800 {
		t.Fatalf("GetWork after the refusal = %v, %v; want the tablet's work, 800 px wide", got, err)
	}
	computer, err := over(`[1, 2]`, at(tablet))
	if err != nil {
		t.Fatalf("PutWork of the work gone on from the tablet's = %v, want it kept", err)
	}
	// The tablet, which still knows its own, is refused in its turn.
	_, err = over(`[1, 3]`, at(tablet))
	refusedAs(t, err, connect.CodeFailedPrecondition, v1.Cause_CAUSE_WORK_CHANGED)

	w.exec(t, `DELETE FROM works WHERE profile_id = $1`, l.adult)
	_, err = over(`[1, 2]`, at(computer))
	refusedAs(t, err, connect.CodeFailedPrecondition, v1.Cause_CAUSE_WORK_CHANGED)
	if n := w.kept(t, l.adult); n != 0 {
		t.Errorf("%d works kept once the work was gone, want none", n)
	}
	for name, malformed := range map[string]*v1.PutWorkRequest{
		"the first of times":  at(timestamppb.New(time.Time{})),
		"none said false":     {Replaces: &v1.PutWorkRequest_ReplacesNone{}},
		"a time out of range": at(&timestamppb.Timestamp{Nanos: -1}),
	} {
		_, err := over(`[]`, malformed)
		t.Run(name, func(t *testing.T) { refusedAs(t, err, connect.CodeInvalidArgument, v1.Cause_CAUSE_UNSPECIFIED) })
	}
}

// The deletion of the profile or of the account takes its works with it.
func TestTheWorksGoWithTheProfile(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	l := w.learner(t)
	digest := string(w.current.Digest)
	a := w.attempt(t, l.adult, digest, "apples")
	w.asked(t, l.adult)
	if _, err := w.put(l, l.adult, storedWork(a, `[]`)); err != nil {
		t.Fatal(err)
	}
	if _, err := w.accounts.DeleteProfile(l.ctx, &v1.DeleteProfileRequest{ProfileId: l.adult}); err != nil {
		t.Fatal(err)
	}
	if n := w.kept(t, l.adult); n != 0 {
		t.Errorf("the deleted profile's works = %d, want none", n)
	}

	m := w.learner(t)
	b := w.attempt(t, m.adult, digest, "apples")
	w.asked(t, m.adult)
	if _, err := w.put(m, m.adult, storedWork(b, `[]`)); err != nil {
		t.Fatal(err)
	}
	if _, err := w.accounts.DeleteAccount(m.ctx, &v1.DeleteAccountRequest{}); err != nil {
		t.Fatal(err)
	}
	if n := w.kept(t, m.adult); n != 0 {
		t.Errorf("the deleted account's works = %d, want none", n)
	}
}

// A profile that is none, or another account's, is "no profile" at each method,
// before anything is read of it.
func TestTheWorksOfAProfileNotTheAccountsAreNoProfile(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	l := w.learner(t)
	other := w.learner(t)
	attempt := w.attempt(t, other.adult, string(w.current.Digest), "apples")
	adult := v1.Action_ACTION_ADULT
	for _, profile := range []string{"00000000-0000-0000-0000-000000000000", other.adult} {
		for name, call := range map[string]func() error{
			"PutWork": func() error {
				_, err := w.put(l, profile, storedWork(attempt, `[]`))
				return err
			},
			"ListWorks": func() error {
				_, err := w.works.ListWorks(l.ctx, &v1.ListWorksRequest{ProfileId: profile, Action: adult})
				return err
			},
			"GetWork": func() error {
				_, err := w.works.GetWork(l.ctx, &v1.GetWorkRequest{ProfileId: profile, AttemptId: attempt, Action: adult})
				return err
			},
		} {
			t.Run(name, func(t *testing.T) { refusedAs(t, call(), connect.CodeNotFound, v1.Cause_CAUSE_NO_PROFILE) })
		}
	}
}

// The works of a profile are kept where the text its consent stands on names
// them: a parent's consent, the learner's own, and, of the owner's profile, the
// policy the owner accepted. Under a version from before, a work is refused, "not
// in the consent", and stays the device's, until a yes to one that names them;
// but where the storage was asked on its own before and is still consented to by
// the same person, the works go on being kept.
func TestTheWorksAreKeptWhereTheConsentNamesThem(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	l := w.learner(t)
	teen := w.child(t, l, "from_consent_to_18", true)
	for name, tc := range map[string]struct {
		profile string
		giver   string
		// names is the first version that names the works.
		names int
	}{
		"a parent's consent":       {l.child, "parent", 3},
		"the learner's own":        {teen, "learner", 3},
		"the policy, by the owner": {l.adult, "owner", 7},
	} {
		a := w.attempt(t, tc.profile, string(w.current.Digest), "apples")
		put := func() error {
			_, err := w.put(l, tc.profile, storedWork(a, `[]`))
			return err
		}
		refuse := func(when string) {
			t.Helper()
			t.Log(name, when)
			refusedAs(t, put(), connect.CodeFailedPrecondition, v1.Cause_CAUSE_NOT_IN_CONSENT)
		}
		w.named(t, l, tc.profile, tc.names-1)
		refuse("under a version that names no works")

		// The storage of the one before the learner's own consent is not theirs.
		other := "parent"
		if tc.giver == other {
			other = "learner"
		}
		w.exec(t, `INSERT INTO work_storage_consents (profile_id, giver, text_version, on_at) VALUES ($1, $2, 1, now())`, tc.profile, other)
		refuse("with the storage another person consented to")
		w.exec(t, `DELETE FROM work_storage_consents WHERE profile_id = $1`, tc.profile)
		w.exec(t, `INSERT INTO work_storage_consents (profile_id, giver, text_version, on_at, off_at)
			VALUES ($1, $2, 1, now(), now())`, tc.profile, tc.giver)
		refuse("with the storage switched off")
		w.asked(t, tc.profile)
		if err := put(); err != nil {
			t.Errorf("%s: with the storage consented to before PutWork = %v, want it kept", name, err)
		}
		w.exec(t, `UPDATE work_storage_consents SET off_at = now() WHERE profile_id = $1 AND off_at IS NULL`, tc.profile)
		refuse("with it switched off since")

		w.named(t, l, tc.profile, tc.names)
		if err := put(); err != nil {
			t.Errorf("%s: under a version that names them PutWork = %v, want it kept", name, err)
		}
	}
}

// A work of an attempt whose package the image does not hold — out of the
// window of format versions — keeps the kind of the work kept of it before, and
// with none is refused CAUSE_VERSION_NOT_GIVEN.
func TestAWorkOfAPackageOutOfTheWindowKeepsItsKind(t *testing.T) {
	t.Parallel()

	built(t)
	const old = formatv0.Digest("sha256:00000000000000000000000000000000000000000000000000000000000000a1")
	set := packagestest.Set(t, packagestest.Entry{Pkg: current, Release: "v0.2.0"},
		packagestest.Entry{ID: "example/old", Version: "0.1.0", Format: "0.3", Digest: old, Release: "v0.1.0"})
	// The second world cannot read the kind kept.
	for _, failOn := range []string{"", "SELECT kind FROM works"} {
		var wrap []func(*pgxpool.Pool) rpc.DB
		if failOn != "" {
			wrap = append(wrap, func(p *pgxpool.Pool) rpc.DB { return &failing{Pool: p, failOn: failOn} })
		}
		w := worldOn(t, set, gate(t, "", config.RungFull), nil, wrap...)
		l := w.learner(t)
		w.asked(t, l.adult)
		a := w.attempt(t, l.adult, string(old), "apples")
		_, err := w.put(l, l.adult, storedWork(a, `[]`))
		if failOn != "" {
			refusedAs(t, err, connect.CodeUnavailable, v1.Cause_CAUSE_UNSPECIFIED)
			continue
		}
		refusedAs(t, err, connect.CodeFailedPrecondition, v1.Cause_CAUSE_VERSION_NOT_GIVEN)
		w.exec(t, `INSERT INTO works (profile_id, attempt_id, kind, size_bytes, work, stored_at)
			VALUES ($1, $2, 'drawing', 0, '', now())`, l.adult, a)
		if info, err := w.put(l, l.adult, storedWork(a, `[]`)); err != nil || info.GetKind() != v1.WorkKind_WORK_KIND_DRAWING {
			t.Errorf("PutWork again = %v, %v; want the drawing it was", info, err)
		}
	}
}

// Each statement of a request on the works that fails makes that request
// unavailable, and so does a work kept whose bytes cannot be read.
func TestTheWorksOnADatabaseThatFailsAreUnavailable(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct{ failOn, request string }{
		{"SELECT package_digest", "PutWork"}, {"work_storage_consents", "PutWork"}, {"FOR KEY SHARE", "PutWork"}, {"INSERT INTO works", "PutWork"},
		{"SELECT w.attempt_id, w.kind", "ListWorks"}, {"coalesce(c.applied, 0)", "ListWorks"}, {"SELECT kind, size_bytes", "GetWork"},
	} {
		t.Run(tc.failOn, func(t *testing.T) {
			t.Parallel()

			w := newWorld(t, func(p *pgxpool.Pool) rpc.DB { return &failing{Pool: p, failOn: tc.failOn} })
			l := w.learner(t)
			w.asked(t, l.adult)
			a := w.attempt(t, l.adult, string(w.current.Digest), "apples")
			requests := map[string]func() error{
				"PutWork": func() error {
					_, err := w.put(l, l.adult, storedWork(a, `[]`))
					return err
				},
				"ListWorks": func() error {
					_, err := w.works.ListWorks(l.ctx, &v1.ListWorksRequest{ProfileId: l.adult, Action: v1.Action_ACTION_LEARNING})
					return err
				},
				"GetWork": func() error {
					_, err := w.works.GetWork(l.ctx, &v1.GetWorkRequest{ProfileId: l.adult, AttemptId: a, Action: v1.Action_ACTION_LEARNING})
					return err
				},
			}
			refusedAs(t, requests[tc.request](), connect.CodeUnavailable, v1.Cause_CAUSE_UNSPECIFIED)
		})
	}

	w := newWorld(t)
	l := w.learner(t)
	a := w.attempt(t, l.adult, string(w.current.Digest), "apples")
	w.exec(t, `INSERT INTO works (profile_id, attempt_id, kind, size_bytes, work, stored_at)
		VALUES ($1, $2, 'handwriting', 1, '\xff'::bytea, now())`, l.adult, a)
	_, err := w.works.GetWork(l.ctx, &v1.GetWorkRequest{ProfileId: l.adult, AttemptId: a, Action: v1.Action_ACTION_LEARNING})
	refusedAs(t, err, connect.CodeUnavailable, v1.Cause_CAUSE_UNSPECIFIED)
}

// The learner's requests on the works are learning requests: while the consent
// waits each is "no consent", and an adult reads the works for the export all
// the same. A profile not the account's is "no profile".
func TestTheWorksWhileTheConsentWaits(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	l := w.learner(t)
	child := w.child(t, l, "under_13", true)
	a := w.attempt(t, child, string(w.current.Digest), "apples")
	if _, err := w.put(l, child, storedWork(a, `[]`)); err != nil {
		t.Fatal(err)
	}
	w.exec(t, `UPDATE consents SET state = 'waiting', confirmed_at = NULL WHERE profile_id = $1`, child)
	list := func(profileID string, action v1.Action) (*v1.ListWorksResponse, error) {
		return w.works.ListWorks(l.ctx, &v1.ListWorksRequest{ProfileId: profileID, Action: action})
	}
	get := func(action v1.Action) (*v1.GetWorkResponse, error) {
		return w.works.GetWork(l.ctx, &v1.GetWorkRequest{ProfileId: child, AttemptId: a, Action: action})
	}
	if got, err := list(child, v1.Action_ACTION_ADULT); err != nil || len(got.GetWorks()) != 1 {
		t.Errorf("an adult's ListWorks while the consent waits = %v, %v; want the work kept", got, err)
	}
	if got, err := get(v1.Action_ACTION_ADULT); err != nil || got.GetWork().GetAttemptId() != a {
		t.Errorf("an adult's GetWork while the consent waits = %v, %v; want the work", got, err)
	}
	_, err := list(child, v1.Action_ACTION_LEARNING)
	refusedAs(t, err, connect.CodeFailedPrecondition, v1.Cause_CAUSE_NO_CONSENT)
	_, err = get(v1.Action_ACTION_LEARNING)
	refusedAs(t, err, connect.CodeFailedPrecondition, v1.Cause_CAUSE_NO_CONSENT)
	_, err = w.put(l, child, storedWork(a, `[]`))
	refusedAs(t, err, connect.CodeFailedPrecondition, v1.Cause_CAUSE_NO_CONSENT)
	_, err = list("00000000-0000-0000-0000-000000000000", v1.Action_ACTION_LEARNING)
	refusedAs(t, err, connect.CodeNotFound, v1.Cause_CAUSE_NO_PROFILE)
}
