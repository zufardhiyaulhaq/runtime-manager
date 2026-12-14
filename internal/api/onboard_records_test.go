package api_test

import (
	"strings"
	"testing"
)

// otherServer is a second address of c1.
const otherServer = "https://10.0.0.20:6443"

func onboardAt(server string) map[string]any {
	b := onboardBody("c1", "a1")
	b["argocd_endpoint"] = map[string]any{"server": server}
	return b
}

// ours fails unless c1 is READY at server and ArgoCD has one record of c1,
// the one with runtime-manager's login.
func (h *harness) ours(server string) {
	h.t.Helper()
	if c := h.cluster("c1"); c.State != "READY" || c.Endpoint.Server != server {
		h.t.Errorf("cluster is %s at %s, want READY at %s", c.State, c.Endpoint.Server, server)
	}
	recs := h.argo.ClustersNamed("c1")
	if len(recs) != 1 || recs[0].Server != server || recs[0].Config.BearerToken != "jwt-1" {
		h.t.Errorf("%d records of c1, want only ours at %s", len(recs), server)
	}
	h.wantRecordServers(server)
}

// halfOnboard leaves c1 ONBOARDING with our record at argoServer.
func halfOnboard(t *testing.T) *harness {
	t.Helper()
	h := newHarness(t)
	h.seedArgoCD("a1")
	h.argo.FailNext("POST /api/v1/projects", 500)
	wantError(t, h.do("POST", "/v1/clusters", onboardAt(argoServer)), 502, "project")
	return h
}

// ArgoCD saved the record, but the answer got lost on the way. The same call
// again must take the record as its own.
func TestOnboardAnswerLost(t *testing.T) {
	for name, a := range map[string]struct {
		code int
		body string
	}{
		"504 JSON":       {504, `{"message":"upstream request timeout"}`},
		"408 plain text": {408, "request timeout"},
		"502 plain text": {502, "bad gateway"},
		"403 plain text": {403, "blocked"},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			h.seedArgoCD("a1")
			h.argo.LoseNextClusterCreateAnswer(a.code, a.body)
			wantError(t, h.do("POST", "/v1/clusters", onboardAt(argoServer)), 502)
			if n := len(h.argo.ClustersNamed("c1")); n != 1 {
				t.Fatalf("%d records after the lost answer, want 1", n)
			}
			if r := h.do("POST", "/v1/clusters", onboardAt(argoServer)); r.Code != 201 {
				t.Fatalf("same call again: %d %s", r.Code, r.Body)
			}
			h.ours(argoServer)
		})
	}
}

// The token loses its cluster permissions between 2 tries: the list is empty
// and the create answers 403. Our record is still known after that.
func TestOnboardRetryWithoutPermissions(t *testing.T) {
	h := halfOnboard(t)
	h.argo.HideClusters(true)
	h.argo.FailNextWith("POST /api/v1/clusters", 403, 7)
	wantError(t, h.do("POST", "/v1/clusters", onboardAt(argoServer)), 502)
	h.wantRecordServers(argoServer)
	h.argo.HideClusters(false)
	if r := h.do("POST", "/v1/clusters", onboardAt(argoServer)); r.Code != 201 {
		t.Fatalf("with the permissions back: %d %s", r.Code, r.Body)
	}
	h.ours(argoServer)
}

// Our record is at S1. A retry at S2 saves nothing. Both servers work after it.
func TestOnboardRetryAtOtherServerFails(t *testing.T) {
	for _, next := range []string{argoServer, otherServer} {
		for name, failS2 := range map[string]func(h *harness){
			"no answer": func(h *harness) { h.argo.FailNext("POST /api/v1/clusters", 500) },
			"refused":   func(h *harness) { h.argo.RejectServer(otherServer) },
		} {
			t.Run(name+" then "+next, func(t *testing.T) {
				h := halfOnboard(t)
				failS2(h)
				wantError(t, h.do("POST", "/v1/clusters", onboardAt(otherServer)), 502)
				h.argo.AcceptServer(otherServer)
				if r := h.do("POST", "/v1/clusters", onboardAt(next)); r.Code != 201 {
					t.Fatalf("retry at %s: %d %s", next, r.Code, r.Body)
				}
				h.ours(next)
			})
		}
	}
}

