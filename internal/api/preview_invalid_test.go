package api_test

import (
	"strings"
	"testing"
)

const previewAgent = "/v1/clusters/c1/instances/agent:preview"

// agent seeds the addon "agent": its versions need the key clusterID, which has no default.
// Version 0.9.0 is blocked. An overlay gives replicas. The addon "zoned" is the same, and
// its overlay has a template with a cluster label that is not set.
func (h *harness) agent() {
	h.t.Helper()
	h.ready()
	schema := map[string]any{"type": "object", "required": []string{"clusterID"}, "properties": map[string]any{
		"clusterID": map[string]any{"type": "string"},
		"replicas":  map[string]any{"type": "integer"},
	}}
	art := map[string]any{"repo_url": "https://charts.example.com", "chart": "agent", "target_revision": "1.0.0"}
	for _, req := range []struct {
		path string
		body map[string]any
	}{
		{"/v1/addons", map[string]any{"name": "agent", "target_namespace": "agent"}},
		{"/v1/addons/agent/versions", map[string]any{"version": "1.0.0", "artifact": art, "values_schema": schema}},
		{"/v1/addons/agent/versions", map[string]any{"version": "0.9.0", "artifact": art, "values_schema": schema, "status": "blocked"}},
		{"/v1/addons/agent/overlays", map[string]any{"name": "prod", "selector": "env=prod", "values": map[string]any{"replicas": 1}}},
		{"/v1/addons", map[string]any{"name": "zoned", "target_namespace": "zoned"}},
		{"/v1/addons/zoned/versions", map[string]any{"version": "1.0.0", "artifact": art, "values_schema": schema}},
		{"/v1/addons/zoned/overlays", map[string]any{"name": "prod", "selector": "env=prod", "values": map[string]any{"zone": "{{ .Cluster.Labels.zone }}"}}},
	} {
		if r := h.do("POST", req.path, req.body); r.Code != 201 {
			h.t.Fatalf("seed %s: %d %s", req.path, r.Code, r.Body)
		}
	}
}

// The text is the same one that a write gives.
const noClusterID = "values: values do not match the schema: at '': missing property 'clusterID'"

func TestPreviewAllowInvalidGivesTheValuesAndTheError(t *testing.T) {
	h := newHarness(t)
	h.agent()
	body := map[string]any{"addon": "agent", "version": "1.0.0"}
	r := h.as("ops-token", "POST", previewAgent+"?allow_invalid=true", body)
	if r.Code != 200 {
		t.Fatalf("allow_invalid=true: %d %s", r.Code, r.Body)
	}
	b := r.json(t)
	if v := b["values"].(map[string]any); v["replicas"] != float64(1) || len(v) != 1 {
		t.Errorf("values = %v", v)
	}
	if b["values_error"] != noClusterID {
		t.Errorf("values_error = %v, want %s", b["values_error"], noClusterID)
	}

	// The error names the field, never its value.
	r = h.as("ops-token", "POST", previewAgent+"?allow_invalid=true", map[string]any{"addon": "agent", "version": "1.0.0",
		"values": map[string]any{"clusterID": "x", "replicas": "s3cret"}})
	if e, _ := r.json(t)["values_error"].(string); r.Code != 200 || !strings.Contains(e, "'/replicas'") || strings.Contains(e, "s3cret") {
		t.Errorf("a wrong type: %d %s", r.Code, r.Body)
	}

	// Valid values give no error.
	valid := map[string]any{"addon": "agent", "version": "1.0.0", "values": map[string]any{"clusterID": "x"}}
	r = h.as("ops-token", "POST", previewAgent+"?allow_invalid=true", valid)
	if _, has := r.json(t)["values_error"]; r.Code != 200 || has {
		t.Errorf("valid values: %d %s", r.Code, r.Body)
	}
}

func TestPreviewWithoutAllowInvalidStaysAsItWas(t *testing.T) {
	h := newHarness(t)
	h.agent()
	body := map[string]any{"addon": "agent", "version": "1.0.0"}
	for _, q := range []string{"", "?allow_invalid=false", "?allow_invalid="} {
		wantProblem(t, "preview"+q, h.as("ops-token", "POST", previewAgent+q, body), 422, noClusterID)
	}
	wantProblem(t, "a bad flag", h.as("ops-token", "POST", previewAgent+"?allow_invalid=maybe", body), 400, "allow_invalid must be true or false")
}

// allow_invalid is for the preview only: a write never skips the schema.
func TestWriteIgnoresAllowInvalid(t *testing.T) {
	h := newHarness(t)
	h.agent()
	r := h.as("ops-token", "PUT", "/v1/clusters/c1/instances/agent?allow_invalid=true", map[string]any{"addon": "agent", "version": "1.0.0"})
	wantProblem(t, "PUT", r, 422, noClusterID)
	if n := opsCount(h); n != 0 {
		t.Errorf("operations = %d", n)
	}
}

// Every other rule of a write still refuses the preview.
func TestPreviewAllowInvalidKeepsTheOtherRules(t *testing.T) {
	h := newHarness(t)
	h.agent()
	for name, tc := range map[string]struct {
		path string
		body map[string]any
		code int
		want string
	}{
		"blocked version":    {previewAgent, map[string]any{"addon": "agent", "version": "0.9.0"}, 422, "is blocked"},
		"template":           {"/v1/clusters/c1/instances/zoned:preview", map[string]any{"addon": "zoned", "version": "1.0.0"}, 422, `cluster label "zone" is not set`},
		"free-form values":   {previewAgent, map[string]any{"addon": "agent", "version": "1.0.0", "values": map[string]any{"extra": 1}}, 422, "outside the addon's schema"},
		"unknown addon":      {previewAgent, map[string]any{"addon": "nope"}, 422, "does not exist"},
		"no default version": {previewAgent, map[string]any{"addon": "agent"}, 422, "no default version"},
		"missing depends_on": {"/v1/clusters/c1/instances/b:preview", map[string]any{"addon": "b"}, 422, "depends on"},
		"unknown cluster":    {"/v1/clusters/nope/instances/agent:preview", map[string]any{"addon": "agent", "version": "1.0.0"}, 404, "does not exist"},
		"bad namespace":      {previewAgent, map[string]any{"addon": "agent", "version": "1.0.0", "namespace": "Not_OK"}, 422, "DNS label"},
		"reserved name":      {"/v1/clusters/c1/instances/namespaces:preview", map[string]any{"addon": "agent", "version": "1.0.0"}, 422, "reserved"},
		"kubernetes version": {"/v1/clusters/c1/instances/a:preview", map[string]any{"addon": "a", "version": "2.0.0"}, 422, "Kubernetes"},
	} {
		r := h.as("ops-token", "POST", tc.path+"?allow_invalid=true", tc.body)
		if d, _ := r.json(t)["detail"].(string); r.Code != tc.code || !strings.Contains(d, tc.want) {
			t.Errorf("%s: %d %s, want %d with %s", name, r.Code, r.Body, tc.code, tc.want)
		}
	}
	if r := h.as("viewer-token", "POST", previewAgent+"?allow_invalid=true", map[string]any{"addon": "agent", "version": "1.0.0"}); r.Code != 403 {
		t.Errorf("viewer: %d %s", r.Code, r.Body)
	}
}
