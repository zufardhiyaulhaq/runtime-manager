package approval_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/approval"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store/storetest"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
	apphttp "github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/approval/http"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/authz/roles"
)

var secret = []byte("callback-test-secret")

// fakeGate is a gate with a decision the test controls.
type fakeGate struct {
	name string

	mu          sync.Mutex
	ref         string
	requestErr  error
	statusErr   error
	decision    adapter.ApprovalDecision
	requests    []adapter.ApprovalRequest
	statusCalls int
}

func (g *fakeGate) Name() string { return g.name }

func (g *fakeGate) Request(_ context.Context, r adapter.ApprovalRequest) (string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.requests = append(g.requests, r)
	if g.requestErr != nil {
		return "", g.requestErr
	}
	return g.ref, nil
}

func (g *fakeGate) Status(context.Context, string) (adapter.ApprovalDecision, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.statusCalls++
	return g.decision, g.statusErr
}

func (g *fakeGate) set(f func(g *fakeGate)) {
	g.mu.Lock()
	defer g.mu.Unlock()
	f(g)
}

func (g *fakeGate) snapshot() (reqs []adapter.ApprovalRequest, statusCalls int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]adapter.ApprovalRequest(nil), g.requests...), g.statusCalls
}

// signedGate is a fakeGate that also checks signed callbacks with the http gate.
type signedGate struct {
	*fakeGate
	v *apphttp.Gate
}

func (g signedGate) VerifyCallback(h http.Header, body []byte, t time.Time) (string, adapter.ApprovalDecision, error) {
	return g.v.VerifyCallback(h, body, t)
}

// syncBuffer is a log sink that is safe for many goroutines.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.String()
}

type env struct {
	t     *testing.T
	st    *store.Store
	svc   *approval.Service
	gate  *fakeGate
	logs  *syncBuffer
	calls atomic.Int32
}

