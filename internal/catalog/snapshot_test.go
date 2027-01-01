package catalog_test

import (
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/catalog"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
)

func snapshot(rev string, files map[string]string) adapter.CatalogSnapshot {
	s := adapter.CatalogSnapshot{Revision: rev}
	for p, d := range files {
		s.Files = append(s.Files, adapter.CatalogFile{Path: p, Data: []byte(d)})
	}
	return s
}

// goodWeb is a valid addon folder for addon web.
func goodWeb() map[string]string {
	return map[string]string{
		"addons/web/addon.yaml": "target_namespace: web\ncategory: apps\ndepends_on: [base]\n",
		"addons/web/versions/1.0.0.yaml": `artifact: {repo_url: "https://charts.example.com", chart: web, target_revision: 1.0.0}
status: default
default_values: {replicas: 2, image: {tag: "1.0"}}
values_schema: {type: object, properties: {replicas: {type: integer}}}
`,
		"addons/web/versions/0.9.0.yaml": "version: 0.9.0\nartifact: {repo_url: \"https://charts.example.com\", chart: web, target_revision: 0.9.0}\n",
		"addons/web/overlays/prod.yaml":  "selector: env=prod\npriority: 10\nvalues: {replicas: 3}\n",
		"README.md":                      "# catalog\n",
		"other/addon.yaml":               "not: [valid",
		"addons/notes.txt":               "files right under addons/ are not in an addon folder",
	}
}

func TestParseGood(t *testing.T) {
	files := goodWeb()
	parsed, errs := catalog.Parse(snapshot("r1", files))
	if len(errs) != 0 {
		t.Fatalf("errs = %v", errs)
	}
	if len(parsed) != 1 {
		t.Fatalf("parsed = %v, want web only (files outside addons/ are ignored)", parsed)
	}
	web := parsed["web"]
	if a := web.Addon; a.Name != "web" || a.TargetNamespace != "web" || a.Category != "apps" || !reflect.DeepEqual(a.DependsOn, []string{"base"}) {
		t.Errorf("addon = %+v", a)
	}
	if len(web.Versions) != 2 || web.Versions[0].Version != "0.9.0" || web.Versions[1].Version != "1.0.0" {
		t.Fatalf("versions = %+v", web.Versions)
	}
	v := web.Versions[1]
	if v.Addon != "web" || v.Status != "default" || v.Artifact.Chart != "web" || v.Artifact.TargetRevision != "1.0.0" {
		t.Errorf("version = %+v", v)
	}
	if img, _ := v.DefaultValues["image"].(map[string]any); img["tag"] != "1.0" {
		t.Errorf("default_values = %v", v.DefaultValues)
	}
	if !strings.Contains(string(v.ValuesSchema), `"replicas"`) {
		t.Errorf("values_schema = %s", v.ValuesSchema)
	}
	if len(web.Overlays) != 1 || web.Overlays[0].Name != "prod" || web.Overlays[0].Addon != "web" || web.Overlays[0].Selector != "env=prod" || web.Overlays[0].Priority != 10 {
		t.Errorf("overlays = %+v", web.Overlays)
	}
}

// default_values: {} is the same as no default_values: the schema can want a key
// that only the user can give.
func TestParseEmptyDefaults(t *testing.T) {
	for _, line := range []string{"", "default_values: {}\n"} {
		files := goodWeb()
		files["addons/web/versions/2.0.0.yaml"] = "artifact: {repo_url: \"https://charts.example.com\", chart: web, target_revision: 2.0.0}\n" +
			"status: blocked\nvalues_schema: {type: object, required: [region]}\n" + line
		if _, errs := catalog.Parse(snapshot("r1", files)); len(errs) != 0 {
			t.Errorf("%q: %v", line, errs)
		}
	}
}

// A YAML date stays the string it was written as, like a JSON body.
func TestParseKeepsDateStrings(t *testing.T) {
	files := map[string]string{
		"addons/web/addon.yaml":         "target_namespace: web\n",
		"addons/web/overlays/prod.yaml": "values: {since: 2026-12-11}\n",
	}
	parsed, errs := catalog.Parse(snapshot("r1", files))
	if len(errs) != 0 {
		t.Fatal(errs)
	}
	if got := parsed["web"].Overlays[0].Values["since"]; got != "2026-12-11" {
		t.Errorf("since = %#v", got)
	}
}

