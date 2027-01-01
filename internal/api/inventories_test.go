package api_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store/storetest"
)

// inventoryService is an http inventory.
type inventoryService struct {
	*httptest.Server
	mu       sync.Mutex
	clusters []map[string]any
	code     int
	hold     chan struct{} // when set, an answer waits for it or for the caller to go
	during   func()        // runs once, while a call waits for its answer
	auth     []string
	asked    int // calls for a kubeconfig
}

func newInventoryService(t *testing.T, names ...string) *inventoryService {
	t.Helper()
	c := &inventoryService{code: 200}
	for _, n := range names {
		c.clusters = append(c.clusters, map[string]any{"name": n, "labels": map[string]string{"env": "prod"}, "has_kubeconfig": true,
			"endpoint": map[string]string{"server": "https://" + n + ".example.com:6443"}})
	}
	c.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c.mu.Lock()
		c.auth = append(c.auth, r.Header.Get("Authorization"))
		hold, code, during := c.hold, c.code, c.during
		c.during = nil
		var body any = map[string]any{"clusters": c.clusters}
		if strings.HasSuffix(r.URL.Path, "/kubeconfig") {
			c.asked++
		}
		if n, ok := strings.CutPrefix(r.URL.Path, "/clusters/"); ok {
			for _, cl := range c.clusters {
				if cl["name"] == n {
					body = cl
				}
			}
		}
		raw, _ := json.Marshal(body)
		c.mu.Unlock()
		if during != nil {
			during()
		}
		if hold != nil {
			select {
			case <-hold:
			case <-r.Context().Done():
				return
			}
		}
		if code != 200 {
			http.Error(w, "you sent "+r.Header.Get("Authorization"), code)
			return
		}
		_, _ = w.Write(raw)
	}))
	t.Cleanup(c.Close)
	return c
}

func (c *inventoryService) calls() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.auth...)
}

const inventories = "/v1/inventories"

func newInventory(over map[string]any) map[string]any {
	b := map[string]any{"name": "cmdb", "url": "https://cmdb.example.com"}
	for k, v := range over {
		b[k] = v
	}
	return b
}

