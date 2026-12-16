package http_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/catalog"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
	cathttp "github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/catalog/http"
)

var _ adapter.CatalogSource = (*cathttp.Source)(nil)

const example = `{"revision": "r42",
 "addons": [
   {"name": "ingress", "category": "networking", "target_namespace": "ingress",
    "versions": [{"version": "4.11.0", "status": "default",
                  "artifact": {"repo_url": "https://charts.example.com", "chart": "ingress", "target_revision": "4.11.0"},
                  "default_values": {"replicas": 2}}],
    "overlays": [{"name": "prod", "selector": "env=prod", "priority": 10, "values": {"replicas": 3}}]}]}`

// answer is an answer with revision r1 and one addon for each body. An addon
// with no versions or overlays gets an empty list.
func answer(addons ...string) []byte {
	for i, a := range addons {
		for _, list := range []string{`"overlays":`, `"versions":`} {
			if rest, ok := strings.CutPrefix(a, "{"); ok && !strings.Contains(a, list) {
				a = "{" + list + "[]," + rest
			}
		}
		addons[i] = a
	}
	return []byte(`{"revision":"r1","addons":[` + strings.Join(addons, ",") + `]}`)
}

// files gives the files of an answer that must be good, by path.
func files(t *testing.T, body []byte) map[string]string {
	t.Helper()
	snap, changed, err := cathttp.ToSnapshot(body, "")
	if err != nil || !changed {
		t.Fatalf("ToSnapshot: changed = %v, err = %v", changed, err)
	}
	out := map[string]string{}
	for _, f := range snap.Files {
		if _, twice := out[f.Path]; twice {
			t.Errorf("the file %q is there twice", f.Path)
		}
		out[f.Path] = string(f.Data)
	}
	return out
}

// sameJSON checks that got is JSON with the same content as want.
func sameJSON(t *testing.T, what, got, want string) {
	t.Helper()
	decode := func(s string) (v any) {
		dec := json.NewDecoder(strings.NewReader(s))
		dec.UseNumber()
		if err := dec.Decode(&v); err != nil {
			t.Fatalf("%s: %q is not JSON: %v", what, s, err)
		}
		return v
	}
	if !reflect.DeepEqual(decode(got), decode(want)) {
		t.Errorf("%s = %s, want %s", what, got, want)
	}
}

func TestToSnapshotFiles(t *testing.T) {
	body := strings.Replace(example, `"status": "default"`, `"status": "default", "foo": 1`, 1)
	snap, changed, err := cathttp.ToSnapshot([]byte(body), "r41")
	if err != nil || !changed || snap.Revision != "r42" {
		t.Fatalf("revision = %q, changed = %v, err = %v", snap.Revision, changed, err)
	}
	want := map[string]string{
		"addons/ingress/addon.yaml": `{"name":"ingress","category":"networking","target_namespace":"ingress"}`,
		"addons/ingress/versions/4.11.0.yaml": `{"version":"4.11.0","status":"default","foo":1,
			"artifact":{"repo_url":"https://charts.example.com","chart":"ingress","target_revision":"4.11.0"},
			"default_values":{"replicas":2}}`,
		"addons/ingress/overlays/prod.yaml": `{"name":"prod","selector":"env=prod","priority":10,"values":{"replicas":3}}`,
	}
	got := files(t, []byte(body))
	if len(got) != len(want) {
		t.Errorf("%d files, want %d: %v", len(got), len(want), got)
	}
	for path, w := range want {
		sameJSON(t, path, got[path], w)
	}
}

func TestToSnapshotParses(t *testing.T) {
	snap, _, err := cathttp.ToSnapshot([]byte(example), "")
	if err != nil {
		t.Fatal(err)
	}
	parsed, errs := catalog.Parse(snap)
	if len(errs) != 0 {
		t.Fatalf("errors: %v", errs)
	}
	a := parsed["ingress"]
	if a.Addon.TargetNamespace != "ingress" || len(a.Versions) != 1 || a.Versions[0].Version != "4.11.0" || len(a.Overlays) != 1 || a.Overlays[0].Priority != 10 {
		t.Errorf("parsed = %+v", a)
	}
}

