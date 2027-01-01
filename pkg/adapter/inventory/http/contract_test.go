package http_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/adaptercontract"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/adaptercontract/contracttest"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
	invhttp "github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/inventory/http"
)

func inventory(t *testing.T, s *contracttest.Server, token string) *invhttp.Inventory {
	t.Helper()
	inv, err := invhttp.New(invhttp.Options{Name: "inv", URL: s.Start(t), Token: token})
	if err != nil {
		t.Fatal(err)
	}
	return inv
}

// What the adapter sends is what api/adapters/inventory.yaml says.
func TestContractRequests(t *testing.T) {
	for _, token := range []string{"", "tok-1"} {
		one := &contracttest.Server{Status: 200, Body: contracttest.Examples(t, "inventory", "GET", "/clusters/{name}")[0]}
		for _, name := range []string{"c1", "a/b c"} {
			if _, err := inventory(t, one, token).Get(t.Context(), name); err != nil {
				t.Fatal(err)
			}
		}
		list := &contracttest.Server{Status: 200, Body: contracttest.Examples(t, "inventory", "GET", "/clusters")[0]}
		if _, err := inventory(t, list, token).List(t.Context()); err != nil {
			t.Fatal(err)
		}
		reqs := append(one.Reqs, list.Reqs...)
		if len(reqs) != 3 {
			t.Fatalf("%d requests, want 3", len(reqs))
		}
		want := ""
		if token != "" {
			want = "Bearer " + token
		}
		for _, r := range reqs {
			if err := adaptercontract.ValidateRequest("inventory", r, nil); err != nil {
				t.Errorf("%s %s is not in the contract: %s", r.Method, r.URL.EscapedPath(), adaptercontract.Clean(err))
			}
			if got := r.Header.Get("Authorization"); got != want {
				t.Errorf("%s %s: Authorization = %q, want %q", r.Method, r.URL.EscapedPath(), got, want)
			}
		}
	}
}

// The adapter accepts every answer that the contract shows.
func TestContractExamples(t *testing.T) {
	for _, body := range contracttest.Examples(t, "inventory", "GET", "/clusters") {
		var want struct{ Clusters []wireCluster }
		decodeExample(t, body, &want)
		got, err := inventory(t, &contracttest.Server{Status: 200, Body: body}, "").List(t.Context())
		if err != nil || len(got) != len(want.Clusters) {
			t.Fatalf("List = %d clusters, want %d; err %v", len(got), len(want.Clusters), err)
		}
		for i := range got {
			sameCluster(t, got[i], want.Clusters[i])
		}
	}
	for _, body := range contracttest.Examples(t, "inventory", "GET", "/clusters/{name}") {
		var want wireCluster
		decodeExample(t, body, &want)
		got, err := inventory(t, &contracttest.Server{Status: 200, Body: body}, "").Get(t.Context(), want.Name)
		if err != nil {
			t.Fatalf("Get of the example %q: %v", want.Name, err)
		}
		sameCluster(t, got, want)
	}

	for _, body := range contracttest.Examples(t, "inventory", "GET", "/clusters/{name}/kubeconfig") {
		kc, err := inventory(t, &contracttest.Server{Status: 200, Body: body}, "").Kubeconfig(t.Context(), "c1")
		if err != nil || len(kc) == 0 {
			t.Errorf("Kubeconfig of the example: %d bytes, %v", len(kc), err)
		}
	}

	if ex, err := adaptercontract.Examples("inventory", "GET", "/clusters/{name}", 404); err != nil || len(ex) != 0 {
		t.Errorf("the contract must have a 404 with no body: %d examples, %v", len(ex), err)
	}
	if _, err := inventory(t, &contracttest.Server{Status: 404}, "").Get(t.Context(), "c1"); !errors.Is(err, adapter.ErrNotFound) {
		t.Errorf("Get of a 404: err = %v, want ErrNotFound", err)
	}
}

// The contract and the adapter agree on null: an optional field can be null,
// and it is the same as a field that is not there.
func TestContractNullFields(t *testing.T) {
	const cluster = `{"name":"c1","labels":null,"has_kubeconfig":null,"endpoint":{"server":"https://10.0.0.10:6443","ca_data":null,"server_name":null,"proxy_url":null}}`
	const nullLabel = `{"name":"c1","labels":{"team":null},"endpoint":{"server":"https://10.0.0.10:6443"}}`
	header := http.Header{"Content-Type": {"application/json"}}
	for _, body := range []string{cluster, nullLabel} {
		list := `{"clusters":[` + body + `]}`
		for path, b := range map[string]string{"/clusters/c1": body, "/clusters": list} {
			if err := adaptercontract.ValidateResponse("inventory", httptest.NewRequest("GET", path, nil), 200, header, []byte(b)); err != nil {
				t.Errorf("GET %s: the contract refuses null: %s", path, adaptercontract.Clean(err))
			}
		}
		got, err := inventory(t, &contracttest.Server{Status: 200, Body: []byte(body)}, "").Get(t.Context(), "c1")
		if err != nil {
			t.Fatal(err)
		}
		if got.HasKubeconfig || got.Labels["team"] != "" || got.Endpoint != (adapter.Endpoint{Server: "https://10.0.0.10:6443"}) {
			t.Errorf("a null field is not empty: %+v", got)
		}
		if l, err := inventory(t, &contracttest.Server{Status: 200, Body: []byte(list)}, "").List(t.Context()); err != nil || len(l) != 1 {
			t.Errorf("List = %d clusters, %v", len(l), err)
		}
	}
}

// decodeExample refuses a field that the adapter does not read: the contract
// must not show one.
func decodeExample(t *testing.T, body []byte, v any) {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		t.Fatal(err)
	}
}

func sameCluster(t *testing.T, got adapter.InventoryCluster, want wireCluster) {
	t.Helper()
	g, _ := json.Marshal(wire(got))
	w, _ := json.Marshal(want)
	if string(g) != string(w) {
		t.Errorf("the adapter does not read the example %q as the contract shows it", want.Name)
	}
	if got.Name == "" || got.Endpoint.Server == "" {
		t.Errorf("the example %q has no name or no endpoint.server", want.Name)
	}
}