func inventoryRefs(t *testing.T, h *harness) []string {
	t.Helper()
	var out []string
	if err := h.store.Pool().QueryRow(t.Context(), `SELECT coalesce(array_agg(ref ORDER BY ref), '{}') FROM credentials WHERE ref LIKE 'db://inventory/%'`).Scan(&out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestInventoryRoles(t *testing.T) {
	h := newHarness(t)
	for _, token := range []string{"viewer-token", "ops-token", ""} {
		want := 403
		if token == "" {
			want = 401
		}
		for _, c := range [][2]string{{"POST", inventories}, {"GET", inventories + "/cmdb"}, {"PATCH", inventories + "/cmdb"}, {"DELETE", inventories + "/cmdb"},
			{"POST", inventories + ":test"}, {"GET", inventories + "/inv1/clusters"}} {
			if r := h.as(token, c[0], c[1], newInventory(nil), "If-Match", `"1"`); r.Code != want {
				t.Errorf("%q %s %s = %d, want %d", token, c[0], c[1], r.Code, want)
			}
		}
	}
	h.wantCode(t, h.as("viewer-token", "GET", inventories, nil), 200, `"managed_in":"config"`)
}

func TestInventoryCreate(t *testing.T) {
	h := newHarness(t)
	storetest.Exec(t, h.store, `INSERT INTO sync_status (kind, name, error) VALUES ('inventory', 'cmdb', 'an old error'), ('catalog', 'cmdb', 'of a catalog source')`)
	r := h.do("POST", inventories, newInventory(map[string]any{"url": "https://cmdb.example.com/rm/", "token": "s3cret-token"}))
	h.wantCode(t, r, 201, "")
	got := r.json(t)
	for k, want := range map[string]any{"name": "cmdb", "type": "http", "managed_in": "api", "url": "https://cmdb.example.com/rm",
		"interval_seconds": 3600.0, "has_token": true, "hidden": false, "clusters": 0.0, "error": "", "last_attempt_at": nil} {
		if !reflect.DeepEqual(got[k], want) {
			t.Errorf("%s = %v, want %v", k, got[k], want)
		}
	}
	if etag(r) != `"1"` {
		t.Errorf("ETag = %s", etag(r))
	}
	if refs := inventoryRefs(t, h); len(refs) != 1 || !strings.HasPrefix(refs[0], "db://inventory/cmdb/token/") {
		t.Errorf("credential refs = %v", refs)
	}
	g := h.do("GET", inventories+"/cmdb", nil)
	if g.Code != 200 || etag(g) != `"1"` || !reflect.DeepEqual(g.json(t), got) {
		t.Errorf("GET = %d %s %s", g.Code, etag(g), g.Body)
	}
	// The same name again: refused, and the new token is not left behind.
	h.wantCode(t, h.do("POST", inventories, newInventory(map[string]any{"token": "other"})), 409, "")
	if refs := inventoryRefs(t, h); len(refs) != 1 {
		t.Errorf("credential refs after a refused create = %v", refs)
	}
	if n := count(t, h, `SELECT count(*) FROM audit_log WHERE object_kind = 'inventory' AND action = 'create'`); n != 1 {
		t.Errorf("audit rows = %d, want 1", n)
	}
	if n := count(t, h, `SELECT count(*) FROM sync_status WHERE kind = 'catalog'`); n != 1 {
		t.Error("the status of a catalog source with the same name is gone")
	}
	h.wantCode(t, h.do("GET", inventories+"/nope", nil), 404, "")
	c := h.do("GET", inventories+"/inv1", nil)
	if c.Code != 200 || etag(c) != "" || c.json(t)["managed_in"] != "config" {
		t.Errorf("GET of a config inventory = %d %q %s", c.Code, etag(c), c.Body)
	}
}

func TestInventoryRefused(t *testing.T) {
	h := newHarness(t)
	for _, tc := range []struct {
		over map[string]any
		code int
		part string
	}{
		{map[string]any{"name": "Bad_Name"}, 422, "DNS label"},
		{map[string]any{"name": ""}, 422, "DNS label"},
		{map[string]any{"name": "builtin"}, 422, "reserved"},
		{map[string]any{"name": "inline"}, 422, "reserved"},
		{map[string]any{"name": "api"}, 422, "reserved"},
		{map[string]any{"name": "inv1"}, 409, "inventory inv1 is set in the server config"},
		{map[string]any{"url": ""}, 422, "url is required"},
		{map[string]any{"url": "file:///etc"}, 422, "url must start with http:// or https://"},
		{map[string]any{"url": "https://u:s3cret@c.example.com"}, 422, "user or password"},
		{map[string]any{"token": "x\n"}, 422, "control character"},
		{map[string]any{"interval_seconds": 59}, 422, "interval_seconds must be 60 to 86400"},
		{map[string]any{"interval_seconds": 0}, 422, "interval_seconds must be 60 to 86400"},
		{map[string]any{"interval_seconds": 86401}, 422, "interval_seconds must be 60 to 86400"},
		{map[string]any{"has_token": true}, 400, "unknown field"},
	} {
		r := h.do("POST", inventories, newInventory(tc.over))
		if r.Code != tc.code || !strings.Contains(r.Body.String(), tc.part) || strings.Contains(r.Body.String(), "s3cret") {
			t.Errorf("%v = %d %s, want %d with %q", tc.over, r.Code, r.Body, tc.code, tc.part)
		}
	}
	h.wantCode(t, h.do("POST", inventories, newInventory(map[string]any{"url": "http://cmdb.internal:8080", "interval_seconds": 60})), 201, "")
	if refs := inventoryRefs(t, h); len(refs) != 0 {
		t.Errorf("credential refs = %v, want none", refs)
	}
}

func TestInventoryPatch(t *testing.T) {
	h := newHarness(t)
	h.wantCode(t, h.do("POST", inventories, newInventory(map[string]any{"token": "one"})), 201, "")
	path := inventories + "/cmdb"
	rv := 1
	patch := func(body map[string]any) map[string]any {
		t.Helper()
		r := h.do("PATCH", path, body, "If-Match", fmt.Sprintf(`"%d"`, rv))
		if r.Code != 200 {
			t.Fatalf("PATCH %v = %d %s", body, r.Code, r.Body)
		}
		rv++
		if etag(r) != fmt.Sprintf(`"%d"`, rv) {
			t.Errorf("ETag = %s, want %d", etag(r), rv)
		}
		return r.json(t)
	}
	token := func() string {
		t.Helper()
		row, err := h.store.GetInventory(t.Context(), "cmdb")
		if err != nil {
			t.Fatal(err)
		}
		refs := inventoryRefs(t, h)
		if row.TokenRef == "" {
			if len(refs) != 0 {
				t.Errorf("a token is left behind: %v", refs)
			}
			return ""
		}
		if len(refs) != 1 || refs[0] != row.TokenRef {
			t.Errorf("refs = %v, want only %s", refs, row.TokenRef)
		}
		v, err := h.creds.Get(t.Context(), row.TokenRef)
		if err != nil {
			t.Fatal(err)
		}
		return string(v)
	}

	h.wantCode(t, h.do("PATCH", path, map[string]any{"interval_seconds": 60}), 428, "")
	h.wantCode(t, h.do("PATCH", path, map[string]any{"interval_seconds": 60}, "If-Match", `"7"`), 412, "")
	for _, b := range []map[string]any{{"name": "other"}, {"url": "file:///etc"}, {"interval_seconds": 5}, {"token": "a\n"}} {
		h.wantCode(t, h.do("PATCH", path, b, "If-Match", `"1"`), 422, "")
	}
	if got := patch(map[string]any{"interval_seconds": 60}); got["interval_seconds"] != 60.0 || got["has_token"] != true || token() != "one" {
		t.Errorf("after a new interval: %v", got)
	}
	// The same URL in another spelling is no new URL.
	patch(map[string]any{"url": "https://cmdb.example.com/"})
	if token() != "one" {
		t.Error("a '/' at the end of the URL removed the token")
	}
	patch(map[string]any{"token": "two"})
	if token() != "two" {
		t.Error("the new token is not stored")
	}
	if got := patch(map[string]any{"url": "https://evil.example.com"}); got["has_token"] != false || token() != "" {
		t.Errorf("a new URL has still the token: %v", got)
	}
	patch(map[string]any{"url": "https://cmdb.example.com", "token": "three"})
	if token() != "three" {
		t.Error("a new URL with a token must store the token")
	}
	if got := patch(map[string]any{"token": ""}); got["has_token"] != false || token() != "" {
		t.Errorf("an empty token must remove the stored one: %v", got)
	}
}

// The clusters of a deleted inventory stay, and are builtin from then on.
func TestInventoryDelete(t *testing.T) {
	h := newHarness(t)
	h.seedArgoCD("a1")
	svc := newInventoryService(t, "c1", "c2")
	h.wantCode(t, h.do("POST", inventories, newInventory(map[string]any{"url": svc.URL, "token": "one"})), 201, "")
	for _, n := range []string{"c1", "c2"} {
		h.wantCode(t, h.do("POST", "/v1/clusters", inventoryBody(n, "a1", "cmdb")), 201, `"inventory":"cmdb"`)
	}
	storetest.Exec(t, h.store, `UPDATE clusters SET inventory_missing = true, inventory_note = 'a note' WHERE name = 'c1'`)
	storetest.Exec(t, h.store, `INSERT INTO sync_status (kind, name) VALUES ('inventory', 'cmdb'), ('inventory', 'inv1'), ('catalog', 'cmdb')`)
	before := count(t, h, `SELECT count(*) FROM audit_log WHERE object_kind = 'cluster'`)
	path := inventories + "/cmdb"
	// An offboarded cluster does not use the inventory any more.
	h.wantCode(t, h.do("GET", path, nil), 200, `"clusters":2`)
	storetest.Exec(t, h.store, `UPDATE clusters SET state = 'OFFBOARDED' WHERE name = 'c2'`)
	h.wantCode(t, h.do("GET", path, nil), 200, `"clusters":1`)
	h.wantCode(t, h.do("GET", inventories, nil), 200, `"clusters":1`)
	h.wantCode(t, h.do("DELETE", path, nil), 428, "")
	h.wantCode(t, h.do("DELETE", path, nil, "If-Match", `"9"`), 412, "")
	h.wantCode(t, h.do("DELETE", path, nil, "If-Match", `"1"`), 204, "")
	h.wantCode(t, h.do("GET", path, nil), 404, "")
	if refs := inventoryRefs(t, h); len(refs) != 0 {
		t.Errorf("credential refs = %v, want none", refs)
	}
	if n := count(t, h, `SELECT count(*) FROM sync_status`); n != 2 {
		t.Errorf("status rows = %d, want the 2 others", n)
	}
	for _, n := range []string{"c1", "c2"} {
		c := h.do("GET", "/v1/clusters/"+n, nil).json(t)
		if c["inventory"] != "builtin" || c["inventory_missing"] != false || !reflect.DeepEqual(c["labels"], map[string]any{"env": "prod"}) {
			t.Errorf("%s = %v", n, c)
		}
	}
	if n := count(t, h, `SELECT count(*) FROM audit_log WHERE object_kind = 'cluster'`) - before; n != 2 {
		t.Errorf("audit rows of clusters = %d, want 2", n)
	}
	// The same cluster by hand is the same cluster now.
	b := onboardBody("c1", "a1")
	b["argocd_endpoint"] = map[string]any{"server": "https://c1.example.com:6443"}
	h.wantCode(t, h.do("POST", "/v1/clusters", b), 200, `"inventory":"builtin"`)
}

// An inventory that is deleted while an onboarding reads it must not leave a cluster
// that belongs to nothing.
func TestInventoryDeletedDuringOnboard(t *testing.T) {
	h := newHarness(t)
	h.seedArgoCD("a1")
	svc := newInventoryService(t, "c1")
	h.wantCode(t, h.do("POST", inventories, newInventory(map[string]any{"url": svc.URL})), 201, "")
	b := inventoryBody("c1", "a1", "cmdb")
	svc.during = func() {
		if err := h.store.InTx(context.Background(), func(tx *store.Tx) error { return tx.DeleteInventory("cmdb", 1) }); err != nil {
			t.Error(err)
		}
	}
	h.wantCode(t, h.do("POST", "/v1/clusters", b), 409, "inventory cmdb was deleted")
	if n := count(t, h, `SELECT count(*) FROM clusters`); n != 0 {
		t.Errorf("clusters = %d, want 0", n)
	}
	// An edit in between is fine.
	h.wantCode(t, h.do("POST", inventories, newInventory(map[string]any{"url": svc.URL})), 201, "")
	svc.during = func() {
		storetest.Exec(t, h.store, `UPDATE inventories SET interval_seconds = 60, rv = nextval('inventories_rv')`)
	}
	h.wantCode(t, h.do("POST", "/v1/clusters", b), 201, "")
}

// A config inventory is read only, and one of the API with its name can only be
// deleted. That delete leaves the config one, its clusters and its status alone.
func TestInventoryOfTheConfig(t *testing.T) {
	h := newHarness(t)
	h.seedArgoCD("a1")
	h.inv.set(invCluster("c1"))
	h.wantCode(t, h.do("POST", "/v1/clusters", inventoryBody("c1", "a1", "inv1")), 201, "")
	const msg = "inventory inv1 is set in the server config; change it there"
	h.wantCode(t, h.do("PATCH", inventories+"/inv1", map[string]any{"interval_seconds": 60}), 409, msg)
	h.wantCode(t, h.do("DELETE", inventories+"/inv1", nil), 409, msg)
	storetest.Exec(t, h.store, `INSERT INTO sync_status (kind, name, error) VALUES ('inventory', 'inv1', 'e1')`)
	storetest.Exec(t, h.store, `INSERT INTO inventories (name, url) VALUES ('inv1', 'https://cmdb.example.com')`)
	g := h.do("GET", inventories+"/inv1", nil)
	if g.Code != 200 || etag(g) != `"1"` || g.json(t)["hidden"] != true || g.json(t)["clusters"] != 0.0 || g.json(t)["error"] != "" {
		t.Errorf("GET of a hidden inventory = %d %q %s", g.Code, etag(g), g.Body)
	}
	h.wantCode(t, h.do("PATCH", inventories+"/inv1", map[string]any{"interval_seconds": 60}, "If-Match", `"1"`), 409, msg)
	h.wantCode(t, h.do("DELETE", inventories+"/inv1", nil, "If-Match", `"1"`), 204, "")
	g = h.do("GET", inventories+"/inv1", nil)
	if g.json(t)["managed_in"] != "config" || g.json(t)["error"] != "e1" {
		t.Errorf("the config inventory = %s", g.Body)
	}
	h.wantCode(t, h.do("GET", "/v1/clusters/c1", nil), 200, `"inventory":"inv1"`)
}

func TestInventoryTest(t *testing.T) {
	h := newHarness(t)
	svc := newInventoryService(t, "c1", "c2")
	svc.clusters = append(svc.clusters, map[string]any{"name": "Bad_Name", "endpoint": map[string]string{"server": "https://x.example.com"}})
	before := count(t, h, `SELECT count(*) FROM audit_log`)
	body := map[string]any{"name": "cmdb", "url": svc.URL, "token": "s3cret-token"}
	r := h.do("POST", inventories+":test", body)
	h.wantCode(t, r, 200, "")
	got := r.json(t)
	if got["clusters"] != 3.0 || got["with_kubeconfig"] != 2.0 || len(got["errors"].([]any)) != 1 || !reflect.DeepEqual(got["gone"], []any{}) {
		t.Errorf("test = %v", got)
	}
	if c := svc.calls(); len(c) != 1 || c[0] != "Bearer s3cret-token" || svc.asked != 0 {
		t.Errorf("calls = %d, kubeconfigs asked = %d", len(c), svc.asked)
	}
	if n := count(t, h, `SELECT count(*) FROM inventories`) + len(inventoryRefs(t, h)) + count(t, h, `SELECT count(*) FROM audit_log`) - before +
		count(t, h, `SELECT count(*) FROM sync_status`); n != 0 {
		t.Errorf("a test wrote %d rows", n)
	}
	// A new inventory has no name yet.
	delete(body, "name")
	h.wantCode(t, h.do("POST", inventories+":test", body), 200, `"gone":[]`)
	h.wantCode(t, h.do("POST", inventories+":test", map[string]any{"url": "file:///etc"}), 422, "https://")
	svc.mu.Lock()
	svc.code = 401
	svc.mu.Unlock()
	r = h.do("POST", inventories+":test", body)
	h.wantCode(t, r, 422, "401")
	if strings.Contains(r.Body.String(), "s3cret") {
		t.Errorf("the answer holds the token: %s", r.Body)
	}
}

// The stored token goes only to the URL it was stored for.
func TestInventoryTestUsesTheStoredToken(t *testing.T) {
	h := newHarness(t)
	svc, other := newInventoryService(t, "c1"), newInventoryService(t, "c1")
	h.wantCode(t, h.do("POST", inventories, newInventory(map[string]any{"url": svc.URL, "token": "s3cret-token"})), 201, "")
	for _, b := range []map[string]any{{"url": svc.URL}, {"url": svc.URL + "/"}, {"url": svc.URL, "token": ""}, {"url": svc.URL, "token": "new"}, {"url": other.URL}} {
		h.wantCode(t, h.do("POST", inventories+":test", newInventory(b)), 200, "")
	}
	if got, want := svc.calls(), []string{"Bearer s3cret-token", "Bearer s3cret-token", "", "Bearer new"}; !reflect.DeepEqual(got, want) {
		t.Errorf("the service got %q, want %q", got, want)
	}
	if got := other.calls(); !reflect.DeepEqual(got, []string{""}) {
		t.Error("the stored token went to another URL")
	}
}

func TestInventoryTestOneAtATime(t *testing.T) {
	h := newHarness(t)
	svc := newInventoryService(t, "c1")
	svc.hold = make(chan struct{})
	body := map[string]any{"url": svc.URL}
	raw, _ := json.Marshal(body)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		req := httptest.NewRequestWithContext(ctx, "POST", inventories+":test", strings.NewReader(string(raw)))
		req.Header.Set("Authorization", "Bearer admin-token")
		h.h.ServeHTTP(httptest.NewRecorder(), req)
	}()
	eventually(t, 5*time.Second, "the first test to run", func() bool { return len(svc.calls()) == 1 })
	h.wantCode(t, h.do("POST", inventories+":test", body), 429, "another test runs now")
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the test did not stop with its caller")
	}
	svc.mu.Lock()
	svc.hold = nil
	svc.mu.Unlock()
	h.wantCode(t, h.do("POST", inventories+":test", body), 200, "")
}