// Our record is at S1. A retry saves S2 but cannot delete S1, so both records
// are ours. Both servers work after it, and one record is left.
func TestOnboardRetryAfterCleanupFailed(t *testing.T) {
	for _, next := range []string{argoServer, otherServer} {
		t.Run(next, func(t *testing.T) {
			h := halfOnboard(t)
			h.argo.FailClusterDelete(argoServer)
			wantError(t, h.do("POST", "/v1/clusters", onboardAt(otherServer)), 502)
			if n := len(h.argo.ClustersNamed("c1")); n != 2 {
				t.Fatalf("%d records, want 2", n)
			}
			if r := h.do("POST", "/v1/clusters", onboardAt(next)); r.Code != 201 {
				t.Fatalf("retry at %s: %d %s", next, r.Code, r.Body)
			}
			h.ours(next)
		})
	}
}

// An onboard that made no record can end as an adopt: the first onboard fails,
// the owner registers the cluster, onboard names :adopt and adopt works.
func TestAdoptAfterFailedOnboard(t *testing.T) {
	for name, first := range map[string]func(h *harness){
		"login failed": func(h *harness) {
			b := onboardAt(argoServer)
			b["auth"] = map[string]any{"strategy": testMaterialStrategy} // no material
			wantError(h.t, h.do("POST", "/v1/clusters", b), 422, "material")
			h.argo.PutCluster(owned("c1", argoServer, map[string]string{"env": "prod"}))
		},
		"record made during the call": func(h *harness) {
			*h.beforeLogin = func() { h.argo.PutCluster(owned("c1", argoServer, map[string]string{"env": "prod"})) }
			wantError(h.t, h.do("POST", "/v1/clusters", onboardAt(argoServer)), 409, "/v1/clusters/c1:adopt")
			*h.beforeLogin = nil
		},
	} {
		for _, inst := range []string{"a1", "a2"} {
			t.Run(name+" adopt from "+inst, func(t *testing.T) {
				h := newHarness(t)
				h.seedArgoCD("a1")
				h.seedArgoCD("a2")
				first(h)
				wantError(t, h.do("POST", "/v1/clusters", onboardAt(argoServer)), 409, "/v1/clusters/c1:adopt")
				if got := h.unmanaged(inst)["c1@"+argoServer]; got == nil || got["adoptable"] != true {
					t.Errorf("unmanaged of %s: %v, want c1 adoptable", inst, got)
				}
				r := h.adopt("c1", map[string]any{"argocd_instance": inst})
				if m := r.json(t); r.Code != 201 || m["origin"] != "adopted" || m["argocd_instance"] != inst {
					t.Fatalf("adopt: %d %s", r.Code, r.Body)
				}
				if ev := h.events("c1"); len(ev) != 1 || ev[0] != "cluster.adopted" {
					t.Errorf("events = %v", ev)
				}
				h.noClusterWrite()
				h.recordKept("c1", argoServer)
			})
		}
	}
}

// While a record may be ours, adopt sends the user back to onboard, and that
// call works.
func TestAdoptOverUnfinishedOnboard409(t *testing.T) {
	h := halfOnboard(t)
	h.seedArgoCD("a2")
	for _, inst := range []string{"a1", "a2"} {
		wantError(t, h.adopt("c1", map[string]any{"argocd_instance": inst}), 409, "onboarding of cluster c1", "not finished", "POST /v1/clusters")
	}
	if got := h.unmanaged("a1"); len(got) != 0 {
		t.Errorf("unmanaged = %v, want our own record hidden", got)
	}
	if r := h.do("POST", "/v1/clusters", onboardAt(argoServer)); r.Code != 201 {
		t.Fatalf("onboard again: %d %s", r.Code, r.Body)
	}
	h.ours(argoServer)
}

