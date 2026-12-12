package api_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/authn/session"
)

func stringsOf(t *testing.T, v any) []string {
	t.Helper()
	list, ok := v.([]any)
	if !ok {
		t.Fatalf("%v is not a list", v)
	}
	out := []string{}
	for _, x := range list {
		out = append(out, x.(string))
	}
	return out
}

func TestMeBearer(t *testing.T) {
	h := loginHandler(t)
	for _, c := range []struct {
		token, subject string
		roles          []string
	}{
		{"admin-token", "token:admin", []string{"viewer", "operator", "admin"}},
		{"ops-token", "token:ops", []string{"viewer", "operator"}},
		{"viewer-token", "token:viewer", []string{"viewer"}},
	} {
		r := h.as(c.token, "GET", "/v1/me", nil)
		if r.Code != 200 {
			t.Fatalf("%s: %d %s", c.token, r.Code, r.Body)
		}
		m := r.json(t)
		if m["subject"] != c.subject || !slices.Equal(stringsOf(t, m["roles"]), c.roles) {
			t.Errorf("%s: %s", c.token, r.Body)
		}
		if v, ok := m["csrf_token"]; !ok || v != nil {
			t.Errorf("%s: csrf_token = %v (present %v), want null", c.token, v, ok)
		}
		if r.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("%s: Cache-Control = %q", c.token, r.Header().Get("Cache-Control"))
		}
	}
	if m := h.as("admin-token", "GET", "/v1/me", nil).json(t); !slices.Equal(stringsOf(t, m["groups"]), []string{"admins"}) {
		t.Errorf("groups = %v", m["groups"])
	}
}

func TestMeNoRole(t *testing.T) {
	h := loginHandler(t)
	r := h.as("nobody-token", "GET", "/v1/me", nil)
	if r.Code != 200 || !strings.Contains(r.Body.String(), `"roles":[]`) || !strings.Contains(r.Body.String(), `"groups":[]`) {
		t.Errorf("no-role /v1/me = %d %s, want 200 with roles [] and groups []", r.Code, r.Body)
	}
	wantProblem(t, "no-role GET /v1/clusters", h.as("nobody-token", "GET", "/v1/clusters", nil), 403, "")
	// The same for a session with no group.
	r = h.as("", "GET", "/v1/me", nil, "Cookie", cookie(noRoleSession))
	if r.Code != 200 || !strings.Contains(r.Body.String(), `"roles":[]`) {
		t.Errorf("no-role session /v1/me = %d %s", r.Code, r.Body)
	}
	wantProblem(t, "no-role session GET /v1/clusters", h.as("", "GET", "/v1/clusters", nil, "Cookie", cookie(noRoleSession)), 403, "")
}

func TestMeSession(t *testing.T) {
	r := loginHandler(t).as("", "GET", "/v1/me", nil, "Cookie", cookie(adminSession))
	if r.Code != 200 {
		t.Fatalf("%d %s", r.Code, r.Body)
	}
	m := r.json(t)
	if m["subject"] != "user:alice@example.com" || m["csrf_token"] != session.CSRFToken(adminSession) ||
		!slices.Equal(stringsOf(t, m["roles"]), []string{"viewer", "operator", "admin"}) {
		t.Errorf("session /v1/me = %s", r.Body)
	}
}

func TestMeNeedsLogin(t *testing.T) {
	wantProblem(t, "/v1/me with no login", loginHandler(t).as("", "GET", "/v1/me", nil), 401, "")
}