// What breaks only one addon is left to the core.
func TestToSnapshotUnknownFieldBreaksOnlyThatAddon(t *testing.T) {
	for name, bad := range map[string]string{
		"addon field":         `{"name":"bad","target_namespace":"x","foo":1}`,
		"read-only field":     `{"name":"bad","target_namespace":"x","source":"api"}`,
		"field in other case": `{"name":"bad","target_namespace":"x","Versions":[]}`,
		"version field":       `{"name":"bad","target_namespace":"x","versions":[{"version":"1","artifact":{"repo_url":"u","chart":"c","target_revision":"1"},"foo":1}]}`,
		"artifact field":      `{"name":"bad","target_namespace":"x","versions":[{"version":"1","artifact":{"repo_url":"u","chart":"c","target_revision":"1","foo":1}}]}`,
		"argocd field":        `{"name":"bad","target_namespace":"x","versions":[{"version":"1","artifact":{"repo_url":"u","chart":"c","target_revision":"1"},"argocd":{"foo":1}}]}`,
		"secret field":        `{"name":"bad","target_namespace":"x","versions":[{"version":"1","artifact":{"repo_url":"u","chart":"c","target_revision":"1"},"requires_secrets":[{"name":"s","namespace":"x","foo":1}]}]}`,
		"overlay field":       `{"name":"bad","target_namespace":"x","overlays":[{"name":"o","foo":null}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			onlyBroken(t, answer(`{"name":"good","target_namespace":"x"}`, bad), "bad", "unknown field")
		})
	}
	t.Run("addon name", func(t *testing.T) {
		onlyBroken(t, answer(`{"name":"good","target_namespace":"x"}`, `{"name":"Bad_Name","target_namespace":"x"}`), "Bad_Name", "DNS label")
	})
}

// The core reads a field name in any case. The name that the source checked
// must win, or the file does not match its path.
func TestToSnapshotNameInOtherCase(t *testing.T) {
	snap, _, err := cathttp.ToSnapshot(answer(`{"name":"a","Name":"b","target_namespace":"x","overlays":[{"NAME":"p","name":"o","nAme":"q"}]}`), "")
	if err != nil {
		t.Fatal(err)
	}
	parsed, errs := catalog.Parse(snap)
	if len(errs) != 0 || len(parsed["a"].Overlays) != 1 || parsed["a"].Overlays[0].Name != "o" {
		t.Errorf("parsed = %+v, errors = %v", parsed, errs)
	}
}

// onlyBroken checks that the core refuses the addon bad, with text in the
// error, and takes the addon good.
func onlyBroken(t *testing.T, body []byte, bad, text string) {
	t.Helper()
	snap, _, err := cathttp.ToSnapshot(body, "")
	if err != nil {
		t.Fatal(err)
	}
	parsed, errs := catalog.Parse(snap)
	if _, ok := parsed["good"]; !ok || len(parsed) != 1 || len(errs) != 1 || errs[bad] == nil || !strings.Contains(errs[bad].Error(), text) {
		t.Errorf("parsed = %v, errors = %v; want only %q broken, with %q", parsed, errs, bad, text)
	}
}

func TestToSnapshotWholeAnswerErrors(t *testing.T) {
	const ok = `{"name":"ok","target_namespace":"x"}`
	type test struct {
		name, body string
		want       []string
	}
	tests := []test{
		{"no versions", `{"revision":"r1","addons":[{"name":"a","category":"s3cr3t","overlays":[]}]}`, []string{`addon "a"`, `no "versions" list`}},
		{"null versions", `{"revision":"r1","addons":[{"name":"a","category":"s3cr3t","versions":null,"overlays":[]}]}`, []string{`addon "a"`, `no "versions" list`}},
		{"no overlays", `{"revision":"r1","addons":[{"name":"a","category":"s3cr3t","versions":[]}]}`, []string{`addon "a"`, `no "overlays" list`}},
		{"null overlays", `{"revision":"r1","addons":[{"name":"a","category":"s3cr3t","versions":[],"overlays":null}]}`, []string{`addon "a"`, `no "overlays" list`}},
		{"not JSON", `<html>s3cr3t</html>`, []string{"JSON"}},
		{"empty body", ``, []string{"JSON"}},
		{"text after the JSON", example + `{}`, []string{"JSON"}},
		{"null", `null`, []string{"JSON object"}},
		{"a list", `[]`, []string{"JSON object"}},
		{"no revision", `{"addons":[` + ok + `]}`, []string{"revision"}},
		{"revision in other case", `{"Revision":"r1","addons":[` + ok + `]}`, []string{"revision"}},
		{"null revision", `{"revision":null,"addons":[` + ok + `]}`, []string{"revision"}},
		{"empty revision", `{"revision":"","addons":[` + ok + `]}`, []string{"revision"}},
		{"revision not a string", `{"revision":12345,"addons":[` + ok + `]}`, []string{"revision"}},
		{"revision with a NUL", `{"revision":"r\u0000","addons":[` + ok + `]}`, []string{"revision"}},
		{"empty addons", `{"revision":"r1","addons":[]}`, []string{"addons", "empty"}},
		{"no addons", `{"revision":"r1"}`, []string{"addons"}},
		{"null addons", `{"revision":"r1","addons":null}`, []string{"addons"}},
		{"addons not a list", `{"revision":"r1","addons":{"s3cr3t":1}}`, []string{"addons", "list"}},
		{"addon not an object", string(answer(ok, `"s3cr3t"`)), []string{"addon 2", "object"}},
		{"null addon", string(answer(ok, `null`)), []string{"addon 2", "object"}},
		{"addon with no name", string(answer(ok, `{"category":"s3cr3t"}`)), []string{"addon 2", "name"}},
		{"addon name not a string", string(answer(`{"name":12345}`)), []string{"addon 1", "name", "string"}},
		{"2 addons", string(answer(`{"name":"a","category":"s3cr3t"}`, `{"name":"a"}`)), []string{`addon "a"`, "twice"}},
		{"versions not a list", string(answer(`{"name":"a","versions":"s3cr3t"}`)), []string{`addon "a"`, "versions", "list"}},
		{"overlays not a list", string(answer(`{"name":"a","overlays":{"s3cr3t":1}}`)), []string{`addon "a"`, "overlays", "list"}},
		{"version not an object", string(answer(`{"name":"a","versions":["s3cr3t"]}`)), []string{`addon "a"`, "version 1", "object"}},
		{"2 versions", string(answer(`{"name":"a","versions":[{"version":"1.0.0","k8s_min":"s3cr3t"},{"version":"1.0.0"}]}`)), []string{`addon "a"`, `version "1.0.0"`, "twice"}},
		{"2 overlays", string(answer(`{"name":"a","overlays":[{"name":"prod","selector":"s3cr3t"},{"name":"prod"}]}`)), []string{`addon "a"`, `overlay "prod"`, "twice"}},
		{"version with no version", string(answer(`{"name":"a","versions":[{"k8s_min":"s3cr3t"}]}`)), []string{`addon "a"`, "version 1", `"version"`}},
		{"overlay with no name", string(answer(`{"name":"a","overlays":[{"selector":"s3cr3t"}]}`)), []string{`addon "a"`, "overlay 1", `"name"`}},
	}
	overlay := func(fields string) string {
		return string(answer(`{"name":"a","overlays":[{"name":"o"},{"name":"prod",` + fields + `}]}`))
	}
	version := func(fields string) string {
		return string(answer(ok, `{"name":"a","versions":[{"version":"1.0.0",`+fields+`}]}`))
	}
	const twice = "a key is set twice"
	tests = append(tests,
		test{"addons in other case", `{"revision":"r1","Addons":[` + ok + `]}`, []string{`no "addons" list`}},
		test{"2 revisions", `{"revision":"r0","addons":[],"revision":"s3cr3t"}`, []string{`the key "revision" is set twice`}},
		test{"2 addons lists", `{"revision":"r1","addons":[` + ok + `],"addons":[]}`, []string{`the key "addons" is set twice`}},
		test{"2 equal keys in an unknown field", `{"revision":"r1","addons":[` + ok + `],"s3cr3t":{"s3cr3t":1,"s3cr3t":1}}`, []string{twice}},
		test{"2 equal unknown fields", `{"revision":"r1","addons":[` + ok + `],"s3cr3t":1,"s3cr3t":1}`, []string{twice}},
		test{"2 overlays lists", string(answer(ok, `{"name":"a","overlays":[{"name":"prod","selector":"s3cr3t"}],"overlays":[]}`)), []string{`addon "a": the key "overlays" is set twice`}},
		test{"2 overlays lists, one escaped", string(answer(`{"name":"a","overlays":[{"name":"prod"}],"\u006fverlays":[]}`)), []string{`addon "a": the key "overlays" is set twice`}},
		test{"2 addon names", string(answer(`{"name":"a","name":"b"}`)), []string{"addon", `the key "name" is set twice`}},
		test{"2 equal keys, addon with no name", string(answer(ok, `{"category":"s3cr3t","category":"s3cr3t"}`)), []string{"addon 2 of the list", `the key "category" is set twice`}},
		test{"2 equal keys in a version", version(`"status":"s3cr3t","status":"default"`), []string{`addon "a": version "1.0.0": the key "status" is set twice`}},
		test{"2 equal keys in an artifact", version(`"artifact":{"chart":"s3cr3t","chart":"c"}`), []string{`addon "a": version "1.0.0": "artifact": a key is set twice`}},
		test{"2 equal keys in default_values", version(`"default_values":{"a":[{"s3cr3t":1,"b":{},"s3cr3t":2}]}`), []string{`addon "a": version "1.0.0": "default_values": a key is set twice`}},
		test{"2 equal keys in values_schema", version(`"values_schema":{"properties":{"s3cr3t":{},"s3cr3t":{}}}`), []string{`version "1.0.0": "values_schema"`, twice}},
		test{"2 equal keys in an overlay", overlay(`"priority":12345,"priority":1`), []string{`addon "a": overlay "prod": the key "priority" is set twice`}},
		test{"2 equal unknown keys in an overlay", overlay(`"s3cr3t":1,"s3cr3t":1`), []string{`addon "a": overlay "prod": a key is set twice`}},
		test{"2 equal keys in values", overlay(`"values":{"s3cr3t":1,"s3cr3t":1}`), []string{`addon "a": overlay "prod": "values": a key is set twice`}},
		test{"a value is not UTF-8", overlay("\"values\":{\"city\":\"s3cr3t Malm\xf6\"}"), []string{`addon "a": overlay "prod": "values":`, "not valid UTF-8"}},
		test{"a key is not UTF-8", overlay("\"values\":{\"s3cr3t\xf6\":1}"), []string{`addon "a": overlay "prod": "values":`, "not valid UTF-8"}},
		test{"the revision is not UTF-8", "{\"revision\":\"s3cr3t\xf6\",\"addons\":[" + ok + "]}", []string{`"revision":`, "not valid UTF-8"}},
		test{"an unknown field is not UTF-8", "{\"revision\":\"r1\",\"foo\":\"s3cr3t\xf6\",\"addons\":[" + ok + "]}", []string{"not valid UTF-8"}},
	)
	for what, text := range map[string]string{
		"first half alone":   `s3cr3t\ud800`,
		"first half, text":   `s3cr3t\uD83Dxxxxxx`,
		"first half, escape": `s3cr3t\ud83d\n12345`,
		"2 first halves":     `s3cr3t\ud83d\ud83d\ude00`,
		"first half, letter": `s3cr3t\ud83d\u0041`,
		"second half alone":  `s3cr3t\uDE00`,
		"after a backslash":  `s3cr3t\\\ud800`,
	} {
		tests = append(tests,
			test{"surrogate in a value, " + what, overlay(`"values":{"a":"` + text + `"}`), []string{`addon "a": overlay "prod": "values":`, "surrogate pair"}},
			test{"surrogate in a key, " + what, overlay(`"values":{"` + text + `":1}`), []string{`addon "a": overlay "prod": "values":`, "surrogate pair"}},
		)
	}
	for _, n := range []string{"", "a/b", ".", "..", "a\x00b"} {
		j, _ := json.Marshal(n)
		tests = append(tests,
			test{fmt.Sprintf("addon name %q", n), string(answer(`{"category":"s3cr3t","name":` + string(j) + `}`)), []string{"addon 1", `"name"`}},
			test{fmt.Sprintf("version name %q", n), string(answer(`{"name":"a","versions":[{"k8s_min":"s3cr3t","version":` + string(j) + `}]}`)), []string{`addon "a"`, "version 1", `"version"`}},
			test{fmt.Sprintf("overlay name %q", n), string(answer(`{"name":"a","overlays":[{"selector":"s3cr3t","name":` + string(j) + `}]}`)), []string{`addon "a"`, "overlay 1", `"name"`}},
		)
	}
	for _, c := range tests {
		t.Run(c.name, func(t *testing.T) {
			snap, changed, err := cathttp.ToSnapshot([]byte(c.body), "r0")
			if err == nil {
				t.Fatal("no error")
			}
			if changed || snap.Files != nil || snap.Revision != "" {
				t.Errorf("snapshot = %+v, changed = %v, want nothing", snap, changed)
			}
			for _, w := range c.want {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("error = %q, want %q in it", err, w)
				}
			}
			for _, secret := range []string{"s3cr3t", "12345"} {
				if strings.Contains(err.Error(), secret) {
					t.Errorf("the error shows a value: %q", err)
				}
			}
		})
	}
}

// A name comes from the service. It must not make a false log line or a very
// long error.
func TestToSnapshotErrorQuotesNames(t *testing.T) {
	name := `a\nlevel=ERROR fake` + strings.Repeat("x", 5000)
	_, _, err := cathttp.ToSnapshot(answer(`{"name":"`+name+`"}`, `{"name":"`+name+`"}`), "")
	if err == nil || strings.Contains(err.Error(), "\n") || len(err.Error()) > 500 {
		t.Errorf("error = %.600q, want one short line", err)
	}
}

// The error of a broken body names an addon too, by its name.
func TestToSnapshotBodyErrorQuotesNames(t *testing.T) {
	name := `a\nlevel=ERROR fake` + strings.Repeat("x", 5000)
	_, _, err := cathttp.ToSnapshot(answer(`{"name":"`+name+`","overlays":[{"name":"`+name+`","values":{"a":1,"a":2}}]}`), "")
	if err == nil || strings.Contains(err.Error(), "\n") || len(err.Error()) > 500 || !strings.Contains(err.Error(), "twice") {
		t.Errorf("error = %.600q, want one short line", err)
	}
}

// Top-level names are exact. Another case is an unknown field, which is
// ignored and sets nothing.
func TestToSnapshotTopLevelNamesAreExact(t *testing.T) {
	body := `{"Revision":"r0","revision":"r1","REVISION":"r2","Addons":[],"addons":[{"name":"a","versions":[],"overlays":[]}],"ADDONS":null,"foo":{"a":1}}`
	snap, changed, err := cathttp.ToSnapshot([]byte(body), "r0")
	if err != nil || !changed || snap.Revision != "r1" || len(snap.Files) != 1 {
		t.Errorf("snapshot = %+v, changed = %v, err = %v", snap, changed, err)
	}
}

// A git source has the same limit.
func TestToSnapshotFileLimit(t *testing.T) {
	list := func(format string, n int) string {
		var b strings.Builder
		for i := range n {
			fmt.Fprintf(&b, ","+format, i)
		}
		return b.String()[1:]
	}
	// 2 addons, 5000 versions and the overlays.
	body := func(overlays int) []byte {
		return answer(`{"name":"a","versions":[`+list(`{"version":"1.0.%d"}`, 5000)+`]}`,
			`{"name":"b","overlays":[`+list(`{"name":"o%d","values":{"overlays":[1,2,3]}}`, overlays)+`]}`)
	}
	if got := files(t, body(4998)); len(got) != 10000 {
		t.Errorf("%d files, want 10000", len(got))
	}
	for name, b := range map[string][]byte{"overlays": body(4999), "addons": answer(list(`{"name":"a%d","versions":[],"overlays":[]}`, 10001))} {
		snap, changed, err := cathttp.ToSnapshot(b, "")
		if err == nil || changed || snap.Files != nil || !strings.Contains(err.Error(), "10000") {
			t.Errorf("%s: %d files, changed = %v, err = %v, want an error with the limit", name, len(snap.Files), changed, err)
		}
	}
}

func TestToSnapshotUnchanged(t *testing.T) {
	for _, body := range []string{`{"revision":"r1"}`, `{"revision":"r1","addons":null}`, `{"revision":"r1","addons":[]}`} {
		snap, changed, err := cathttp.ToSnapshot([]byte(body), "r1")
		if err != nil || changed || snap.Files != nil || snap.Revision != "r1" {
			t.Errorf("%s: snapshot = %+v, changed = %v, err = %v", body, snap, changed, err)
		}
	}
	// No revision is never "unchanged", also when since is empty.
	if _, _, err := cathttp.ToSnapshot([]byte(`{"revision":""}`), ""); err == nil {
		t.Error("an empty revision with an empty since gave no error")
	}
}

// The core reads each file as YAML. A value must mean the same there as in the
// JSON of the service, however the service escapes it.
func TestToSnapshotValuesSurviveYAML(t *testing.T) {
	// Every character but NUL, which breaks the addon, each between 2 letters
	// and spaces.
	var all strings.Builder
	for r := rune(1); r <= 0xffff; r++ {
		if r < 0xd800 || r > 0xdfff {
			all.WriteString("a " + string(r) + " b")
		}
	}
	all.WriteString("\U0001f600\U0010ffff")
	raw, err := json.Marshal(all.String())
	if err != nil {
		t.Fatal(err)
	}
	var plain bytes.Buffer // the same text, with as few escapes as JSON allows
	enc := json.NewEncoder(&plain)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(all.String()); err != nil {
		t.Fatal(err)
	}
	long := `"` + strings.Repeat(`word: {a, b} # `, 1<<16) + `"`

	for name, value := range map[string]string{
		"every character":          string(raw),
		"every character, plain":   strings.NewReplacer(`\u2028`, "\u2028", `\u2029`, "\u2029").Replace(plain.String()),
		"escaped slash":            `"https:\/\/example.com\/a"`,
		"surrogate pair":           `"\` + `ud83d\` + `ude00"`,
		"text of an escape":        `"\\ud800 \\\\udc00"`,
		"a key in 2 objects":       `[{"a":1},{"a":{"a":2}},"a","a"]`,
		"escapes":                  `"\"\\\b\f\n\r\t\` + `u0041"`,
		"long string":              long,
		"strings that look typed":  `["2020-01-01","yes","null","~","0x1F","1e3","010","<<","&a","*a","!!binary eA==","- a","# a","a: b","%TAG","---",""," a "]`,
		"keys that look typed":     `{"true":1,"1":2,"~":3,"":4,"<<":{"a":1},"2020-01-01":5,"a: b":6,"a\/b":7,"\` + `ud83d\` + `ude00":8}`,
		"keys in different case":   `{"key":1,"KEY":2,"Key":3}`,
		"big and small numbers":    `[9007199254740993,9223372036854775807,-9223372036854775808,18446744073709551615,12345678901234567890123,1e308,5e-324,1e-400]`,
		"numbers in every form":    `[0,-0,-1,1.0,1.50,1e3,1E3,1e+3,1.5E-3,-0.0,0e0,100000000000000000000]`,
		"true, false, null, empty": `[true,false,null,{},[],[[]],{"a":{}}]`,
	} {
		t.Run(name, func(t *testing.T) {
			snap, _, err := cathttp.ToSnapshot(answer(`{"name":"a","target_namespace":"x","overlays":[{"name":"o","values":{"v":`+value+`}}]}`), "")
			if err != nil {
				t.Fatal(err)
			}
			parsed, errs := catalog.Parse(snap)
			if len(errs) != 0 {
				t.Fatalf("the core refuses the value: %.300v", errs)
			}
			var want any
			if err := json.Unmarshal([]byte(value), &want); err != nil {
				t.Fatal(err)
			}
			if got := parsed["a"].Overlays[0].Values["v"]; !reflect.DeepEqual(got, want) {
				t.Errorf("the core reads %.300q, want %.300q", fmt.Sprint(got), fmt.Sprint(want))
			}
		})
	}
}

// A values_schema is stored as it came, so its numbers keep their digits.
func TestToSnapshotKeepsDigits(t *testing.T) {
	got := files(t, answer(`{"name":"a","versions":[{"version":"1","values_schema":{"const":9007199254740993}}]}`))
	if f := got["addons/a/versions/1.yaml"]; !strings.Contains(f, "9007199254740993") {
		t.Errorf("file = %s", f)
	}
}

// YAML reads a number that is too big for a 64-bit float as a string. The API
// refuses it, so the addon must be broken, not changed.
func TestToSnapshotNumberTooBig(t *testing.T) {
	for _, n := range []string{"1e400", "-1e400", "1" + strings.Repeat("0", 400)} {
		onlyBroken(t, answer(`{"name":"good","target_namespace":"x"}`,
			`{"name":"bad","target_namespace":"x","overlays":[{"name":"o","values":{"v":[`+n+`]}}]}`), "bad", "64-bit float")
	}
}

// PostgreSQL cannot store a NUL character. A NUL in the data of an addon, or in
// the error of the core that quotes it, would stop the whole sync. So it breaks
// only its addon, and the error has no NUL.
func TestToSnapshotNULBreaksOnlyThatAddon(t *testing.T) {
	version := func(fields string) string {
		return `{"name":"bad","target_namespace":"x","versions":[{"version":"1","artifact":{"repo_url":"u","chart":"c","target_revision":"1"},` + fields + `}]}`
	}
	for name, bad := range map[string]string{
		"addon field":         `{"name":"bad","target_namespace":"x","category":"a\u0000b"}`,
		"unknown field":       `{"name":"bad","target_namespace":"x","a\u0000b":1}`,
		"in a list":           `{"name":"bad","target_namespace":"x","depends_on":["a\u0000b"]}`,
		"default value":       version(`"default_values":{"a":[{"b":"a\u0000b"}]}`),
		"key of a value":      version(`"default_values":{"a":[{"a\u0000b":1}]}`),
		"key of a schema":     version(`"values_schema":{"properties":{"a\u0000b":{"type":5}}}`),
		"pattern":             version(`"default_values":{"a":"x"},"values_schema":{"properties":{"a":{"pattern":"^\u0000$"}}}`),
		"overlay value":       `{"name":"bad","target_namespace":"x","overlays":[{"name":"o","values":{"a":"a\u0000b"}}]}`,
		"selector of overlay": `{"name":"bad","target_namespace":"x","overlays":[{"name":"o","selector":"a\u0000b"}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			body := answer(`{"name":"good","target_namespace":"x"}`, bad)
			onlyBroken(t, body, "bad", "NUL character")
			snap, _, err := cathttp.ToSnapshot(body, "")
			if err != nil {
				t.Fatal(err)
			}
			if _, errs := catalog.Parse(snap); strings.Contains(fmt.Sprint(errs["bad"]), "\x00") {
				t.Errorf("the error holds a NUL: %q", errs["bad"])
			}
		})
	}
	// The 6 characters \u0000 as text are no NUL.
	snap, _, err := cathttp.ToSnapshot(answer(`{"name":"a","target_namespace":"x","category":"\\u0000"}`), "")
	if err != nil {
		t.Fatal(err)
	}
	if parsed, errs := catalog.Parse(snap); len(errs) != 0 || parsed["a"].Addon.Category != `\u0000` {
		t.Errorf("category = %q, errors = %v", parsed["a"].Addon.Category, errs)
	}
}