// aliasBomb is a "billion laughs" alias tree: 10 levels of 10 aliases each
// would expand to 10^10 values.
var aliasBomb = func() string {
	b := "values:\n  l0: &l0 [x, x, x, x, x, x, x, x, x, x]\n"
	for i := 1; i <= 10; i++ {
		p := fmt.Sprintf("*l%d", i-1)
		b += fmt.Sprintf("  l%d: &l%d [%s, %s, %s, %s, %s, %s, %s, %s, %s, %s]\n", i, i, p, p, p, p, p, p, p, p, p, p)
	}
	return b
}()

// Every rule of D8 fails only the addon whose folder breaks it.
func TestParseErrorsAreLocal(t *testing.T) {
	const okVersion = "artifact: {repo_url: \"https://charts.example.com\", chart: bad, target_revision: 1.0.0}\n"
	for name, c := range map[string]struct {
		files map[string]string
		want  string
	}{
		"bad yaml":           {map[string]string{"addons/bad/addon.yaml": "target_namespace: [bad\n"}, "addons/bad/addon.yaml"},
		"unknown field":      {map[string]string{"addons/bad/addon.yaml": "target_namespace: bad\nfoo: 1\n"}, `unknown field "foo"`},
		"read-only field":    {map[string]string{"addons/bad/addon.yaml": "target_namespace: bad\nsource: api\n"}, `unknown field "source"`},
		"nested unknown":     {map[string]string{"addons/bad/addon.yaml": "target_namespace: bad\n", "addons/bad/versions/1.yaml": "artifact: {repo_url: x, chart: y, target_revision: z, extra: 1}\n"}, `unknown field "extra"`},
		"unknown file":       {map[string]string{"addons/bad/addon.yaml": "target_namespace: bad\n", "addons/bad/notes.txt": "hi"}, "addons/bad/notes.txt: unknown file"},
		"yml extension":      {map[string]string{"addons/bad/addon.yaml": "target_namespace: bad\n", "addons/bad/versions/1.yml": okVersion}, "unknown file"},
		"deep file":          {map[string]string{"addons/bad/addon.yaml": "target_namespace: bad\n", "addons/bad/versions/x/1.yaml": okVersion}, "unknown file"},
		"no addon.yaml":      {map[string]string{"addons/bad/versions/1.yaml": okVersion}, "addons/bad/addon.yaml is missing"},
		"addon name":         {map[string]string{"addons/bad/addon.yaml": "name: other\ntarget_namespace: bad\n"}, `name "other" does not match`},
		"version name":       {map[string]string{"addons/bad/addon.yaml": "target_namespace: bad\n", "addons/bad/versions/1.0.0.yaml": "version: 2.0.0\n" + okVersion}, `version "2.0.0" does not match`},
		"overlay name":       {map[string]string{"addons/bad/addon.yaml": "target_namespace: bad\n", "addons/bad/overlays/prod.yaml": "name: dev\n"}, `name "dev" does not match`},
		"status missing":     {map[string]string{"addons/bad/addon.yaml": "target_namespace: bad\n", "addons/bad/versions/1.yaml": okVersion + "status: missing\n"}, "missing"},
		"two defaults":       {map[string]string{"addons/bad/addon.yaml": "target_namespace: bad\n", "addons/bad/versions/1.yaml": okVersion + "status: default\n", "addons/bad/versions/2.yaml": okVersion + "status: default\n"}, "more than one default"},
		"bad namespace":      {map[string]string{"addons/bad/addon.yaml": "target_namespace: Bad_NS\n"}, "target_namespace must be a DNS label"},
		"bad addon name":     {map[string]string{"addons/Bad/addon.yaml": "target_namespace: bad\n"}, "must be a DNS label"},
		"no artifact":        {map[string]string{"addons/bad/addon.yaml": "target_namespace: bad\n", "addons/bad/versions/1.yaml": "status: available\n"}, "artifact.repo_url"},
		"bad status":         {map[string]string{"addons/bad/addon.yaml": "target_namespace: bad\n", "addons/bad/versions/1.yaml": okVersion + "status: gone\n"}, `status "gone" is not valid`},
		"values vs schema":   {map[string]string{"addons/bad/addon.yaml": "target_namespace: bad\n", "addons/bad/versions/1.yaml": okVersion + "values_schema: {type: object, properties: {n: {type: integer}}}\ndefault_values: {n: x}\n"}, "addons/bad/versions/1.yaml"},
		"bad selector":       {map[string]string{"addons/bad/addon.yaml": "target_namespace: bad\n", "addons/bad/overlays/o.yaml": "selector: 'env in (('\n"}, "selector"},
		"priority too high":  {map[string]string{"addons/bad/addon.yaml": "target_namespace: bad\n", "addons/bad/overlays/o.yaml": "priority: 2147483648\n"}, "priority must be from -2147483648 to 2147483647"},
		"priority too low":   {map[string]string{"addons/bad/addon.yaml": "target_namespace: bad\n", "addons/bad/overlays/o.yaml": "priority: -2147483649\n"}, "priority must be from -2147483648 to 2147483647"},
		"two documents":      {map[string]string{"addons/bad/addon.yaml": "target_namespace: bad\n---\ntarget_namespace: other\n"}, "one YAML document"},
		"empty file":         {map[string]string{"addons/bad/addon.yaml": ""}, "addons/bad/addon.yaml"},
		"not a mapping":      {map[string]string{"addons/bad/addon.yaml": "- a\n- b\n"}, "addons/bad/addon.yaml"},
		"duplicate key":      {map[string]string{"addons/bad/addon.yaml": "target_namespace: bad\ntarget_namespace: bad\n"}, "addons/bad/addon.yaml"},
		"bad overlay name":   {map[string]string{"addons/bad/addon.yaml": "target_namespace: bad\n", "addons/bad/overlays/Prod.yaml": "selector: env=prod\n"}, "overlay name"},
		"wrong field type":   {map[string]string{"addons/bad/addon.yaml": "target_namespace: bad\ndepends_on: 3\n"}, "depends_on"},
		"a removed field":    {map[string]string{"addons/bad/addon.yaml": "target_namespace: bad\nallow_freeform_values: false\n"}, "allow_freeform_values"},
		"uninstall policy":   {map[string]string{"addons/bad/addon.yaml": "target_namespace: bad\nuninstall_policy: [x]\n"}, "uninstall_policy"},
		"alias cycle":        {map[string]string{"addons/bad/addon.yaml": "target_namespace: bad\n", "addons/bad/overlays/o.yaml": "values: {a: &x [*x]}\n"}, "YAML anchors and aliases are not allowed"},
		"alias bomb":         {map[string]string{"addons/bad/addon.yaml": "target_namespace: bad\n", "addons/bad/overlays/o.yaml": aliasBomb}, "YAML anchors and aliases are not allowed"},
		"anchor only":        {map[string]string{"addons/bad/addon.yaml": "target_namespace: &ns bad\n"}, "YAML anchors and aliases are not allowed"},
		"no version in name": {map[string]string{"addons/bad/addon.yaml": "target_namespace: bad\n", "addons/bad/versions/.yaml": okVersion}, "unknown file"},
		"reserved name":      {map[string]string{"addons/system-namespaces/addon.yaml": "target_namespace: default\n"}, "system-namespaces is built in; set namespaces.chart in the config to change its chart"},
	} {
		t.Run(name, func(t *testing.T) {
			files := goodWeb()
			for p, d := range c.files {
				files[p] = d
			}
			parsed, errs := catalog.Parse(snapshot("r1", files))
			if _, ok := parsed["web"]; !ok || errs["web"] != nil {
				t.Errorf("web: parsed %v, err %v; another addon's error must not touch it", ok, errs["web"])
			}
			if len(errs) != 1 {
				t.Fatalf("errs = %v, want one addon", errs)
			}
			for addon, err := range errs {
				if _, ok := parsed[addon]; ok {
					t.Errorf("%s is both parsed and broken", addon)
				}
				if !strings.Contains(err.Error(), c.want) {
					t.Errorf("err = %q, want %q", err, c.want)
				}
			}
		})
	}
}
