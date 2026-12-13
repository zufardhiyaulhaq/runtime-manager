package api_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
)

func (h *harness) exec(sql string, args ...any) {
	h.t.Helper()
	if _, err := h.store.Pool().Exec(context.Background(), sql, args...); err != nil {
		h.t.Fatal(err)
	}
}

func (h *harness) setStatus(name, state, health string) {
	h.t.Helper()
	if err := h.store.SetInstanceStatus(context.Background(), "c1", name, store.InstanceStatus{State: state, Health: health, ObservedGeneration: 1}); err != nil {
		h.t.Fatal(err)
	}
}

func TestCapabilitiesHealthyOnly(t *testing.T) {
	h := newHarness(t)
	h.ready()
	h.exec(`UPDATE addons SET category = 'ingress' WHERE name = 'a'`)
	h.exec(`UPDATE addons SET category = 'other' WHERE name = 'free'`)
	for _, n := range []string{"a", "a2", "free"} {
		addon := n
		if n == "a2" {
			addon = "a"
		}
		if r := put(h, n, map[string]any{"addon": addon}); r.Code != 201 {
			t.Fatalf("put %s: %d %s", n, r.Code, r.Body)
		}
	}
	if r := put(h, "b", map[string]any{"addon": "b"}); r.Code != 201 {
		t.Fatalf("put b: %d %s", r.Code, r.Body)
	}
	h.setStatus("a", store.StateReady, "Healthy")
	h.setStatus("a2", store.StateReady, "Healthy")
	h.setStatus("free", store.StateReady, "Degraded")
	h.setStatus("b", store.StateReady, "Healthy")
	h.exec(`UPDATE instances SET desired = false WHERE instance IN ('a2', 'b')`)

	r := h.as("viewer-token", "GET", "/v1/clusters/c1/capabilities", nil)
	if r.Code != 200 {
		t.Fatalf("capabilities: %d %s", r.Code, r.Body)
	}
	body := r.json(t)
	cats := body["categories"].(map[string]any)
	if body["cluster"] != "c1" || len(cats) != 1 {
		t.Fatalf("body = %v", body)
	}
	list := cats["ingress"].([]any)
	if len(list) != 1 {
		t.Fatalf("ingress = %v", list)
	}
	e := list[0].(map[string]any)
	if e["instance"] != "a" || e["addon"] != "a" || e["version"] != "1.0.0" {
		t.Errorf("entry = %v", e)
	}
	if r := h.do("GET", "/v1/clusters/nope/capabilities", nil); r.Code != 404 {
		t.Errorf("unknown cluster: %d", r.Code)
	}
}

func TestCapabilitiesEmpty(t *testing.T) {
	h := newHarness(t)
	h.ready()
	r := h.do("GET", "/v1/clusters/c1/capabilities", nil)
	if r.Code != 200 || r.Body.String() != "{\"cluster\":\"c1\",\"categories\":{}}\n" {
		t.Fatalf("capabilities: %d %q", r.Code, r.Body.String())
	}
}

// selectorCatalog seeds addons with install selectors. Each spec is
// name, selector, depends_on, k8s_min.
func (h *harness) selectorCatalog(specs ...[4]string) {
	h.t.Helper()
	for _, s := range specs {
		add := map[string]any{"name": s[0], "target_namespace": s[0], "install_selector": s[1]}
		if s[2] != "" {
			add["depends_on"] = []string{s[2]}
		}
		ver := map[string]any{"version": "1.0.0", "status": "default",
			"artifact": map[string]any{"repo_url": "https://charts.example.com", "chart": s[0], "target_revision": "1.0.0"}}
		if s[3] != "" {
			ver["k8s_min"] = s[3]
		}
		if r := h.do("POST", "/v1/addons", add); r.Code != 201 {
			h.t.Fatalf("addon %s: %d %s", s[0], r.Code, r.Body)
		}
		if r := h.do("POST", "/v1/addons/"+s[0]+"/versions", ver); r.Code != 201 {
			h.t.Fatalf("version %s: %d %s", s[0], r.Code, r.Body)
		}
	}
}

// onboardWithin onboards c1 and fails when the call takes longer than the
// deadline, so a lock held across the auto installs fails the test and does
// not hang it.
func (h *harness) onboardWithin(d time.Duration) resp {
	h.t.Helper()
	ch := make(chan resp, 1)
	go func() { ch <- h.do("POST", "/v1/clusters", onboardBody("c1", "a1")) }()
	select {
	case r := <-ch:
		return r
	case <-time.After(d):
		h.t.Fatal("onboarding did not return: it holds the cluster row while it installs")
		return resp{}
	}
}