// The error of an addon is the same at each fetch. A new error writes an event.
func TestToSnapshotSameReasonEachTime(t *testing.T) {
	body := answer(`{"name":"a","overlays":[{"name":"o","values":{"a":1e400,"b":"\u0000"}}]}`)
	first := files(t, body)["addons/a/overlays/o.yaml"]
	for range 50 {
		if got := files(t, body)["addons/a/overlays/o.yaml"]; got != first {
			t.Fatalf("file = %s, before it was %s", got, first)
		}
	}
}

func TestNew(t *testing.T) {
	for _, u := range []string{"http://catalog.example.com", "https://catalog.example.com/api/"} {
		s, err := cathttp.New(cathttp.Options{Name: "platform", URL: u})
		if err != nil {
			t.Errorf("%s: %v", u, err)
			continue
		}
		if s.Name() != "platform" {
			t.Errorf("Name = %q", s.Name())
		}
	}
	if _, err := cathttp.New(cathttp.Options{URL: "https://catalog.example.com"}); err == nil {
		t.Error("no error for an empty name")
	}
	for _, u := range []string{"", "catalog.example.com", "ftp://s3cr3t.example.com", "https://", "https:///s3cr3t", "file:///s3cr3t",
		"https://s3cr3t@catalog.example.com", "https://u:s3cr3t@catalog.example.com", "https://catalog.example.com?t=s3cr3t",
		"https://catalog.example.com/?", "https://catalog.example.com/#s3cr3t", "https://catalog.example.com/api#", "https://catalog.example.com/#/", "https://catalog.example.com/%zzs3cr3t"} {
		_, err := cathttp.New(cathttp.Options{Name: "platform", URL: u, Token: "tok-1"})
		if err == nil {
			t.Errorf("%q: no error", u)
		} else if strings.Contains(err.Error(), "s3cr3t") || strings.Contains(err.Error(), "tok-1") || !strings.Contains(err.Error(), "platform") {
			t.Errorf("%q: error = %q", u, err)
		}
	}
}

