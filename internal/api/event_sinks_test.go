package api_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/store/storetest"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/events/webhook"
)

// hookService receives events. It keeps the secret that each call was signed with, out
// of the ones it knows.
type hookService struct {
	*httptest.Server
	mu     sync.Mutex
	code   int
	hold   chan struct{} // when set, an answer waits for it or for the caller to go
	knows  []string
	signed []string
	types  []string
}

func newHookService(t *testing.T, knows ...string) *hookService {
	t.Helper()
	h := &hookService{code: 204, knows: knows}
	h.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var ts int64
		_, _ = fmt.Sscan(r.Header.Get(webhook.TimestampHeader), &ts)
		by := "nobody"
		for _, k := range h.knows {
			if _, sig := webhook.Sign([]byte(k), time.Unix(ts, 0), body); sig == r.Header.Get(webhook.SignatureHeader) {
				by = k
			}
		}
		h.mu.Lock()
		h.signed = append(h.signed, by)
		h.types = append(h.types, r.Header.Get(webhook.TypeHeader))
		hold, code := h.hold, h.code
		h.mu.Unlock()
		if hold != nil {
			select {
			case <-hold:
			case <-r.Context().Done():
				return
			}
		}
		w.WriteHeader(code)
		if code != 204 {
			_, _ = io.WriteString(w, "the body of the answer")
		}
	}))
	t.Cleanup(h.Close)
	return h
}

func (h *hookService) got() (signed, types []string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string{}, h.signed...), append([]string{}, h.types...)
}

const (
	eventSinks = "/v1/event-sinks"
	goodSecret = "s3cret-0123456789"
)

func newEventSink(over map[string]any) map[string]any {
	b := map[string]any{"name": "alerts", "url": "https://hooks.example.com/rm", "secret": goodSecret}
	for k, v := range over {
		b[k] = v
	}
	return b
}

func sinkSecret(t *testing.T, h *harness) string {
	t.Helper()
	row, err := h.store.GetEventSink(t.Context(), "alerts")
	if err != nil {
		t.Fatal(err)
	}
	if n := count(t, h, `SELECT count(*) FROM credentials WHERE ref LIKE 'db://event-sink/%'`); n != 1 {
		t.Errorf("stored secrets = %d, want 1", n)
	}
	v, err := h.creds.Get(t.Context(), row.SecretRef)
	if err != nil {
		t.Fatal(err)
	}
	return string(v)
}

// seedDeliveries gives sink one sent event and one that waits after an error.
func seedDeliveries(t *testing.T, h *harness, sink string) {
	t.Helper()
	storetest.Exec(t, h.store, `INSERT INTO events (type, subject_kind, subject_key, at) VALUES ('orphan.found', 'test', '`+sink+`1', '2026-12-01T10:00:00Z'), ('orphan.found', 'test', '`+sink+`2', '2026-12-01T11:00:00Z')`)
	storetest.Exec(t, h.store, `INSERT INTO event_deliveries (event_id, sink, state, last_error) SELECT id, '`+sink+`',
		CASE subject_key WHEN '`+sink+`1' THEN 'DELIVERED' ELSE 'PENDING' END,
		CASE subject_key WHEN '`+sink+`1' THEN '' ELSE 'webhook "`+sink+`": POST https://x answered 503' END FROM events WHERE subject_key IN ('`+sink+`1', '`+sink+`2')`)
}

func TestEventSinkCreate(t *testing.T) {
	h := newHarness(t)
	seedDeliveries(t, h, "alerts") // of a sink that is gone
	r := h.do("POST", eventSinks, newEventSink(map[string]any{"url": "https://hooks.example.com/rm/", "types": []string{"operation.failed", "breaker."}}))
	h.wantCode(t, r, 201, "")
	want := map[string]any{"name": "alerts", "type": "webhook", "managed_in": "api", "hidden": false, "url": "https://hooks.example.com/rm",
		"types": []any{"operation.failed", "breaker."}, "pending": 0.0, "dead": 0.0, "failing": false, "last_error": "", "last_delivered": nil}
	if got := r.json(t); !reflect.DeepEqual(got, want) {
		t.Errorf("created = %v, want %v", got, want)
	}
	if sinkSecret(t, h) != goodSecret {
		t.Error("the secret is not stored")
	}
	g := h.do("GET", eventSinks+"/alerts", nil)
	if g.Code != 200 || etag(g) != etag(r) || etag(g) == "" || !reflect.DeepEqual(g.json(t), want) {
		t.Errorf("GET = %d %s %s", g.Code, etag(g), g.Body)
	}
	h.wantCode(t, h.do("POST", eventSinks, newEventSink(nil)), 409, "")
	if sinkSecret(t, h) != goodSecret { // also checks that only 1 is stored
		t.Error("a refused create changed the secret")
	}
	h.wantCode(t, h.do("GET", eventSinks+"/nope", nil), 404, "")
	// No types is every event.
	h.wantCode(t, h.do("POST", eventSinks, newEventSink(map[string]any{"name": "audit"})), 201, `"types":[]`)
}