func autoInstalls(t *testing.T, r resp) []map[string]any {
	t.Helper()
	raw, ok := r.json(t)["auto_installs"].([]any)
	if !ok {
		t.Fatalf("auto_installs missing: %s", r.Body)
	}
	var out []map[string]any
	for _, e := range raw {
		out = append(out, e.(map[string]any))
	}
	return out
}

func TestInstallSelectorOnOnboard(t *testing.T) {
	h := newHarness(t)
	h.seedArgoCD("a1")
	h.selectorCatalog([4]string{"a", "env=prod", "", ""}, [4]string{"b", "env=dev", "", ""}, [4]string{"c", "", "", ""})
	r := h.onboardWithin(10 * time.Second)
	if r.Code != 201 {
		t.Fatalf("onboard: %d %s", r.Code, r.Body)
	}
	ai := autoInstalls(t, r)
	if len(ai) != 1 || ai[0]["addon"] != "a" || ai[0]["operation_id"] == nil || ai[0]["error"] != nil {
		t.Fatalf("auto_installs = %v", ai)
	}
	if h.instance("a").Addon != "a" {
		t.Error("instance a missing")
	}
	list := h.do("GET", "/v1/clusters/c1/instances", nil).json(t)["items"].([]any)
	if len(list) != 1 {
		t.Errorf("instances = %v", list)
	}
}

func TestInstallSelectorDependsOrder(t *testing.T) {
	h := newHarness(t)
	h.seedArgoCD("a1")
	// "a" sorts first, but depends on "z"; "m" depends on "a".
	h.selectorCatalog([4]string{"z", "env=prod", "", ""}, [4]string{"a", "env=prod", "z", ""}, [4]string{"m", "env=prod", "a", ""})
	r := h.onboardWithin(10 * time.Second)
	if r.Code != 201 {
		t.Fatalf("onboard: %d %s", r.Code, r.Body)
	}
	ai := autoInstalls(t, r)
	if len(ai) != 3 {
		t.Fatalf("auto_installs = %v", ai)
	}
	for i, want := range []string{"z", "a", "m"} {
		if ai[i]["addon"] != want || ai[i]["error"] != nil || ai[i]["operation_id"] == nil {
			t.Errorf("auto_installs[%d] = %v, want %s installed", i, ai[i], want)
		}
	}
}

func TestInstallSelectorCycleListed(t *testing.T) {
	h := newHarness(t)
	h.seedArgoCD("a1")
	h.selectorCatalog([4]string{"a", "env=prod", "", ""}, [4]string{"b", "env=prod", "a", ""}, [4]string{"c", "env=prod", "", ""})
	h.exec(`UPDATE addons SET depends_on = '{b}' WHERE name = 'a'`)
	r := h.onboardWithin(10 * time.Second)
	if r.Code != 201 || r.json(t)["state"] != "READY" {
		t.Fatalf("onboard: %d %s", r.Code, r.Body)
	}
	got := map[string]map[string]any{}
	for _, e := range autoInstalls(t, r) {
		got[e["addon"].(string)] = e
	}
	if got["a"]["error"] == nil || got["b"]["error"] == nil || got["c"]["operation_id"] == nil || got["c"]["error"] != nil {
		t.Fatalf("auto_installs = %v", got)
	}
}

func TestInstallSelectorSkipsExistingName(t *testing.T) {
	h := newHarness(t)
	h.seedArgoCD("a1")
	h.selectorCatalog([4]string{"a", "env=prod", "", ""}, [4]string{"namespaces", "env=prod", "", ""})
	// An earlier cluster row of the same name with an instance "a" is a
	// re-onboarding after offboarding: the instance rows stay.
	if r := h.do("POST", "/v1/clusters", onboardBody("c1", "a1")); r.Code != 201 {
		t.Fatalf("onboard: %d %s", r.Code, r.Body)
	}
	h.exec(`UPDATE clusters SET state = 'OFFBOARDED' WHERE name = 'c1'`)
	if err := h.argoClient().DeleteClusterByServer(t.Context(), argoServer); err != nil { // as the offboard does
		t.Fatal(err)
	}
	r := h.do("POST", "/v1/clusters", onboardBody("c1", "a1"))
	if r.Code != 201 {
		t.Fatalf("second onboard: %d %s", r.Code, r.Body)
	}
	if ai := autoInstalls(t, r); len(ai) != 0 {
		t.Errorf("auto_installs = %v, want none: a exists, namespaces is reserved", ai)
	}
}

