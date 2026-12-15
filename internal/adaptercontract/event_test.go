package adaptercontract_test

import (
	"encoding/json"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/adaptercontract"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/adaptercontract/contracttest"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
)

// docEventTypes reads the first column of the table "Event types" of the docs.
// A name that starts with a dot has the family of the name before it.
func docEventTypes(t *testing.T) []string {
	t.Helper()
	b, err := os.ReadFile("../../docs/concepts/events.md")
	if err != nil {
		t.Fatal(err)
	}
	_, table, ok := strings.Cut(string(b), "## Event types\n")
	if !ok {
		t.Fatal("docs/concepts/events.md has no section Event types")
	}
	table, _, _ = strings.Cut(table, "\n## ")
	name := regexp.MustCompile("`([a-z_.]+)`")
	var out []string
	for _, line := range strings.Split(table, "\n") {
		if !strings.HasPrefix(line, "| `") {
			continue
		}
		family := ""
		for _, m := range name.FindAllStringSubmatch(strings.Split(line, "|")[1], -1) {
			typ := m[1]
			if strings.HasPrefix(typ, ".") {
				typ = family + typ
			}
			family, _, _ = strings.Cut(typ, ".")
			out = append(out, typ)
		}
	}
	return out
}

func TestEventTypesMatchDocs(t *testing.T) {
	got, err := adaptercontract.EventTypes()
	if err != nil {
		t.Fatal(err)
	}
	want := docEventTypes(t)
	if len(want) != 18 {
		t.Errorf("the docs name %d types, want 17 and adapter.check: %v", len(want), want)
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("types of the contract = %v\ntypes of the docs = %v", got, want)
	}
}

// Each type has a schema for its data, and each schema has a type.
func TestEventDataSchemas(t *testing.T) {
	doc, err := adaptercontract.Load("events")
	if err != nil {
		t.Fatal(err)
	}
	types, err := adaptercontract.EventTypes()
	if err != nil {
		t.Fatal(err)
	}
	unused := map[string]bool{}
	for name := range doc.Components.Schemas {
		unused[name] = strings.HasPrefix(name, "EventData")
	}
	for _, typ := range types {
		schema, err := adaptercontract.EventDataSchema(typ)
		if err != nil {
			t.Errorf("%s: %v", typ, err)
			continue
		}
		for name, ref := range doc.Components.Schemas {
			if ref.Value == schema {
				unused[name] = false
			}
		}
	}
	for name, is := range unused {
		if is {
			t.Errorf("no event type uses the schema %s", name)
		}
	}
	if _, err := adaptercontract.EventDataSchema("cluster.nope"); err == nil {
		t.Error("an unknown type has a schema")
	}
}

// The examples of the body are checked against the schema of their data too.
func TestEventExamples(t *testing.T) {
	doc, err := adaptercontract.Load("events")
	if err != nil {
		t.Fatal(err)
	}
	for name, ex := range doc.Paths.Value("/").Post.RequestBody.Value.Content["application/json"].Examples {
		b, err := json.Marshal(ex.Value.Value)
		if err != nil {
			t.Fatal(err)
		}
		var e adapter.Event
		if err := json.Unmarshal(b, &e); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		contracttest.CheckEvent(t, e)
	}
}

func TestValidateEvent(t *testing.T) {
	for _, c := range []struct{ name, typ, data, want string }{
		{"good", "breaker.reset", `{"argocd_instance":"a1","message":"","path":"/v1/argocd-instances/a1"}`, ""},
		{"a field of a later version", "breaker.reset", `{"argocd_instance":"a1","message":"","path":"/v1/argocd-instances/a1","s3cr3t":1}`, ""},
		{"unknown type", "breaker.s3cr3t", `{}`, "event type: not in the contract"},
		{"wrong type of a field", "adapter.check", `{"message":["s3cr3t"]}`, "/data/message: type"},
		{"missing field", "breaker.reset", `{"argocd_instance":"s3cr3t","message":""}`, "/data/path: required"},
		{"2 problems", "breaker.reset", `{"argocd_instance":"s3cr3t","message":5}`, "/data/message: type\n/data/path: required"},
		{"the schema of another family", "orphan.found", `{"argocd_instance":"a1","message":"","path":"/v1/argocd-instances/a1"}`,
			"/data/cluster: required\n/data/name: required\n/data/project: required"},
		{"data is not an object", "adapter.check", `["s3cr3t"]`, "/data: type"},
		// The webhook sends {} for an event with no data.
		{"no data", "adapter.check", ``, "/data/message: required"},
		{"catalog.synced", "catalog.synced", `{"revision":"r1","addons":["web"]}`, ""},
		{"catalog.sync_failed", "catalog.sync_failed", `{"source":"main","error":"","addons_with_errors":["web"]}`, ""},
		{"catalog, no data", "catalog.synced", ``,
			"/data/addons: required\n/data/addons_with_errors: required\n/data/error: required\n/data/revision: required\n/data/source: required"},
	} {
		t.Run(c.name, func(t *testing.T) {
			err := adaptercontract.ValidateEvent(adapter.Event{ID: "1", Type: c.typ, Time: time.Unix(1700000000, 0),
				Subject: adapter.EventSubject{Kind: "k", Key: "s3cr3t"}, Data: json.RawMessage(c.data)})
			if (err == nil) != (c.want == "") {
				t.Errorf("accepted = %v, want lines %q", err == nil, c.want)
			}
			if got := adaptercontract.Clean(err); got != c.want {
				t.Errorf("Clean = %q, want %q", got, c.want)
			}
		})
	}
}

// An event call is signed. It has no token.
func TestEventsHaveNoToken(t *testing.T) {
	doc, err := adaptercontract.Load("events")
	if err != nil {
		t.Fatal(err)
	}
	if len(doc.Security) != 0 || (doc.Components != nil && len(doc.Components.SecuritySchemes) != 0) {
		t.Errorf("events: security = %v, want none", doc.Security)
	}
}
