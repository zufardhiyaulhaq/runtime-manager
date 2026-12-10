package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// doCtx is do with a request context the test can cancel, as a client that
// goes away does.
func (h *harness) doCtx(ctx context.Context, method, path string, body any, hdr ...string) resp {
	h.t.Helper()
	b, _ := json.Marshal(body)
	r := httptest.NewRequest(method, path, bytes.NewReader(b)).WithContext(ctx)
	r.Header.Set("Authorization", "Bearer admin-token")
	r.Header.Set("Content-Type", "application/json")
	for i := 0; i+1 < len(hdr); i += 2 {
		r.Header.Set(hdr[i], hdr[i+1])
	}
	rec := httptest.NewRecorder()
	h.h.ServeHTTP(rec, r)
	return resp{rec}
}

// cancelDuringCreate sends the request, cancels its context while ArgoCD is
// saving the cluster record, then lets ArgoCD finish the save.
func (h *harness) cancelDuringCreate(method, path string, body any, hdr ...string) resp {
	h.t.Helper()
	entered, release := h.argo.HoldNextClusterCreate()
	defer release()
	ctx, cancel := context.WithCancel(context.Background())
	out := make(chan resp, 1)
	go func() { out <- h.doCtx(ctx, method, path, body, hdr...) }()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		h.t.Fatal("the cluster create never reached ArgoCD")
	}
	cancel()
	time.Sleep(100 * time.Millisecond) // the client gives up on the request
	release()
	select {
	case r := <-out:
		return r
	case <-time.After(10 * time.Second):
		h.t.Fatal("the request did not return")
	}
	return resp{}
}

// A client that goes away while ArgoCD saves the new record must not leave
// the DB and ArgoCD apart: the Operation result matches what ArgoCD has.
func TestEndpointClientGoneDuringCreate(t *testing.T) {
	h := newHarness(t)
	cur := endpointCluster(t, h, "c1")
	h.cancelDuringCreate("PATCH", "/v1/clusters/c1/argocd-endpoint",
		map[string]any{"argocd_endpoint": map[string]any{"server": newServer}, "material": map[string]any{"token": "tok"}}, "If-Match", etag(cur))
	recs := h.argo.ClustersNamed("c1")
	if len(recs) != 1 || recs[0].Server != newServer {
		t.Fatalf("ArgoCD records = %+v, want one at %s", recs, newServer)
	}
	row := h.do("GET", "/v1/clusters/c1", nil).json(t)
	if s := row["argocd_endpoint"].(map[string]any)["server"]; s != newServer {
		t.Errorf("row server = %v, ArgoCD has %s", s, newServer)
	}
	ops := h.do("GET", "/v1/operations?cluster=c1", nil).json(t)["items"].([]any)
	found := false
	for _, o := range ops {
		op := o.(map[string]any)
		if op["kind"] != "update-endpoint" {
			continue
		}
		found = true
		if op["state"] != "SUCCEEDED" {
			t.Errorf("operation = %v, want SUCCEEDED: ArgoCD saved the new record", op)
		}
	}
	if !found {
		t.Errorf("no update-endpoint operation in %v", ops)
	}
}

func TestSetAuthClientGoneDuringCreate(t *testing.T) {
	h := newHarness(t)
	h.seedArgoCD("a1")
	if r := h.do("POST", "/v1/clusters", providedTokenBody("c1", map[string]any{"strategy": "provided-token", "material": map[string]any{"token": "old"}})); r.Code != 201 {
		t.Fatalf("onboard: %d %s", r.Code, r.Body)
	}
	cur := h.do("GET", "/v1/clusters/c1", nil)
	h.cancelDuringCreate("PUT", "/v1/clusters/c1/argocd-auth", map[string]any{"material": map[string]any{"token": "new"}}, "If-Match", etag(cur))
	if recs := h.argo.ClustersNamed("c1"); len(recs) != 1 || recs[0].Config.BearerToken != "new" {
		t.Fatalf("ArgoCD records = %+v", recs)
	}
	if strings.Contains(h.tableText(t, "audit_log"), "argocd-auth") == false {
		t.Error("ArgoCD has the new login, but no argocd-auth audit row was saved")
	}
	if now := h.do("GET", "/v1/clusters/c1", nil); etag(now) == etag(cur) {
		t.Error("ArgoCD has the new login, but the cluster row was not saved")
	}
}

func TestOnboardClientGoneDuringCreate(t *testing.T) {
	h := newHarness(t)
	h.seedArgoCD("a1")
	h.cancelDuringCreate("POST", "/v1/clusters", onboardBody("c1", "a1"))
	if recs := h.argo.ClustersNamed("c1"); len(recs) != 1 {
		t.Fatalf("ArgoCD records = %+v", recs)
	}
	if row := h.do("GET", "/v1/clusters/c1", nil).json(t); row["state"] != "READY" {
		t.Errorf("row state = %v; ArgoCD has the record", row["state"])
	}
}

// Work that uses up the whole detach deadline must still end its Operation:
// an Operation left RUNNING never ends, because nothing else finishes it.
func TestEndpointDeadlineSpentStillEndsOperation(t *testing.T) {
	h := newHarness(t)
	cur := endpointCluster(t, h, "c1")
	h.cops.DetachTimeout = 300 * time.Millisecond
	entered, release := h.argo.HoldNextClusterCreate()
	out := make(chan resp, 1)
	go func() { out <- h.patchEndpoint("c1", map[string]any{"server": newServer}, cur) }()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the cluster create never reached ArgoCD")
	}
	var r resp
	select {
	case r = <-out:
	case <-time.After(10 * time.Second):
		t.Fatal("the request did not return after its deadline")
	}
	release()
	if r.Code == 200 {
		t.Fatalf("patch = 200, want an error: the create ran past the deadline")
	}
	ops := h.do("GET", "/v1/operations?cluster=c1", nil).json(t)["items"].([]any)
	found := false
	for _, o := range ops {
		op := o.(map[string]any)
		if op["kind"] != "update-endpoint" {
			continue
		}
		found = true
		if op["state"] == "RUNNING" {
			t.Errorf("operation = %v, want it ended: the deadline was spent", op)
		}
	}
	if !found {
		t.Errorf("no update-endpoint operation in %v", ops)
	}
}