func TestEventSinkRefused(t *testing.T) {
	h := newHarness(t)
	for _, tc := range []struct {
		over map[string]any
		code int
		part string
	}{
		{map[string]any{"name": "Bad_Name"}, 422, "DNS label"},
		{map[string]any{"name": "api"}, 422, "reserved"},
		{map[string]any{"name": "bus"}, 409, "event sink bus is set in the server config"},
		{map[string]any{"url": ""}, 422, "url is required"},
		{map[string]any{"url": "file:///etc"}, 422, "url must start with http:// or https://"},
		{map[string]any{"url": "https://u:s3cret@h.example.com"}, 422, "user or password"},
		{map[string]any{"secret": ""}, 422, "secret is required"},
		{map[string]any{"secret": "s3cret-15-chars"}, 422, "at least 16 characters"},
		{map[string]any{"secret": goodSecret + "\n"}, 422, "control character"},
		{map[string]any{"types": []string{"operation.cancelled"}}, 422, "operation.cancelled"},
		{map[string]any{"types": []string{""}}, 422, "empty entry"},
		{map[string]any{"types": []string{"adapter.check"}}, 422, "matches no event type"},
		{map[string]any{"pending": 1}, 400, "unknown field"},
	} {
		r := h.do("POST", eventSinks, newEventSink(tc.over))
		if r.Code != tc.code || !strings.Contains(r.Body.String(), tc.part) || strings.Contains(r.Body.String(), "s3cret") {
			t.Errorf("%v = %d %s, want %d with %q", tc.over, r.Code, r.Body, tc.code, tc.part)
		}
	}
	if n := count(t, h, `SELECT count(*) FROM event_sinks`) + count(t, h, `SELECT count(*) FROM credentials`); n != 0 {
		t.Errorf("refused creates left %d rows", n)
	}
}

func TestEventSinkPatch(t *testing.T) {
	h := newHarness(t)
	tag := etag(h.do("POST", eventSinks, newEventSink(map[string]any{"types": []string{"breaker."}})))
	path := eventSinks + "/alerts"
	h.wantCode(t, h.do("PATCH", path, map[string]any{"types": []string{}}), 428, "")
	h.wantCode(t, h.do("PATCH", path, map[string]any{"types": []string{}}, "If-Match", `"999"`), 412, "")
	for _, b := range []map[string]any{{"name": "other"}, {"url": "file:///etc"}, {"types": []string{"nope"}}, {"secret": ""}, {"secret": "short"}} {
		h.wantCode(t, h.do("PATCH", path, b, "If-Match", tag), 422, "")
	}
	for _, tc := range []struct {
		body         map[string]any
		want, secret string
	}{
		{map[string]any{"types": []string{"cluster."}}, `"types":["cluster."]`, goodSecret},
		// The secret is never sent, so a new URL can keep it.
		{map[string]any{"url": "https://other.example.com"}, `"url":"https://other.example.com"`, goodSecret},
		{map[string]any{"secret": nil, "types": nil}, `"types":[]`, goodSecret},
		{map[string]any{"secret": "another-0123456789"}, `"url":"https://other.example.com"`, "another-0123456789"},
	} {
		r := h.do("PATCH", path, tc.body, "If-Match", tag)
		h.wantCode(t, r, 200, tc.want)
		if etag(r) == tag {
			t.Errorf("%v: the ETag did not change", tc.body)
		}
		tag = etag(r)
		if sinkSecret(t, h) != tc.secret {
			t.Errorf("%v: another secret is stored", tc.body)
		}
	}
}