// A token from a file often ends with a newline. No request can send it.
func TestNewBadToken(t *testing.T) {
	for _, token := range []string{"s3cr3t\n", "s3cr3t\r\nX-Other: 1", "s3\x00cr3t", "\ts3cr3t", "s3cr3t\x7f"} {
		_, err := cathttp.New(cathttp.Options{Name: "platform", URL: "https://catalog.example.com", Token: token})
		if err == nil {
			t.Errorf("%q: no error", token)
		} else if !strings.Contains(err.Error(), "token") || !strings.Contains(err.Error(), "platform") || strings.Contains(err.Error(), "cr3t") {
			t.Errorf("%q: error = %q", token, err)
		}
	}
}

// start serves h and gives a source for <server>/api/.
func start(t *testing.T, token string, h http.HandlerFunc) *cathttp.Source {
	t.Helper()
	ts := httptest.NewServer(h)
	t.Cleanup(ts.Close)
	s, err := cathttp.New(cathttp.Options{Name: "platform", URL: ts.URL + "/api/", Token: token})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func body(b string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(b)) }
}

func TestFetchFirst(t *testing.T) {
	var got *http.Request
	s := start(t, "", func(w http.ResponseWriter, r *http.Request) {
		got = r
		_, _ = w.Write([]byte(example))
	})
	snap, changed, err := s.Fetch(t.Context(), "")
	if err != nil || !changed || snap.Revision != "r42" || len(snap.Files) != 3 {
		t.Fatalf("revision = %q, %d files, changed = %v, err = %v", snap.Revision, len(snap.Files), changed, err)
	}
	if got.Method != "GET" || got.URL.Path != "/api/catalog" || got.Header.Get("Accept") != "application/json" {
		t.Errorf("request = %s %s, Accept %q", got.Method, got.URL, got.Header.Get("Accept"))
	}
}

