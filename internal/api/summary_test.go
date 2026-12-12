package api_test

import "testing"

func TestGetSummary(t *testing.T) {
	h := newHarness(t)
	r := h.as("viewer-token", "GET", "/v1/summary", nil)
	if r.Code != 200 {
		t.Fatalf("%d %s", r.Code, r.Body)
	}
	m := r.json(t)
	for _, k := range []string{"clusters", "instances", "operations"} {
		if m[k] == nil {
			t.Errorf("%s missing or null: %s", k, r.Body)
		}
	}
	wantProblem(t, "GET /v1/summary with no login", h.as("", "GET", "/v1/summary", nil), 401, "")
}