func TestInventoryClusters(t *testing.T) {
	h := newHarness(t)
	h.seedArgoCD("a1")
	svc := newInventoryService(t, "c1", "c2")
	h.wantCode(t, h.do("POST", inventories, newInventory(map[string]any{"url": svc.URL})), 201, "")
	h.wantCode(t, h.do("POST", "/v1/clusters", onboardBody("c2", "a1")), 201, "")
	r := h.do("GET", inventories+"/cmdb/clusters", nil)
	h.wantCode(t, r, 200, "")
	want := []any{
		map[string]any{"name": "c1", "labels": map[string]any{"env": "prod"}, "server": "https://c1.example.com:6443", "has_kubeconfig": true, "state": "", "error": ""},
		map[string]any{"name": "c2", "labels": map[string]any{"env": "prod"}, "server": "https://c2.example.com:6443", "has_kubeconfig": true, "state": "READY", "error": ""},
	}
	if got := r.json(t)["items"]; !reflect.DeepEqual(got, want) {
		t.Errorf("items = %v, want %v", got, want)
	}
	if svc.asked != 0 {
		t.Error("the list asked for a kubeconfig")
	}
	h.wantCode(t, h.do("GET", inventories+"/nope/clusters", nil), 404, "")
	h.wantCode(t, h.do("GET", inventories+"/a%00/clusters", nil), 404, "")
	svc.mu.Lock()
	svc.code = 503
	svc.mu.Unlock()
	h.wantCode(t, h.do("GET", inventories+"/cmdb/clusters", nil), 502, "503")
	// A token that cannot be read: the user must see why, and no ref.
	storetest.Exec(t, h.store, `UPDATE inventories SET token_ref = 'db://inventory/gone'`)
	r = h.do("GET", inventories+"/cmdb/clusters", nil)
	h.wantCode(t, r, 502, "cannot read the stored token")
	if strings.Contains(r.Body.String(), "db://") {
		t.Errorf("the answer shows the ref: %s", r.Body)
	}
}