func TestFetchUnchanged(t *testing.T) {
	snap, changed, err := start(t, "", body(`{"revision":"r42"}`)).Fetch(t.Context(), "r42")
	if err != nil || changed || snap.Files != nil || snap.Revision != "r42" {
		t.Errorf("snapshot = %+v, changed = %v, err = %v", snap, changed, err)
	}
}

func TestFetchNewRevision(t *testing.T) {
	current := string(answer(`{"name":"a"}`, `{"name":"b"}`))
	s := start(t, "", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(current)) })
	if _, _, err := s.Fetch(t.Context(), ""); err != nil {
		t.Fatal(err)
	}
	current = `{"revision":"r2","addons":[{"name":"b","category":"new","versions":[],"overlays":[]}]}`
	snap, changed, err := s.Fetch(t.Context(), "r1")
	if err != nil || !changed || snap.Revision != "r2" || len(snap.Files) != 1 || snap.Files[0].Path != "addons/b/addon.yaml" {
		t.Fatalf("snapshot = %+v, changed = %v, err = %v", snap, changed, err)
	}
	sameJSON(t, "file", string(snap.Files[0].Data), `{"name":"b","category":"new"}`)
}

func TestFetchCancelled(t *testing.T) {
	calls := 0
	s := start(t, "", func(w http.ResponseWriter, _ *http.Request) { calls++; _, _ = w.Write([]byte(example)) })
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, _, err := s.Fetch(ctx, ""); !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want context.Canceled", err)
	}
	if calls != 0 {
		t.Errorf("%d calls with a cancelled context", calls)
	}
	if _, _, err := s.Fetch(t.Context(), ""); err != nil {
		t.Errorf("Fetch after a cancelled one: %v", err)
	}
}