func newEnv(t *testing.T) *env {
	t.Helper()
	e := &env{t: t, st: storetest.New(t), logs: &syncBuffer{}}
	e.gate = &fakeGate{name: "g", ref: "ref-1", decision: adapter.ApprovalDecision{State: adapter.ApprovalApproved}}
	e.svc = &approval.Service{
		Store: e.st,
		Gates: map[string]adapter.ApprovalGate{
			"g": signedGate{e.gate, apphttp.New(apphttp.Options{Name: "g", URL: "http://gate.invalid", Secret: secret})},
		},
		Appliers: map[string]approval.Applier{"install": e.startApplier, "offboard": e.startApplier},
		Authz:    roles.New([]string{"admins"}, []string{"ops"}, []string{"view"}),
		Log:      slog.New(slog.NewTextHandler(e.logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
		Now:      time.Now,
	}
	return e
}

// startApplier is a normal applier: it starts the Operation at generation 7.
func (e *env) startApplier(_ context.Context, tx *store.Tx, op store.Operation) error {
	e.calls.Add(1)
	ok, err := tx.StartWaitingOperation(op.ID, 7)
	if err != nil {
		return err
	}
	if !ok {
		return approval.ErrNotWaiting
	}
	return nil
}

func (e *env) seed(kind, gate, gateRef, state string) store.Operation {
	e.t.Helper()
	var op store.Operation
	err := e.st.InTx(context.Background(), func(tx *store.Tx) error {
		var err error
		op, err = tx.CreateOperation(store.Operation{
			Kind: kind, Cluster: "c1", Instance: "i1", State: state, Gate: gate, GateRef: gateRef,
			Actor: "alice", ApprovalRef: "ar-1",
		})
		return err
	})
	if err != nil {
		e.t.Fatal(err)
	}
	return op
}

func (e *env) waiting(kind string) store.Operation {
	e.t.Helper()
	return e.seed(kind, "g", "ref-1", store.OpWaitingApproval)
}

func (e *env) get(id string) store.Operation {
	e.t.Helper()
	op, err := e.st.GetOperation(context.Background(), id)
	if err != nil {
		e.t.Fatal(err)
	}
	return op
}

// backdate makes an Operation older than the request grace period.
func (e *env) backdate(id string) {
	e.t.Helper()
	storetest.Exec(e.t, e.st, `UPDATE operations SET created_at = now() - interval '1 minute' WHERE id::text = $1`, id)
}

func (e *env) audits(id, action string) []store.AuditEntry {
	e.t.Helper()
	all, _, err := e.st.ListAudit(context.Background(), store.AuditFilter{Object: "operation/" + id}, store.Page{Limit: 500})
	if err != nil {
		e.t.Fatal(err)
	}
	var out []store.AuditEntry
	for _, a := range all {
		if a.Action == action {
			out = append(out, a)
		}
	}
	return out
}

func signed(t *testing.T, body string) http.Header {
	t.Helper()
	ts, sig := apphttp.Sign(secret, time.Now(), []byte(body))
	h := http.Header{}
	h.Set(apphttp.TimestampHeader, ts)
	h.Set(apphttp.SignatureHeader, sig)
	return h
}

func TestPollRequestsMissingRef(t *testing.T) {
	e := newEnv(t)
	e.svc.CallbackBase = "https://rm.example.com/"
	op := e.seed("install", "g", "", store.OpWaitingApproval)
	e.backdate(op.ID)

	if err := e.svc.Poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	reqs, statusCalls := e.gate.snapshot()
	if len(reqs) != 1 {
		t.Fatalf("requests = %d, want 1", len(reqs))
	}
	r := reqs[0]
	want := adapter.ApprovalRequest{
		OperationID: op.ID, Kind: "install", Cluster: "c1", Instance: "i1", Actor: "alice", ApprovalRef: "ar-1",
		Summary: r.Summary, CallbackURL: "https://rm.example.com/v1/operations/" + op.ID + ":approval-callback",
	}
	if r != want {
		t.Errorf("request = %+v\nwant      %+v", r, want)
	}
	if r.Summary == "" {
		t.Error("summary is empty")
	}
	if statusCalls != 0 {
		t.Errorf("status calls = %d, want 0 in the pass that asked", statusCalls)
	}
	got := e.get(op.ID)
	if got.GateRef != "ref-1" || got.State != store.OpWaitingApproval {
		t.Errorf("op = %s ref %q, want WAITING_APPROVAL ref-1", got.State, got.GateRef)
	}
	if e.calls.Load() != 0 {
		t.Error("applier ran")
	}
}

func TestRequestedStoresRef(t *testing.T) {
	e := newEnv(t)
	op := e.seed("install", "g", "", store.OpWaitingApproval)

	e.svc.Requested(context.Background(), op, "install podinfo 6.7.0 on c1")

	reqs, _ := e.gate.snapshot()
	if len(reqs) != 1 || reqs[0].Summary != "install podinfo 6.7.0 on c1" || reqs[0].CallbackURL != "" {
		t.Fatalf("requests = %+v, want one with the summary and no callback url", reqs)
	}
	if got := e.get(op.ID); got.GateRef != "ref-1" {
		t.Errorf("gate_ref = %q, want ref-1", got.GateRef)
	}
}

func TestPollApprovedCallsApplier(t *testing.T) {
	e := newEnv(t)
	op := e.waiting("install")

	if err := e.svc.Poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	if n := e.calls.Load(); n != 1 {
		t.Fatalf("applier calls = %d, want 1", n)
	}
	got := e.get(op.ID)
	if got.State != store.OpRunning || got.TargetGeneration != 7 {
		t.Errorf("op = %s gen %d, want RUNNING gen 7", got.State, got.TargetGeneration)
	}
	a := e.audits(op.ID, "approve")
	if len(a) != 1 || a[0].Actor != "gate:g" {
		t.Errorf("approve audits = %+v, want one by gate:g", a)
	}
	// The next poll finds nothing to do.
	if err := e.svc.Poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	if n := e.calls.Load(); n != 1 {
		t.Errorf("applier calls after a second poll = %d, want 1", n)
	}
}

func TestPollRejectedFails(t *testing.T) {
	e := newEnv(t)
	e.gate.set(func(g *fakeGate) {
		g.decision = adapter.ApprovalDecision{State: adapter.ApprovalRejected, Message: "no"}
	})
	op := e.waiting("install")

	if err := e.svc.Poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	got := e.get(op.ID)
	if got.State != store.OpFailed || got.Message != "rejected by g: no" {
		t.Errorf("op = %s %q, want FAILED %q", got.State, got.Message, "rejected by g: no")
	}
	if e.calls.Load() != 0 {
		t.Error("applier ran on a reject")
	}
	if a := e.audits(op.ID, "reject"); len(a) != 1 || a[0].Actor != "gate:g" {
		t.Errorf("reject audits = %+v, want one by gate:g", a)
	}
}

func TestPollPendingDoesNothing(t *testing.T) {
	e := newEnv(t)
	e.gate.set(func(g *fakeGate) { g.decision = adapter.ApprovalDecision{State: adapter.ApprovalPending} })
	op := e.waiting("install")

	if err := e.svc.Poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := e.get(op.ID); got.State != store.OpWaitingApproval {
		t.Errorf("state = %s, want WAITING_APPROVAL", got.State)
	}
	if _, n := e.gate.snapshot(); n != 1 {
		t.Errorf("status calls = %d, want 1", n)
	}
	if e.calls.Load() != 0 || len(e.audits(op.ID, "approve"))+len(e.audits(op.ID, "reject")) != 0 {
		t.Error("a pending answer decided something")
	}
}

func TestRefusedApplierFails(t *testing.T) {
	e := newEnv(t)
	e.svc.Appliers["install"] = func(_ context.Context, tx *store.Tx, op store.Operation) error {
		// A write before the refusal must be rolled back.
		if err := tx.Audit(store.AuditEntry{Actor: "test", Action: "effect", ObjectKind: "operation", ObjectKey: op.ID}); err != nil {
			return err
		}
		return &approval.Refused{Msg: "version blocked"}
	}
	op := e.waiting("install")

	if err := e.svc.Poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	got := e.get(op.ID)
	if got.State != store.OpFailed || got.Message != "version blocked" {
		t.Errorf("op = %s %q, want FAILED %q", got.State, got.Message, "version blocked")
	}
	if n := len(e.audits(op.ID, "effect")); n != 0 {
		t.Errorf("effect rows = %d, want 0 (rolled back)", n)
	}
	if a := e.audits(op.ID, "approve"); len(a) != 1 || a[0].Actor != "gate:g" {
		t.Errorf("approve audits = %+v, want one by gate:g", a)
	}
}

func TestApplierErrorKeepsWaiting(t *testing.T) {
	e := newEnv(t)
	e.svc.Appliers["install"] = func(context.Context, *store.Tx, store.Operation) error {
		return errors.New("database hiccup")
	}
	op := e.waiting("install")

	if err := e.svc.Poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := e.get(op.ID); got.State != store.OpWaitingApproval {
		t.Errorf("state = %s, want WAITING_APPROVAL so the next poll tries again", got.State)
	}
	if n := len(e.audits(op.ID, "approve")); n != 0 {
		t.Errorf("approve audits = %d, want 0", n)
	}
	if !strings.Contains(e.logs.String(), "database hiccup") {
		t.Errorf("the applier error is not logged:\n%s", e.logs)
	}
}

func TestNoApplierFails(t *testing.T) {
	e := newEnv(t)
	op := e.waiting("mystery")

	if err := e.svc.Poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	got := e.get(op.ID)
	if got.State != store.OpFailed || got.Message != "no applier for kind mystery" {
		t.Errorf("op = %s %q, want FAILED %q", got.State, got.Message, "no applier for kind mystery")
	}
	if !strings.Contains(e.logs.String(), "level=ERROR") {
		t.Errorf("no error logged:\n%s", e.logs)
	}
}

func TestCallbackApproves(t *testing.T) {
	e := newEnv(t)
	op := e.waiting("install")
	ctx := context.Background()

	// A pending callback decides nothing.
	pending := `{"ref":"ref-1","state":"pending"}`
	if err := e.svc.Callback(ctx, op.ID, signed(t, pending), []byte(pending)); err != nil {
		t.Fatalf("pending callback: %v", err)
	}
	if got := e.get(op.ID); got.State != store.OpWaitingApproval {
		t.Fatalf("state after pending = %s", got.State)
	}

	body := `{"ref":"ref-1","state":"approved","message":"ok"}`
	if err := e.svc.Callback(ctx, op.ID, signed(t, body), []byte(body)); err != nil {
		t.Fatal(err)
	}
	if n := e.calls.Load(); n != 1 {
		t.Fatalf("applier calls = %d, want 1", n)
	}
	if got := e.get(op.ID); got.State != store.OpRunning {
		t.Errorf("state = %s, want RUNNING", got.State)
	}
	// The same callback again finds a finished Operation.
	if err := e.svc.Callback(ctx, op.ID, signed(t, body), []byte(body)); !errors.Is(err, approval.ErrNotWaiting) {
		t.Errorf("repeat callback err = %v, want ErrNotWaiting", err)
	}
	if n := e.calls.Load(); n != 1 {
		t.Errorf("applier calls after repeat = %d, want 1", n)
	}
	if n := len(e.audits(op.ID, "approve")); n != 1 {
		t.Errorf("approve audits = %d, want 1", n)
	}
}

func TestCallbackWrongRef401(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	op := e.waiting("install")
	noRef := e.seed("install", "g", "", store.OpWaitingApproval)

	wrong := `{"ref":"ref-2","state":"approved"}`
	right := `{"ref":"ref-1","state":"approved"}`
	badSig := signed(t, right)
	badSig.Set(apphttp.SignatureHeader, "sha256=00")
	for _, c := range []struct {
		name, id, body string
		h              http.Header
	}{
		{"ref is not gate_ref", op.ID, wrong, signed(t, wrong)},
		{"gate_ref is empty", noRef.ID, right, signed(t, right)},
		{"bad signature", op.ID, right, badSig},
		{"no headers", op.ID, right, http.Header{}},
	} {
		if err := e.svc.Callback(ctx, c.id, c.h, []byte(c.body)); !errors.Is(err, approval.ErrBadSignature) {
			t.Errorf("%s: err = %v, want ErrBadSignature", c.name, err)
		}
	}
	if got := e.get(op.ID); got.State != store.OpWaitingApproval {
		t.Errorf("state = %s, want WAITING_APPROVAL", got.State)
	}
	if e.calls.Load() != 0 {
		t.Error("applier ran on a bad callback")
	}
}

func TestCallbackGateCannotVerify401(t *testing.T) {
	e := newEnv(t)
	e.svc.Gates["plain"] = &fakeGate{name: "plain"}
	op := e.seed("install", "plain", "ref-1", store.OpWaitingApproval)
	body := `{"ref":"ref-1","state":"approved"}`
	if err := e.svc.Callback(context.Background(), op.ID, signed(t, body), []byte(body)); !errors.Is(err, approval.ErrBadSignature) {
		t.Errorf("err = %v, want ErrBadSignature", err)
	}
}

func TestCallbackNotFound(t *testing.T) {
	e := newEnv(t)
	body := `{"ref":"ref-1","state":"approved"}`
	for _, id := range []string{"00000000-0000-0000-0000-000000000000", "not-a-uuid"} {
		if err := e.svc.Callback(context.Background(), id, signed(t, body), []byte(body)); !errors.Is(err, approval.ErrNotFound) {
			t.Errorf("%s: err = %v, want ErrNotFound", id, err)
		}
	}
}

func TestCancelWaiting(t *testing.T) {
	e := newEnv(t)
	op := e.waiting("install")
	bob := adapter.Principal{Subject: "bob", Groups: []string{"ops"}}

	got, err := e.svc.Cancel(context.Background(), bob, op.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != op.ID || got.State != store.OpCancelled || got.Message == "" {
		t.Errorf("returned op = %s %q, want CANCELLED with a message", got.State, got.Message)
	}
	if stored := e.get(op.ID); stored.State != store.OpCancelled {
		t.Errorf("stored state = %s, want CANCELLED", stored.State)
	}
	if a := e.audits(op.ID, "cancel"); len(a) != 1 || a[0].Actor != "bob" {
		t.Errorf("cancel audits = %+v, want one by bob", a)
	}
	// A cancelled Operation cannot be approved later.
	body := `{"ref":"ref-1","state":"approved"}`
	if err := e.svc.Callback(context.Background(), op.ID, signed(t, body), []byte(body)); !errors.Is(err, approval.ErrNotWaiting) {
		t.Errorf("approve after cancel: err = %v, want ErrNotWaiting", err)
	}
	if e.calls.Load() != 0 {
		t.Error("applier ran after cancel")
	}
}

func TestCancelRunning409(t *testing.T) {
	e := newEnv(t)
	op := e.seed("install", "g", "ref-1", store.OpRunning)
	admin := adapter.Principal{Subject: "root", Groups: []string{"admins"}}

	got409, err := e.svc.Cancel(context.Background(), admin, op.ID)
	if !errors.Is(err, approval.ErrNotWaiting) {
		t.Fatalf("err = %v, want ErrNotWaiting", err)
	}
	if !reflect.DeepEqual(got409, store.Operation{}) {
		t.Errorf("returned op = %+v, want the zero Operation on an error", got409)
	}
	if got := e.get(op.ID); got.State != store.OpRunning {
		t.Errorf("state = %s, want RUNNING", got.State)
	}
	if n := len(e.audits(op.ID, "cancel")); n != 0 {
		t.Errorf("cancel audits = %d, want 0", n)
	}
}

func TestCancelNotFound(t *testing.T) {
	e := newEnv(t)
	admin := adapter.Principal{Subject: "root", Groups: []string{"admins"}}
	if _, err := e.svc.Cancel(context.Background(), admin, "not-a-uuid"); !errors.Is(err, approval.ErrNotFound) {
		t.Errorf("err = %v, want ErrNotFound", err)
	}
}

func TestCancelNeedsAdminForOffboard(t *testing.T) {
	e := newEnv(t)
	ops := adapter.Principal{Subject: "op", Groups: []string{"ops"}}
	viewer := adapter.Principal{Subject: "v", Groups: []string{"view"}}
	admin := adapter.Principal{Subject: "root", Groups: []string{"admins"}}

	off := e.waiting("offboard")
	got403, err := e.svc.Cancel(context.Background(), ops, off.ID)
	if !errors.Is(err, approval.ErrForbidden) {
		t.Fatalf("operator cancel of offboard: err = %v, want ErrForbidden", err)
	}
	if !reflect.DeepEqual(got403, store.Operation{}) {
		t.Errorf("returned op = %+v, want the zero Operation on an error", got403)
	}
	if got := e.get(off.ID); got.State != store.OpWaitingApproval {
		t.Errorf("state = %s, want WAITING_APPROVAL", got.State)
	}
	if _, err := e.svc.Cancel(context.Background(), admin, off.ID); err != nil {
		t.Errorf("admin cancel of offboard: %v", err)
	}

	for _, c := range []struct {
		kind     string
		operator bool
	}{
		{"install", true}, {"update", true}, {"uninstall", true}, {"adopt", true}, {"namespace-delete", true},
		{"offboard", false}, {"update-endpoint", false}, {"something-new", false},
	} {
		op := e.waiting(c.kind)
		if _, err := e.svc.Cancel(context.Background(), viewer, op.ID); !errors.Is(err, approval.ErrForbidden) {
			t.Errorf("%s: viewer err = %v, want ErrForbidden", c.kind, err)
		}
		_, err := e.svc.Cancel(context.Background(), ops, op.ID)
		if c.operator && err != nil {
			t.Errorf("%s: operator err = %v, want nil", c.kind, err)
		}
		if !c.operator && !errors.Is(err, approval.ErrForbidden) {
			t.Errorf("%s: operator err = %v, want ErrForbidden", c.kind, err)
		}
	}
}

func TestGateDownKeepsWaiting(t *testing.T) {
	e := newEnv(t)
	e.gate.set(func(g *fakeGate) {
		g.requestErr = errors.New("gate is down")
		g.statusErr = errors.New("gate is down")
	})
	other := &fakeGate{name: "h", ref: "ref-h", decision: adapter.ApprovalDecision{State: adapter.ApprovalApproved}}
	e.svc.Gates["h"] = other
	noRef := e.seed("install", "g", "", store.OpWaitingApproval)
	e.backdate(noRef.ID)
	withRef := e.waiting("install")
	lost := e.seed("install", "gone", "ref-x", store.OpWaitingApproval)
	healthy := e.seed("install", "h", "ref-h", store.OpWaitingApproval)

	if err := e.svc.Poll(context.Background()); err != nil {
		t.Fatalf("Poll = %v, want nil: one Operation's error must not fail the poll", err)
	}
	for _, id := range []string{noRef.ID, withRef.ID, lost.ID} {
		if got := e.get(id); got.State != store.OpWaitingApproval {
			t.Errorf("%s: state = %s, want WAITING_APPROVAL", id, got.State)
		}
	}
	if got := e.get(noRef.ID); got.GateRef != "" {
		t.Errorf("gate_ref = %q after a failed request, want empty", got.GateRef)
	}
	if got := e.get(healthy.ID); got.State != store.OpRunning {
		t.Errorf("the healthy gate's op = %s, want RUNNING", got.State)
	}
	logs := e.logs.String()
	for _, id := range []string{noRef.ID, withRef.ID, lost.ID} {
		if !strings.Contains(logs, id) {
			t.Errorf("no log line names %s:\n%s", id, logs)
		}
	}
	if !strings.Contains(logs, "gate is down") {
		t.Errorf("the gate error is not logged:\n%s", logs)
	}
}

// TestApproveRaceOneWinner runs Poll and Callback on the same Operation at the
// same moment. The first applier call holds its transaction open until the
// other path is waiting on the Operation row lock, so both paths have read the
// Operation as WAITING_APPROVAL before either commits.
func TestApproveRaceOneWinner(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	op := e.waiting("install")
	token := "race-" + op.ID[:8]

	entered := make(chan struct{}, 2)
	release := make(chan struct{})
	var releaseOnce sync.Once
	doRelease := func() { releaseOnce.Do(func() { close(release) }) }
	defer doRelease()

	e.svc.Appliers["install"] = func(_ context.Context, tx *store.Tx, o store.Operation) error {
		if e.calls.Add(1) == 1 {
			// Mark this connection so the test can find who waits on it.
			if err := tx.Exec(`SELECT set_config('application_name', $1, true)`, token); err != nil {
				return err
			}
			entered <- struct{}{}
			<-release
		}
		ok, err := tx.StartWaitingOperation(o.ID, 7)
		if err != nil {
			return err
		}
		if !ok {
			return approval.ErrNotWaiting
		}
		return tx.Audit(store.AuditEntry{Actor: "test", Action: "effect", ObjectKind: "operation", ObjectKey: o.ID})
	}

	body := `{"ref":"ref-1","state":"approved"}`
	h := signed(t, body)
	start := make(chan struct{})
	var wg sync.WaitGroup
	var pollErr, cbErr error
	wg.Add(2)
	go func() { defer wg.Done(); <-start; pollErr = e.svc.Poll(ctx) }()
	go func() { defer wg.Done(); <-start; cbErr = e.svc.Callback(ctx, op.ID, h, []byte(body)) }()
	close(start)

	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		doRelease()
		wg.Wait()
		t.Fatalf("no applier call (poll %v, callback %v)", pollErr, cbErr)
	}
	if !waitBlockedOn(t, e.st, token, 5*time.Second) {
		t.Error("the second path never waited on the Operation row lock")
	}
	doRelease()
	wg.Wait()

	if pollErr != nil {
		t.Errorf("Poll = %v, want nil", pollErr)
	}
	if cbErr != nil && !errors.Is(cbErr, approval.ErrNotWaiting) {
		t.Errorf("Callback = %v, want nil or ErrNotWaiting", cbErr)
	}
	winner := "poll"
	if cbErr == nil {
		winner = "callback"
	}
	t.Logf("winner: %s", winner)
	if cbErr == nil && !strings.Contains(e.logs.String(), "already decided") {
		t.Errorf("Callback won, but Poll did not report a decided Operation:\n%s", e.logs)
	}
	if n := e.calls.Load(); n != 1 {
		t.Errorf("applier calls = %d, want 1", n)
	}
	if n := len(e.audits(op.ID, "effect")); n != 1 {
		t.Errorf("committed effects = %d, want 1", n)
	}
	if n := len(e.audits(op.ID, "approve")); n != 1 {
		t.Errorf("approve audits = %d, want 1", n)
	}
	if got := e.get(op.ID); got.State != store.OpRunning || got.TargetGeneration != 7 {
		t.Errorf("op = %s gen %d, want RUNNING gen 7", got.State, got.TargetGeneration)
	}
}

// waitBlockedOn reports whether some backend waits on a lock held by the
// connection whose application_name is token.
func waitBlockedOn(t *testing.T, st *store.Store, token string, limit time.Duration) bool {
	t.Helper()
	deadline := time.Now().Add(limit)
	for time.Now().Before(deadline) {
		var n int
		err := st.Pool().QueryRow(context.Background(), `SELECT count(*) FROM pg_stat_activity w
			WHERE EXISTS (SELECT 1 FROM pg_stat_activity h WHERE h.application_name = $1 AND h.pid = ANY(pg_blocking_pids(w.pid)))`, token).Scan(&n)
		if err != nil {
			t.Errorf("lock query: %v", err)
			return false
		}
		if n > 0 {
			return true
		}
		time.Sleep(10 * time.Millisecond)
	}
	return false
}

// blockingGate holds its first Request until release is closed, then returns
// ref-A. Every later Request returns ref-B at once.
type blockingGate struct {
	entered chan struct{}
	release chan struct{}

	mu       sync.Mutex
	requests int
	statuses []string
}

func (g *blockingGate) Name() string { return "g" }

func (g *blockingGate) Request(context.Context, adapter.ApprovalRequest) (string, error) {
	g.mu.Lock()
	g.requests++
	n := g.requests
	g.mu.Unlock()
	if n == 1 {
		g.entered <- struct{}{}
		<-g.release
		return "ref-A", nil
	}
	return "ref-B", nil
}

func (g *blockingGate) Status(_ context.Context, ref string) (adapter.ApprovalDecision, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.statuses = append(g.statuses, ref)
	return adapter.ApprovalDecision{State: adapter.ApprovalPending}, nil
}

// TestRequestedAndPollKeepFirstRef: Requested is still waiting on the gate when
// a poll asks too. The first ref stored stays; the late one is only logged.
func TestRequestedAndPollKeepFirstRef(t *testing.T) {
	e := newEnv(t)
	g := &blockingGate{entered: make(chan struct{}, 1), release: make(chan struct{})}
	e.svc.Gates["g"] = g
	op := e.seed("install", "g", "", store.OpWaitingApproval)
	e.backdate(op.ID) // old enough that the poll does not wait for Requested
	ctx := context.Background()

	done := make(chan struct{})
	go func() { defer close(done); e.svc.Requested(ctx, op, "install i1") }()
	select {
	case <-g.entered:
	case <-time.After(5 * time.Second):
		close(g.release)
		t.Fatal("Requested never called the gate")
	}

	// The poll asks while Requested is in flight and stores ref-B first.
	if err := e.svc.Poll(ctx); err != nil {
		t.Fatal(err)
	}
	if got := e.get(op.ID); got.GateRef != "ref-B" {
		t.Fatalf("gate_ref after poll = %q, want ref-B", got.GateRef)
	}

	// Requested now gets ref-A. It must not replace ref-B.
	close(g.release)
	<-done
	if got := e.get(op.ID); got.GateRef != "ref-B" {
		t.Errorf("gate_ref after the late Requested = %q, want ref-B (first stored ref)", got.GateRef)
	}
	logs := e.logs.String()
	if !strings.Contains(logs, "level=WARN") || !strings.Contains(logs, "ref-A") || !strings.Contains(logs, op.ID) {
		t.Errorf("the losing ref is not logged at warn with the op id:\n%s", logs)
	}

	// The next poll asks the gate about the stored ref, not the lost one.
	if err := e.svc.Poll(ctx); err != nil {
		t.Fatal(err)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.requests != 2 || len(g.statuses) != 1 || g.statuses[0] != "ref-B" {
		t.Errorf("requests = %d, statuses = %v; want 2 requests and one status for ref-B", g.requests, g.statuses)
	}
}

func TestPollSkipsFreshEmptyRef(t *testing.T) {
	e := newEnv(t)
	fresh := e.seed("install", "g", "", store.OpWaitingApproval)
	old := e.seed("install", "g", "", store.OpWaitingApproval)
	e.backdate(old.ID)

	if err := e.svc.Poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	reqs, _ := e.gate.snapshot()
	if len(reqs) != 1 || reqs[0].OperationID != old.ID {
		t.Fatalf("requests = %+v, want one for the old op %s only", reqs, old.ID)
	}
	if got := e.get(fresh.ID); got.GateRef != "" {
		t.Errorf("fresh op gate_ref = %q, want empty (Requested still has time)", got.GateRef)
	}
	if got := e.get(old.ID); got.GateRef != "ref-1" {
		t.Errorf("old op gate_ref = %q, want ref-1", got.GateRef)
	}
}

func TestCallbackApplierErrorLogged(t *testing.T) {
	e := newEnv(t)
	e.svc.Appliers["install"] = func(context.Context, *store.Tx, store.Operation) error {
		return errors.New("database hiccup")
	}
	op := e.waiting("install")
	body := `{"ref":"ref-1","state":"approved"}`

	err := e.svc.Callback(context.Background(), op.ID, signed(t, body), []byte(body))
	if err == nil || errors.Is(err, approval.ErrNotWaiting) || errors.Is(err, approval.ErrBadSignature) {
		t.Fatalf("err = %v, want the applier error", err)
	}
	if got := e.get(op.ID); got.State != store.OpWaitingApproval {
		t.Errorf("state = %s, want WAITING_APPROVAL", got.State)
	}
	logs := e.logs.String()
	for _, want := range []string{"level=ERROR", "database hiccup", op.ID, "kind=install"} {
		if !strings.Contains(logs, want) {
			t.Errorf("log has no %q:\n%s", want, logs)
		}
	}
}

// TestDecisionLimit runs many callbacks at once with an applier that blocks.
// No more than MaxConcurrentDecisions appliers run at the same time.
func TestDecisionLimit(t *testing.T) {
	e := newEnv(t)
	e.svc.MaxConcurrentDecisions = 2
	e.svc.DecisionWait = 10 * time.Second
	ctx := context.Background()

	var mu sync.Mutex
	inside, most := 0, 0
	release := make(chan struct{})
	e.svc.Appliers["install"] = func(ctx context.Context, tx *store.Tx, op store.Operation) error {
		mu.Lock()
		inside++
		most = max(most, inside)
		mu.Unlock()
		<-release
		mu.Lock()
		inside--
		mu.Unlock()
		return e.startApplier(ctx, tx, op)
	}
	const n = 6
	body := `{"ref":"ref-1","state":"approved"}`
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := range n {
		op := e.waiting("install")
		wg.Add(1)
		go func() { defer wg.Done(); errs[i] = e.svc.Callback(ctx, op.ID, signed(t, body), []byte(body)) }()
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		mu.Lock()
		got := inside
		mu.Unlock()
		if got == 2 || time.Now().After(deadline) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(200 * time.Millisecond) // give a third applier time to start, if the limit is broken
	close(release)
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Errorf("callback %d: %v", i, err)
		}
	}
	if most != 2 {
		t.Errorf("most appliers at once = %d, want 2", most)
	}
	if c := e.calls.Load(); c != n {
		t.Errorf("applied = %d, want %d", c, n)
	}
}

// TestCallbackBusy: a callback that gets no free slot within DecisionWait
// returns ErrBusy and leaves the Operation waiting.
func TestCallbackBusy(t *testing.T) {
	e := newEnv(t)
	e.svc.MaxConcurrentDecisions = 1
	e.svc.DecisionWait = 100 * time.Millisecond
	ctx := context.Background()
	a, b := e.waiting("install"), e.waiting("install")

	entered := make(chan struct{})
	release := make(chan struct{})
	e.svc.Appliers["install"] = func(ctx context.Context, tx *store.Tx, op store.Operation) error {
		if op.ID == a.ID {
			close(entered)
			<-release
		}
		return e.startApplier(ctx, tx, op)
	}
	body := `{"ref":"ref-1","state":"approved"}`
	done := make(chan error, 1)
	go func() { done <- e.svc.Callback(ctx, a.ID, signed(t, body), []byte(body)) }()
	select {
	case <-entered:
	case err := <-done:
		t.Fatalf("the first callback ended before its applier: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("the first callback never reached the applier")
	}
	start := time.Now()
	err := e.svc.Callback(ctx, b.ID, signed(t, body), []byte(body))
	// A pending callback needs no slot.
	pending := `{"ref":"ref-1","state":"pending"}`
	pendErr := e.svc.Callback(ctx, b.ID, signed(t, pending), []byte(pending))
	close(release)
	if pendErr != nil {
		t.Errorf("pending callback while full = %v", pendErr)
	}
	if !errors.Is(err, approval.ErrBusy) {
		t.Fatalf("second callback = %v, want ErrBusy", err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("busy answer took %s", d)
	}
	if err := <-done; err != nil {
		t.Errorf("first callback = %v", err)
	}
	if got := e.get(b.ID); got.State != store.OpWaitingApproval {
		t.Errorf("second op = %s, want WAITING_APPROVAL", got.State)
	}
}