func TestInventoryTokenStaysSecret(t *testing.T) {
	const secret = "s3cret-token"
	h := newHarness(t)
	svc := newInventoryService(t, "c1")
	svc.code = 403 // its body repeats the token
	src := newInventory(map[string]any{"url": svc.URL, "token": secret})
	var seen []string
	keep := func(r resp) resp { seen = append(seen, r.Body.String(), fmt.Sprint(r.Header())); return r }
	keep(h.do("POST", inventories+":test", src))
	keep(h.do("POST", inventories, src))
	if err := h.invSvc.Resync(t.Context(), "cmdb"); err == nil {
		t.Error("the re-read worked")
	} else {
		seen = append(seen, err.Error())
	}
	keep(h.do("GET", inventories+"/cmdb/clusters", nil))
	keep(h.do("PATCH", inventories+"/cmdb", map[string]any{"token": secret + "-2"}, "If-Match", `"1"`))
	keep(h.do("PATCH", inventories+"/cmdb", map[string]any{"token": secret + "\n"}, "If-Match", `"2"`))
	keep(h.do("PATCH", inventories+"/cmdb", map[string]any{"token": []string{secret}}, "If-Match", `"2"`))
	keep(h.do("GET", inventories, nil))
	keep(h.do("DELETE", inventories+"/cmdb", nil, "If-Match", `"2"`))
	for _, q := range []string{`SELECT coalesce(string_agg(a::text, ' '), '') FROM audit_log a`, `SELECT coalesce(string_agg(e::text, ' '), '') FROM events e`,
		`SELECT coalesce(string_agg(s::text, ' '), '') FROM sync_status s`} {
		var s string
		if err := h.store.Pool().QueryRow(t.Context(), q).Scan(&s); err != nil {
			t.Fatal(err)
		}
		seen = append(seen, s)
	}
	seen = append(seen, h.logs.String())
	if n := count(t, h, `SELECT count(*) FROM audit_log WHERE object_kind = 'inventory'`); n != 3 {
		t.Errorf("audit rows = %d, want 3 (create, update, delete), so this test proves nothing", n)
	}
	for i, s := range seen {
		if strings.Contains(s, "s3cret") {
			t.Errorf("text %d holds the token: %s", i, s)
		}
	}
}