func TestInstallSelectorOnlyOnce(t *testing.T) {
	h := newHarness(t)
	h.seedArgoCD("a1")
	h.selectorCatalog([4]string{"a", "env=prod", "", ""})
	if r := h.do("POST", "/v1/clusters", onboardBody("c1", "a1")); r.Code != 201 {
		t.Fatalf("onboard: %d %s", r.Code, r.Body)
	}
	h.exec(`DELETE FROM instances WHERE cluster = 'c1'`)
	r := h.do("POST", "/v1/clusters", onboardBody("c1", "a1"))
	if r.Code != 200 {
		t.Fatalf("second onboard: %d %s", r.Code, r.Body)
	}
	if ai := autoInstalls(t, r); len(ai) != 0 {
		t.Errorf("auto_installs = %v, want []", ai)
	}
	if n := len(h.do("GET", "/v1/clusters/c1/instances", nil).json(t)["items"].([]any)); n != 0 {
		t.Errorf("instances = %d, want 0", n)
	}
}

func TestInstallSelectorFailureListed(t *testing.T) {
	h := newHarness(t)
	h.seedArgoCD("a1")
	h.selectorCatalog([4]string{"a", "env=prod", "", "1.30"}, [4]string{"c", "env=prod", "", ""})
	r := h.onboardWithin(10 * time.Second)
	if r.Code != 201 || r.json(t)["state"] != "READY" {
		t.Fatalf("onboard: %d %s", r.Code, r.Body)
	}
	got := map[string]map[string]any{}
	for _, e := range autoInstalls(t, r) {
		got[e["addon"].(string)] = e
	}
	if got["a"]["error"] == nil || got["a"]["operation_id"] != nil || got["c"]["operation_id"] == nil {
		t.Fatalf("auto_installs = %v", got)
	}
}

func TestInstallSelectorConcurrentOnboardOnce(t *testing.T) {
	h := newHarness(t)
	h.seedArgoCD("a1")
	h.selectorCatalog([4]string{"a", "env=prod", "", ""})
	// The first call holds the cluster lock between step 0 and READY. A
	// second call in that window gets 409; a call after it finds the cluster
	// READY and installs nothing.
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	*h.beforeLogin = func() {
		first := false
		once.Do(func() { first = true })
		if first {
			close(entered)
			<-release
		}
	}
	out := make(chan resp, 1)
	go func() { out <- h.do("POST", "/v1/clusters", onboardBody("c1", "a1")) }()
	<-entered
	if r := h.do("POST", "/v1/clusters", onboardBody("c1", "a1")); r.Code != 409 {
		t.Errorf("second call while the first runs: %d %s, want 409", r.Code, r.Body)
	}
	close(release)
	var installed, empty int
	count := func(r resp) {
		if r.Code != 200 && r.Code != 201 {
			t.Fatalf("onboard: %d %s", r.Code, r.Body)
		}
		ai := autoInstalls(t, r)
		switch {
		case len(ai) == 1 && ai[0]["operation_id"] != nil && ai[0]["error"] == nil:
			installed++
		case len(ai) == 0:
			empty++
		default:
			t.Errorf("auto_installs = %v", ai)
		}
	}
	select {
	case r := <-out:
		count(r)
	case <-time.After(15 * time.Second):
		t.Fatal("onboarding did not return")
	}
	count(h.do("POST", "/v1/clusters", onboardBody("c1", "a1")))
	if installed != 1 || empty != 1 {
		t.Errorf("installed %d empty %d, want 1 and 1", installed, empty)
	}
	var instN, opN int
	_ = h.store.Pool().QueryRow(context.Background(), `SELECT count(*) FROM instances`).Scan(&instN)
	_ = h.store.Pool().QueryRow(context.Background(), `SELECT count(*) FROM operations WHERE kind = 'install'`).Scan(&opN)
	if instN != 1 || opN != 1 {
		t.Errorf("instances %d install operations %d, want 1 and 1", instN, opN)
	}
}