func TestFetchSameRevisionIgnoresList(t *testing.T) {
	snap, changed, err := start(t, "", body(example)).Fetch(t.Context(), "r42")
	if err != nil || changed || snap.Files != nil || snap.Revision != "r42" {
		t.Errorf("snapshot = %+v, changed = %v, err = %v", snap, changed, err)
	}
}

func TestFetchEscapesSince(t *testing.T) {
	const since = "a&b c/d"
	var raw string
	var got map[string][]string
	s := start(t, "", func(w http.ResponseWriter, r *http.Request) {
		raw, got = r.URL.RawQuery, r.URL.Query()
		_, _ = w.Write([]byte(`{"revision":"` + since + `","addons":[{"name":"a","versions":[],"overlays":[]}]}`))
	})
	if _, changed, err := s.Fetch(t.Context(), since); err != nil || changed {
		t.Errorf("changed = %v, err = %v, want unchanged", changed, err)
	}
	if want := map[string][]string{"since": {since}}; !reflect.DeepEqual(got, want) {
		t.Errorf("query = %v, want %v", got, want)
	}
	if _, changed, err := s.Fetch(t.Context(), ""); err != nil || !changed {
		t.Errorf("changed = %v, err = %v", changed, err)
	}
	if raw != "" {
		t.Errorf("query of the first fetch = %q, want none", raw)
	}
}

