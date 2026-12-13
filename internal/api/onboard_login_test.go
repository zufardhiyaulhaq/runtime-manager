package api_test

import (
	"context"
	"encoding/base64"
	"reflect"
	"strings"
	"testing"
)

func TestOnboardServerTaken409(t *testing.T) {
	h := newHarness(t)
	h.seedArgoCD("a1")
	if r := h.do("POST", "/v1/clusters", onboardBody("c2", "a1")); r.Code != 201 {
		t.Fatalf("onboard c2: %d %s", r.Code, r.Body)
	}
	before := h.argo.ClustersNamed("c2")
	r := h.do("POST", "/v1/clusters", onboardBody("c1", "a1")) // same server as c2
	if r.Code != 409 || !strings.Contains(r.Body.String(), "c2") {
		t.Fatalf("onboard c1: %d %s", r.Code, r.Body)
	}
	if after := h.argo.ClustersNamed("c2"); len(after) != 1 || !reflect.DeepEqual(after, before) {
		t.Errorf("c2 record changed: %+v", after)
	}
	if len(h.argo.ClustersNamed("c1")) != 0 || len(h.argo.Clusters()) != 1 {
		t.Errorf("records = %+v", h.argo.Clusters())
	}
}

func TestInlineMaterialNeverStored(t *testing.T) {
	const sentinel = "SENTINEL-TOKEN"
	h := newHarness(t)
	h.seedArgoCD("a1")
	body := map[string]any{
		"name": "c1", "argocd_instance": "a1",
		"argocd_endpoint": map[string]any{"server": "https://10.0.0.10:6443"},
		"auth":            map[string]any{"strategy": testMaterialStrategy, "material": map[string]any{"token": sentinel}},
	}
	var bodies []string
	// A failed call first: its error must not carry the material either.
	h.argo.FailNext("POST /api/v1/clusters", 500)
	r := h.do("POST", "/v1/clusters", body)
	if r.Code != 502 {
		t.Fatalf("failed onboard: %d %s", r.Code, r.Body)
	}
	bodies = append(bodies, r.Body.String())
	r = h.do("POST", "/v1/clusters", body)
	if r.Code != 201 {
		t.Fatalf("onboard: %d %s", r.Code, r.Body)
	}
	bodies = append(bodies, r.Body.String())
	// The material did reach ArgoCD, so the test proves it was used.
	if got := h.argo.ClustersNamed("c1"); len(got) != 1 || got[0].Config.BearerToken != sentinel {
		t.Fatalf("argocd records = %+v", got)
	}
	for _, path := range []string{"/v1/clusters", "/v1/clusters/c1", "/v1/operations", "/v1/audit"} {
		r := h.do("GET", path, nil)
		if r.Code != 200 {
			t.Fatalf("GET %s: %d %s", path, r.Code, r.Body)
		}
		bodies = append(bodies, r.Body.String())
	}
	b64 := base64.StdEncoding.EncodeToString([]byte(sentinel))
	for i, b := range bodies {
		if strings.Contains(b, sentinel) || strings.Contains(b, b64) {
			t.Errorf("response %d holds the material: %s", i, b)
		}
	}
	for _, tbl := range []string{"clusters", "operations", "audit_log"} {
		var dump string
		if err := h.store.Pool().QueryRow(context.Background(), `SELECT coalesce(string_agg(t::text, ' '), '') FROM `+tbl+` t`).Scan(&dump); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(dump, sentinel) || strings.Contains(dump, b64) {
			t.Errorf("table %s holds the material", tbl)
		}
	}
	if logs := h.logs.String(); logs == "" || strings.Contains(logs, sentinel) || strings.Contains(logs, b64) {
		t.Errorf("logs are empty or hold the material:\n%s", logs)
	}
}