// An inventory that is deleted and made again is another one: the ETag of the old one
// must not work, or a token that was typed for the old URL goes to the new one.
func TestInventoryMadeAgainHasAnotherETag(t *testing.T) {
	h := newHarness(t)
	h.wantCode(t, h.do("POST", inventories, newInventory(nil)), 201, "")
	path := inventories + "/cmdb"
	old := etag(h.do("GET", path, nil))
	h.wantCode(t, h.do("DELETE", path, nil, "If-Match", old), 204, "")
	h.wantCode(t, h.do("POST", inventories, newInventory(map[string]any{"url": "https://other.example.com"})), 201, "")
	h.wantCode(t, h.do("PATCH", path, map[string]any{"token": "for-one"}, "If-Match", old), 412, "")
	h.wantCode(t, h.do("DELETE", path, nil, "If-Match", old), 412, "")
}

// A write that is saved answers 200, also when the last result cannot be read.
func TestInventorySavedWithNoStatus(t *testing.T) {
	h := newHarness(t)
	h.wantCode(t, h.do("POST", inventories, newInventory(nil)), 201, "")
	storetest.Exec(t, h.store, `ALTER TABLE sync_status RENAME TO away`)
	h.wantCode(t, h.do("PATCH", inventories+"/cmdb", map[string]any{"interval_seconds": 60}, "If-Match", `"1"`), 200, `"interval_seconds":60`)
	h.wantCode(t, h.do("GET", inventories+"/cmdb", nil), 500, "")
}