func TestFetchToken(t *testing.T) {
	for token, want := range map[string][]string{"": nil, "tok-1": {"Bearer tok-1"}} {
		var got []string
		s := start(t, token, func(w http.ResponseWriter, r *http.Request) {
			got = r.Header.Values("Authorization")
			_, _ = w.Write([]byte(example))
		})
		if _, _, err := s.Fetch(t.Context(), ""); err != nil {
			t.Fatal(err)
		}
		if strings.Join(got, "|") != strings.Join(want, "|") || len(got) != len(want) {
			t.Errorf("token %q: Authorization = %q, want %q", token, got, want)
		}
	}
}

// fetchError gives the error of a fetch that must fail. The error must name
// the source and the URL, and hold no secret.
func fetchError(t *testing.T, h http.HandlerFunc) string {
	t.Helper()
	snap, changed, err := start(t, "tok-1", h).Fetch(t.Context(), "since-1")
	if err == nil {
		t.Fatal("no error")
	}
	if changed || snap.Files != nil || snap.Revision != "" {
		t.Errorf("snapshot = %+v, changed = %v, want nothing", snap, changed)
	}
	msg := err.Error()
	if !strings.Contains(msg, `"platform"`) || !strings.Contains(msg, "http://127.0.0.1:") || !strings.Contains(msg, "/api/catalog") {
		t.Errorf("error = %q, want the source and the URL in it", msg)
	}
	for _, s := range []string{"tok-1", "secret-body", "since-1", "?"} {
		if strings.Contains(msg, s) {
			t.Errorf("error = %q holds %q", msg, s)
		}
	}
	return msg
}

