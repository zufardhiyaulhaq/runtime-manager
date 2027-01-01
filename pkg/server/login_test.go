package server_test

import (
	"io"
	"net/http"
	"strings"
	"testing"
)

// get sends a GET with the given headers and does not follow redirects.
func (r *running) get(t *testing.T, path string, headers ...string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest("GET", r.url+path, nil)
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	c := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

// metric returns the value text of the metric line that starts with name
// (with its labels), or "" when there is none.
func (r *running) metric(t *testing.T, name string) string {
	t.Helper()
	resp, err := http.Get(r.ops + "/metrics")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	for _, line := range strings.Split(string(b), "\n") {
		if v, ok := strings.CutPrefix(line, name+" "); ok {
			return v
		}
	}
	return ""
}

// TestLogin: a browser logs in with the token of RM_ADMIN_TOKEN. The config
// names nothing for it, and there is no external_url.
func TestLogin(t *testing.T) {
	r := start(t)
	resp, err := http.Post(r.url+"/auth/token-login", "application/json", strings.NewReader(`{"token":"`+adminToken+`"}`))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent || len(resp.Cookies()) != 1 {
		t.Fatalf("login = %d with cookies %v", resp.StatusCode, resp.Cookies())
	}
	ck := resp.Cookies()[0]
	if code, body := r.get(t, "/v1/clusters", "Cookie", ck.Name+"="+ck.Value); code != 200 {
		t.Errorf("GET /v1/clusters with the session = %d %s", code, body)
	}
	if code, _ := r.get(t, "/v1/clusters"); code != 401 {
		t.Errorf("GET /v1/clusters with no login = %d, want 401", code)
	}
	if v := r.metric(t, `runtime_manager_logins_total{result="ok"}`); v != "1" {
		t.Errorf(`logins_total{result="ok"} = %q, want 1`, v)
	}
}