func TestEventSinkDelete(t *testing.T) {
	h := newHarness(t)
	tag := etag(h.do("POST", eventSinks, newEventSink(nil)))
	path := eventSinks + "/alerts"
	seedDeliveries(t, h, "alerts")
	seedDeliveries(t, h, "bus")
	h.wantCode(t, h.do("GET", path, nil), 200, `"last_error":"POST https://x answered 503"`)
	h.wantCode(t, h.do("DELETE", path, nil), 428, "")
	h.wantCode(t, h.do("DELETE", path, nil, "If-Match", `"999"`), 412, "")
	h.wantCode(t, h.do("DELETE", path, nil, "If-Match", tag), 204, "")
	h.wantCode(t, h.do("GET", path, nil), 404, "")
	if n := count(t, h, `SELECT count(*) FROM credentials`); n != 0 {
		t.Error("the secret is left behind")
	}
	if a, b := count(t, h, `SELECT count(*) FROM event_deliveries WHERE sink = 'alerts'`), count(t, h, `SELECT count(*) FROM event_deliveries WHERE sink = 'bus'`); a != 0 || b != 2 {
		t.Errorf("deliveries: %d of the deleted one and %d of the other, want 0 and 2", a, b)
	}
	// Made again, it is another one: the old ETag must not work.
	h.wantCode(t, h.do("POST", eventSinks, newEventSink(nil)), 201, "")
	h.wantCode(t, h.do("PATCH", path, map[string]any{"secret": goodSecret + "x"}, "If-Match", tag), 412, "")
}

// A config sink is read only, and a webhook of the API with its name can only be
// deleted. That delete leaves the events of the config one alone.
func TestEventSinkOfTheConfig(t *testing.T) {
	h := newHarness(t)
	const msg = "event sink bus is set in the server config; change it there"
	seedDeliveries(t, h, "bus")
	g := h.do("GET", eventSinks+"/bus", nil)
	h.wantCode(t, g, 200, "")
	got := g.json(t)
	last, _ := time.Parse(time.RFC3339, fmt.Sprint(got["last_delivered"]))
	if etag(g) != "" || got["managed_in"] != "config" || got["url"] != "https://bus.example.com/in" || got["pending"] != 1.0 || got["failing"] != true ||
		!last.Equal(time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)) || !reflect.DeepEqual(got["types"], []any{"operation."}) {
		t.Errorf("config sink = %q %v", etag(g), got)
	}
	h.wantCode(t, h.do("PATCH", eventSinks+"/bus", map[string]any{"types": nil}), 409, msg)
	h.wantCode(t, h.do("DELETE", eventSinks+"/bus", nil), 409, msg)
	storetest.Exec(t, h.store, `INSERT INTO event_sinks (name, url, secret_ref) VALUES ('bus', 'https://b.example.com', 'db://event-sink/gone')`)
	g = h.do("GET", eventSinks+"/bus", nil)
	if got := g.json(t); got["hidden"] != true || got["pending"] != 0.0 || got["last_delivered"] != nil {
		t.Errorf("hidden webhook = %v", got)
	}
	items := h.do("GET", eventSinks, nil).json(t)["items"].([]any)
	if len(items) != 2 || items[0].(map[string]any)["managed_in"] != "config" || items[1].(map[string]any)["hidden"] != true {
		t.Errorf("items = %v", items)
	}
	h.wantCode(t, h.do("PATCH", eventSinks+"/bus", map[string]any{"types": nil}, "If-Match", etag(g)), 409, msg)
	h.wantCode(t, h.do("DELETE", eventSinks+"/bus", nil, "If-Match", etag(g)), 204, "")
	if n := count(t, h, `SELECT count(*) FROM event_deliveries WHERE sink = 'bus'`); n != 2 {
		t.Errorf("deliveries of the config sink = %d, want 2", n)
	}
}