func TestFetchNoRedirect(t *testing.T) {
	calls := 0
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		_, _ = w.Write([]byte(example))
	}))
	defer target.Close()
	msg := fetchError(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/secret-body", http.StatusFound)
	})
	if !strings.Contains(msg, "302") {
		t.Errorf("error = %q, want the status", msg)
	}
	if calls != 0 {
		t.Errorf("the redirect target got %d calls", calls)
	}
}

func TestFetchStatusError(t *testing.T) {
	msg := fetchError(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte("secret-body"))
	})
	if !strings.Contains(msg, "500") {
		t.Errorf("error = %q, want the status", msg)
	}
}

func TestFetchBadAnswer(t *testing.T) {
	if msg := fetchError(t, body(`{"revision":"secret-body"}`)); !strings.Contains(msg, "addons") {
		t.Errorf("error = %q, want the rule", msg)
	}
}

// net/http puts a part of a broken answer in its errors.
func TestFetchErrorHidesAnswer(t *testing.T) {
	raw := func(answer string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			c, _, err := w.(http.Hijacker).Hijack()
			if err != nil {
				t.Error(err)
				return
			}
			_, _ = c.Write([]byte(answer))
			_ = c.Close()
		}
	}
	for name, h := range map[string]http.HandlerFunc{
		"not HTTP":     raw("secret-body tok-1\r\n\r\n"),
		"bad status":   raw("HTTP/1.1 tok-1 secret-body\r\n\r\n"),
		"bad location": raw("HTTP/1.1 302 Found\r\nLocation: http://%zz/secret-body/tok-1\r\nContent-Length: 0\r\n\r\n"),
		"cut off":      raw("HTTP/1.1 200 OK\r\nContent-Length: 500\r\n\r\n{\"revision\":\"secret-body"),
		"no answer":    raw(""),
	} {
		t.Run(name, func(t *testing.T) { t.Log(fetchError(t, h)) })
	}
}

// An error of the network keeps its cause.
func TestFetchNoServer(t *testing.T) {
	ts := httptest.NewServer(nil)
	ts.Close()
	s, err := cathttp.New(cathttp.Options{Name: "platform", URL: ts.URL})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Fetch(t.Context(), ""); err == nil || !strings.Contains(err.Error(), "connection refused") {
		t.Errorf("err = %v, want connection refused", err)
	}
}

func TestFetchTooLarge(t *testing.T) {
	pad := func(n int) http.HandlerFunc { // a good answer with spaces at the end
		return func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(example))
			_, _ = w.Write(bytes.Repeat([]byte(" "), n-len(example)))
		}
	}
	if snap, _, err := start(t, "", pad(cathttp.MaxBody)).Fetch(t.Context(), ""); err != nil || len(snap.Files) != 3 {
		t.Errorf("a body of MaxBody bytes: %d files, err = %v", len(snap.Files), err)
	}
	if msg := fetchError(t, pad(cathttp.MaxBody+1)); !strings.Contains(msg, "33554432") {
		t.Errorf("error = %q, want the limit", msg)
	}
}