// The row says that a record may be ours, but ArgoCD has none there any more.
// Onboard sees that, so its advice to adopt the owner's record works.
func TestOnboardForgetsMissingRecord(t *testing.T) {
	h := halfOnboard(t)
	if err := h.argoClient().DeleteClusterByServer(t.Context(), argoServer); err != nil {
		t.Fatal(err)
	}
	h.argo.PutCluster(owned("c1", otherServer, map[string]string{"env": "prod"}))
	wantError(t, h.do("POST", "/v1/clusters", onboardAt(argoServer)), 409, "/v1/clusters/c1:adopt")
	if r := h.adopt("c1", map[string]any{"argocd_instance": "a1"}); r.Code != 201 {
		t.Fatalf("adopt: %d %s", r.Code, r.Body)
	}
	h.recordKept("c1", otherServer)
}

// Our record and one of someone else have the same name: adopt cannot work, so
// onboard does not name it. Without one of the two, the way on is open.
func TestOnboardOwnAndForeignRecord409(t *testing.T) {
	h := halfOnboard(t)
	h.argo.PutCluster(owned("c1", otherServer, nil))
	for _, s := range []string{argoServer, otherServer} {
		r := h.do("POST", "/v1/clusters", onboardAt(s))
		wantError(t, r, 409, argoServer, otherServer, "delete one of them")
		if strings.Contains(r.Body.String(), ":adopt") {
			t.Errorf("names :adopt, which answers 409 here: %s", r.Body)
		}
	}
	if err := h.argoClient().DeleteClusterByServer(t.Context(), otherServer); err != nil {
		t.Fatal(err)
	}
	if r := h.do("POST", "/v1/clusters", onboardAt(argoServer)); r.Code != 201 {
		t.Fatalf("after the delete: %d %s", r.Code, r.Body)
	}
	h.ours(argoServer)
}

// An onboard of c1 that made no record does not hold the server: the owner may
// register it under another name and adopt that.
func TestFailedOnboardDoesNotHoldServer(t *testing.T) {
	h := newHarness(t)
	h.seedArgoCD("a1")
	b := onboardAt(argoServer)
	b["auth"] = map[string]any{"strategy": testMaterialStrategy}
	wantError(t, h.do("POST", "/v1/clusters", b), 422, "material")
	h.argo.PutCluster(owned("d1", argoServer, map[string]string{"env": "prod"}))
	if r := h.adopt("d1", map[string]any{"argocd_instance": "a1"}); r.Code != 201 {
		t.Fatalf("adopt d1: %d %s", r.Code, r.Body)
	}
	wantError(t, h.do("POST", "/v1/clusters", onboardAt(argoServer)), 409, "d1")
	h.recordKept("d1", argoServer)
}

// The record of a half-done adopt is gone: neither answer sends the user to
// the other call.
func TestHalfAdoptedRecordGone(t *testing.T) {
	h := halfAdopt(t)
	if err := h.argoClient().DeleteClusterByServer(t.Context(), ownerServer); err != nil {
		t.Fatal(err)
	}
	wantError(t, h.adopt("c1", map[string]any{"argocd_instance": "a1"}), 404, "register it in ArgoCD again")
	wantError(t, h.do("POST", "/v1/clusters", onboardAt(ownerServer)), 409, "adopt of cluster c1", "not finished", "/v1/clusters/c1:adopt", "ArgoCD instance a1")
	h.argo.PutCluster(owned("c1", ownerServer, map[string]string{"env": "prod"}))
	if r := h.adopt("c1", map[string]any{"argocd_instance": "a1"}); r.Code != 201 {
		t.Fatalf("adopt: %d %s", r.Code, r.Body)
	}
}

// record_servers is internal.
func TestRecordServersAreInternal(t *testing.T) {
	h := halfOnboard(t)
	if n := h.count(`SELECT count(*) FROM clusters WHERE record_servers = ARRAY[$1]`, argoServer); n != 1 {
		t.Fatal("record_servers does not hold our record")
	}
	if r := h.do("POST", "/v1/clusters", onboardAt(argoServer)); r.Code != 201 {
		t.Fatalf("onboard: %d %s", r.Code, r.Body)
	}
	all := h.tableText(t, "events") + h.tableText(t, "audit_log")
	for _, p := range []string{"/v1/clusters", "/v1/clusters/c1"} {
		all += h.do("GET", p, nil).Body.String()
	}
	if strings.Contains(strings.ToLower(strings.ReplaceAll(all, "_", "")), "recordservers") {
		t.Error("record_servers is in the API, an event or an audit row")
	}
}