func TestEventSinkTest(t *testing.T) {
	h := newHarness(t)
	svc := newHookService(t, goodSecret, "another-0123456789")
	before := count(t, h, `SELECT count(*) FROM audit_log`)
	h.wantCode(t, h.do("POST", eventSinks+":test", map[string]any{"url": svc.URL, "secret": goodSecret}), 200, `"status":204`)
	h.wantCode(t, h.do("POST", eventSinks+":test", map[string]any{"url": svc.URL}), 422, "secret is required")
	h.wantCode(t, h.do("POST", eventSinks+":test", map[string]any{"name": "alerts", "url": svc.URL}), 422, "secret is required")
	h.wantCode(t, h.do("POST", eventSinks+":test", map[string]any{"url": svc.URL, "secret": "short"}), 422, "16 characters")
	if n := count(t, h, `SELECT (SELECT count(*) FROM event_sinks) + (SELECT count(*) FROM credentials) + (SELECT count(*) FROM events) + (SELECT count(*) FROM audit_log)`) - before; n != 0 {
		t.Errorf("a test wrote %d rows", n)
	}
	// The stored secret is used for any URL, and a typed one wins.
	h.wantCode(t, h.do("POST", eventSinks, newEventSink(nil)), 201, "")
	h.wantCode(t, h.do("POST", eventSinks+":test", map[string]any{"name": "alerts", "url": svc.URL + "/"}), 200, "")
	h.wantCode(t, h.do("POST", eventSinks+":test", map[string]any{"name": "alerts", "url": svc.URL, "secret": "another-0123456789"}), 200, "")
	signed, types := svc.got()
	if want := []string{goodSecret, goodSecret, "another-0123456789"}; !reflect.DeepEqual(signed, want) {
		t.Errorf("signed with %v, want %v", signed, want)
	}
	if types[0] != "adapter.check" {
		t.Errorf("type = %s", types[0])
	}
	svc.mu.Lock()
	svc.code = 503
	svc.mu.Unlock()
	r := h.do("POST", eventSinks+":test", map[string]any{"name": "alerts", "url": svc.URL})
	h.wantCode(t, r, 422, "answered 503")
	if b := r.Body.String(); strings.Contains(b, "the body") || strings.Contains(b, "webhook ") {
		t.Errorf("the answer = %s", b)
	}
	storetest.Exec(t, h.store, `DELETE FROM credentials`)
	r = h.do("POST", eventSinks+":test", map[string]any{"name": "alerts", "url": svc.URL})
	h.wantCode(t, r, 422, "cannot read the stored secret")
	if strings.Contains(r.Body.String(), "db://") {
		t.Errorf("the answer shows the ref: %s", r.Body)
	}
}

func TestEventSinkTestsAtATime(t *testing.T) {
	h := newHarness(t)
	svc := newHookService(t)
	svc.hold = make(chan struct{})
	body := map[string]any{"url": svc.URL, "secret": goodSecret}
	raw, _ := json.Marshal(body)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var wg sync.WaitGroup
	for range 3 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			req := httptest.NewRequestWithContext(ctx, "POST", eventSinks+":test", strings.NewReader(string(raw)))
			req.Header.Set("Authorization", "Bearer admin-token")
			h.h.ServeHTTP(httptest.NewRecorder(), req)
		}()
	}
	eventually(t, 5*time.Second, "3 tests to run", func() bool { s, _ := svc.got(); return len(s) == 3 })
	h.wantCode(t, h.do("POST", eventSinks+":test", body), 429, "other tests run now")
	cancel()
	wg.Wait()
	svc.mu.Lock()
	svc.hold = nil
	svc.mu.Unlock()
	h.wantCode(t, h.do("POST", eventSinks+":test", body), 200, "")
}

func TestEventSinkSecretStaysSecret(t *testing.T) {
	h := newHarness(t)
	svc := newHookService(t)
	svc.code = 403
	var seen []string
	keep := func(r resp) resp { seen = append(seen, r.Body.String(), fmt.Sprint(r.Header())); return r }
	body := newEventSink(map[string]any{"url": svc.URL})
	keep(h.do("POST", eventSinks+":test", body))
	tag := etag(keep(h.do("POST", eventSinks, body)))
	tag = etag(keep(h.do("PATCH", eventSinks+"/alerts", map[string]any{"secret": goodSecret + "-2"}, "If-Match", tag)))
	keep(h.do("PATCH", eventSinks+"/alerts", map[string]any{"secret": goodSecret + "\n"}, "If-Match", tag))
	keep(h.do("PATCH", eventSinks+"/alerts", map[string]any{"secret": []string{goodSecret}}, "If-Match", tag))
	keep(h.do("POST", eventSinks+":test", map[string]any{"name": "alerts", "url": svc.URL}))
	keep(h.do("GET", eventSinks, nil))
	keep(h.do("DELETE", eventSinks+"/alerts", nil, "If-Match", tag))
	var s string
	if err := h.store.Pool().QueryRow(t.Context(), `SELECT (SELECT string_agg(a::text, ' ') FROM audit_log a) || coalesce((SELECT string_agg(e::text, ' ') FROM events e), '')`).Scan(&s); err != nil {
		t.Fatal(err)
	}
	seen = append(seen, s, h.logs.String())
	if n := count(t, h, `SELECT count(*) FROM audit_log WHERE object_kind = 'event_sink'`); n != 3 || !strings.Contains(s, "new_secret") {
		t.Errorf("audit rows = %d, want 3 (create, update, delete), so this test proves nothing", n)
	}
	for i, s := range seen {
		if strings.Contains(s, "s3cret") || strings.Contains(s, "p4ss") {
			t.Errorf("text %d holds a secret: %s", i, s)
		}
	}
}
