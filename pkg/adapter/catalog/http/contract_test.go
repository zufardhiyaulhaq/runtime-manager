package http_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/adaptercontract"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/adaptercontract/contracttest"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/catalog"
	cathttp "github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/catalog/http"
)

// What the source sends is what api/adapters/catalog.yaml says.
func TestContractRequests(t *testing.T) {
	for token, want := range map[string]string{"": "", "tok-1": "Bearer tok-1"} {
		srv := &contracttest.Server{Status: 200, Body: []byte(example)}
		s, err := cathttp.New(cathttp.Options{Name: "platform", URL: srv.Start(t), Token: token})
		if err != nil {
			t.Fatal(err)
		}
		for _, since := range []string{"", "r41", "a&b c/d"} {
			if _, _, err := s.Fetch(t.Context(), since); err != nil {
				t.Fatal(err)
			}
		}
		if len(srv.Reqs) != 3 {
			t.Fatalf("%d requests, want 3", len(srv.Reqs))
		}
		for i, r := range srv.Reqs {
			if err := adaptercontract.ValidateRequest("catalog", r, srv.Bodies[i]); err != nil {
				t.Errorf("%s %s is not in the contract: %s", r.Method, r.URL, adaptercontract.Clean(err))
			}
			if got := r.Header.Get("Authorization"); got != want {
				t.Errorf("Authorization = %q, want %q", got, want)
			}
		}
	}
}

// The source and the core accept every answer that the contract shows.
func TestContractExamples(t *testing.T) {
	var full, unchanged int
	for _, body := range contracttest.Examples(t, "catalog", "GET", "/catalog") {
		var ex struct {
			Revision string
			Addons   []struct {
				Name               string
				Versions, Overlays []json.RawMessage
			}
		}
		if err := json.Unmarshal(body, &ex); err != nil {
			t.Fatal(err)
		}
		if ex.Addons == nil { // the answer to a call with this revision
			unchanged++
			if _, changed, err := cathttp.ToSnapshot(body, ex.Revision); err != nil || changed {
				t.Errorf("%s: changed = %v, err = %v, want unchanged", body, changed, err)
			}
			continue
		}
		full++
		snap, changed, err := cathttp.ToSnapshot(body, "")
		if err != nil || !changed {
			t.Errorf("%s: changed = %v, err = %v", body, changed, err)
			continue
		}
		parsed, errs := catalog.Parse(snap)
		if len(errs) != 0 || len(parsed) != len(ex.Addons) {
			t.Errorf("the core reads %d addons of %d, errors %v", len(parsed), len(ex.Addons), errs)
		}
		for _, a := range ex.Addons {
			if p := parsed[a.Name]; len(p.Versions) != len(a.Versions) || len(p.Overlays) != len(a.Overlays) {
				t.Errorf("addon %q: the core reads %d versions and %d overlays, want %d and %d", a.Name, len(p.Versions), len(p.Overlays), len(a.Versions), len(a.Overlays))
			}
		}
	}
	if full == 0 || unchanged == 0 {
		t.Errorf("%d full and %d unchanged examples, want both", full, unchanged)
	}
}

// The contract says yes and no to null and to an empty value where the source
// and the core do.
func TestContractEmptyFields(t *testing.T) {
	const version = `{"name":"a","target_namespace":"x","versions":[{"version":"1","artifact":{"repo_url":"u","chart":"c","target_revision":"1"},%}]}`
	const overlay = `{"name":"a","target_namespace":"x","overlays":[{"name":"o",%}]}`
	const addon = `{"name":"a","target_namespace":"x",%}`
	for _, c := range []struct {
		in, fields string
		ok         bool
	}{
		{addon, `"category":null,"type":null,"depends_on":null,"install_selector":null,"uninstall_policy":null`, true},
		{addon, `"category":"","type":"","depends_on":[],"install_selector":"","uninstall_policy":"","versions":[],"overlays":[]`, true},
		{version, `"default_values":null,"k8s_min":null,"k8s_max":null,"argocd":null,"requires_secrets":null,"status":null`, true},
		{version, `"default_values":{},"values_schema":{},"k8s_min":"","k8s_max":"","argocd":{},"requires_secrets":[],"status":""`, true},
		{version, `"argocd":{"sync_options":null,"ignore_differences":null,"sync_wave":null},"requires_secrets":[{"name":"s","namespace":"x","keys":null}]`, true},
		{overlay, `"selector":null,"priority":null,"values":null`, true},
		{overlay, `"selector":"","priority":0,"values":{}`, true},

		{addon, `"versions":null`, false},
		{addon, `"overlays":null`, false},
		{version, `"values_schema":null`, false},
		{version, `"status":"missing"`, false},
		{`{"name":"a","target_namespace":"x","versions":[{"version":"1",%}]}`, `"artifact":null`, false},
		{`{"name":"a",%}`, `"target_namespace":null`, false},
		{`{"target_namespace":"x",%}`, `"name":null`, false},
		{addon, `"source":null`, false},
		{addon, `"allow_freeform_values":false`, false},
		{`{"name":"a","target_namespace":"x","overlays":[{%}]}`, `"name":null`, false},
		{overlay, `"created_at":null`, false},
	} {
		body := answer(strings.Replace(c.in, "%", c.fields, 1))
		err := adaptercontract.ValidateResponse("catalog", httptest.NewRequest("GET", "/catalog", nil), 200,
			http.Header{"Content-Type": {"application/json"}}, body)
		if (err == nil) != c.ok {
			t.Errorf("%s: the contract accepts = %v, want %v: %s", c.fields, err == nil, c.ok, adaptercontract.Clean(err))
		}
		snap, _, err := cathttp.ToSnapshot(body, "")
		if err == nil {
			if _, errs := catalog.Parse(snap); len(errs) != 0 {
				err = errs["a"]
			}
		}
		if (err == nil) != c.ok {
			t.Errorf("%s: the source and the core accept = %v, want %v: %v", c.fields, err == nil, c.ok, err)
		}
	}
}
