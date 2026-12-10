package api_test

import (
	"strings"
	"testing"
)

// A secret put in auth.config by mistake is refused before anything is
// stored: auth configs are decoded strictly and checked before step 0.
func TestOnboardSecretInAuthConfigNeverStored(t *testing.T) {
	const sentinel = "SENTINEL"
	h := newHarness(t)
	h.seedArgoCD("a1")
	r := h.do("POST", "/v1/clusters", providedTokenBody("c1", map[string]any{"strategy": "provided-token", "config": map[string]any{"token": sentinel}}))
	if r.Code != 422 {
		t.Fatalf("onboard: %d %s, want 422", r.Code, r.Body)
	}
	if strings.Contains(r.Body.String(), sentinel) {
		t.Errorf("response holds the value: %s", r.Body)
	}
	if g := h.do("GET", "/v1/clusters/c1", nil); g.Code != 404 {
		t.Errorf("cluster row: %d %s, want 404", g.Code, g.Body)
	}
	for _, tbl := range []string{"clusters", "operations", "audit_log"} {
		if strings.Contains(h.tableText(t, tbl), sentinel) {
			t.Errorf("table %s holds the value", tbl)
		}
	}
	if strings.Contains(h.logs.String(), sentinel) {
		t.Error("logs hold the value")
	}
}

func TestOnboardAuthConfigNotObject422(t *testing.T) {
	h := newHarness(t)
	h.seedArgoCD("a1")
	for _, cfg := range []any{[]any{"x"}, "x", 1} {
		r := h.do("POST", "/v1/clusters", providedTokenBody("c1", map[string]any{"strategy": "provided-token", "config": cfg, "material": map[string]any{"token": "t"}}))
		if r.Code != 422 {
			t.Errorf("config %v: %d %s, want 422", cfg, r.Code, r.Body)
		}
	}
	if g := h.do("GET", "/v1/clusters/c1", nil); g.Code != 404 {
		t.Errorf("cluster row: %d %s, want 404", g.Code, g.Body)
	}
}

func TestSetAuthSecretInAuthConfigNeverStored(t *testing.T) {
	const sentinel = "SENTINEL"
	h := newHarness(t)
	h.seedArgoCD("a1")
	cur := h.do("POST", "/v1/clusters", providedTokenBody("c1", map[string]any{"strategy": "provided-token", "material": map[string]any{"token": "tok"}}))
	if cur.Code != 201 {
		t.Fatalf("onboard: %d %s", cur.Code, cur.Body)
	}
	cur = h.do("GET", "/v1/clusters/c1", nil)
	r := h.put("/v1/clusters/c1/argocd-auth", map[string]any{"config": map[string]any{"token": sentinel}, "material": map[string]any{"token": "tok2"}}, cur)
	if r.Code != 422 {
		t.Fatalf("set auth: %d %s, want 422", r.Code, r.Body)
	}
	if now := h.do("GET", "/v1/clusters/c1", nil); etag(now) != etag(cur) {
		t.Error("cluster row changed")
	}
	for _, tbl := range []string{"clusters", "operations", "audit_log"} {
		if strings.Contains(h.tableText(t, tbl), sentinel) {
			t.Errorf("table %s holds the value", tbl)
		}
	}
	if got := h.argo.ClustersNamed("c1"); len(got) != 1 || got[0].Config.BearerToken != "tok" {
		t.Errorf("argocd record changed: %+v", got)
	}
}
