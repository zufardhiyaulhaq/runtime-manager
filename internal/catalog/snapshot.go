package catalog

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
)

// AddonFiles is one addon folder of a catalog source, parsed and checked.
// Versions are ordered by version and Overlays by name. Err is set only by
// the caller of Apply, for an addon whose folder is broken: Apply then
// leaves the addon as it is and reports Err.
type AddonFiles struct {
	Addon    store.Addon
	Versions []store.AddonVersion
	Overlays []store.Overlay
	Err      error
}

// BrokenFolder is the error of an addon folder that Parse refuses. Its text
// can hold values of the files.
type BrokenFolder struct {
	text     string
	Problems []Problem
}

func (e *BrokenFolder) Error() string { return e.text }

// Problem is one thing that is wrong in an addon folder, with no value of a
// file. File is the path inside the folder, or empty for the whole folder.
type Problem struct{ File, Rule string }

// rule says what err is about, with no value of the file. It can name a
// field.
func rule(err error) string {
	var (
		inv *Invalid
		typ *json.UnmarshalTypeError
	)
	switch {
	case errors.As(err, &inv):
		return inv.Rule
	case errors.As(err, &typ) && typ.Field != "":
		return fmt.Sprintf("the field %q has a wrong type", typ.Field)
	case strings.HasPrefix(err.Error(), unknownField):
		return strings.TrimPrefix(err.Error(), "json: ")
	}
	return "the file is not valid"
}

// unknownField starts the error of encoding/json for a field that a file may
// not have. The name of the field follows, in quotes.
const unknownField = "json: unknown field "

// The file bodies: the body of POST /v1/addons, .../versions and
// .../overlays, with the fields a client may send. Any other field is an
// error.
type addonFile struct {
	Name                string   `json:"name"`
	Category            string   `json:"category"`
	Type                string   `json:"type"`
	TargetNamespace     string   `json:"target_namespace"`
	DependsOn           []string `json:"depends_on"`
	AllowFreeformValues bool     `json:"allow_freeform_values"`
	InstallSelector     string   `json:"install_selector"`
	UninstallPolicy     string   `json:"uninstall_policy"`
}

type versionFile struct {
	Version         string              `json:"version"`
	Artifact        store.Artifact      `json:"artifact"`
	DefaultValues   map[string]any      `json:"default_values"`
	ValuesSchema    json.RawMessage     `json:"values_schema"`
	K8sMin          string              `json:"k8s_min"`
	K8sMax          string              `json:"k8s_max"`
	ArgoCD          store.ArgoCDOptions `json:"argocd"`
	RequiresSecrets []store.SecretRef   `json:"requires_secrets"`
	Status          string              `json:"status"`
}

type overlayFile struct {
	Name     string         `json:"name"`
	Selector string         `json:"selector"`
	Priority int            `json:"priority"`
	Values   map[string]any `json:"values"`
}

// gitStatus are the version statuses a file may set. "missing" is set only
// by the core, for a version that is gone from the source.
var gitStatus = map[string]bool{"": true, "available": true, "default": true, "deprecated": true, "blocked": true}

// Parse reads the addon folders of a snapshot (D8):
//
//	addons/<addon>/addon.yaml
//	addons/<addon>/versions/<version>.yaml
//	addons/<addon>/overlays/<overlay>.yaml
//
// Files outside addons/<addon>/ are ignored. Each file is the API body in
// YAML; the name comes from the path, and a name or version field must
// match it. A folder with any error (bad YAML, an unknown field or file, a
// name that does not match, status missing, 2 default versions, or a rule of
// CheckAddon, CheckVersion or CheckOverlay) is left out of parsed and its
// errors are in errs, under the folder name, as a *BrokenFolder. Other folders
// are not touched.
func Parse(snap adapter.CatalogSnapshot) (parsed map[string]AddonFiles, errs map[string]error) {
	type folder struct {
		files  map[string][]byte
		errors []string
	}
	folders := map[string]*folder{}
	for _, f := range snap.Files {
		rest, ok := strings.CutPrefix(f.Path, "addons/")
		if !ok {
			continue
		}
		name, inner, ok := strings.Cut(rest, "/")
		if !ok || name == "" {
			continue // a file right under addons/ is in no addon folder
		}
		fo := folders[name]
		if fo == nil {
			fo = &folder{files: map[string][]byte{}}
			folders[name] = fo
		}
		fo.files[inner] = f.Data
	}
	parsed, errs = map[string]AddonFiles{}, map[string]error{}
	for name, fo := range folders {
		af, texts, problems := parseFolderSafe(name, fo.files)
		if len(texts) > 0 {
			errs[name] = &BrokenFolder{text: strings.Join(texts, "; "), Problems: problems}
			continue
		}
		parsed[name] = af
	}
	return parsed, errs
}

// parseFolderSafe runs parseFolder and turns a panic into an error of this
// addon only, so a hostile file can never stop the process.
func parseFolderSafe(addon string, files map[string][]byte) (af AddonFiles, texts []string, problems []Problem) {
	defer func() {
		if r := recover(); r != nil {
			af, texts = AddonFiles{}, []string{fmt.Sprintf("addons/%s: the files could not be read: %v", addon, r)}
			problems = []Problem{{Rule: "the files could not be read"}}
		}
	}()
	return parseFolder(addon, files)
}

// parseFolder parses one addon folder. files maps the path inside the folder
// to its data. It returns every problem it finds, each starting with the
// file path, as a text for the owner of the source and as a Problem.
func parseFolder(addon string, files map[string][]byte) (AddonFiles, []string, []Problem) {
	var texts []string
	var problems []Problem
	bad := func(inner string, err error) {
		texts = append(texts, "addons/"+addon+"/"+inner+": "+err.Error())
		problems = append(problems, Problem{inner, rule(err)})
	}
	paths := make([]string, 0, len(files))
	for p := range files {
		paths = append(paths, p)
	}
	sort.Strings(paths)

	af := AddonFiles{Addon: store.Addon{Name: addon}}
	defaults := 0
	for _, p := range paths {
		data := files[p]
		kind, name := fileKind(p)
		switch kind {
		case "addon":
			var f addonFile
			if err := decodeYAML(data, &f); err != nil {
				bad(p, err)
				continue
			}
			if f.Name != "" && f.Name != addon {
				bad(p, fmt.Errorf("name %q does not match the folder %q", f.Name, addon))
				continue
			}
			af.Addon = store.Addon{Name: addon, Category: f.Category, Type: f.Type, TargetNamespace: f.TargetNamespace, DependsOn: f.DependsOn,
				AllowFreeformValues: f.AllowFreeformValues, InstallSelector: f.InstallSelector, UninstallPolicy: f.UninstallPolicy}
			if err := CheckAddon(af.Addon); err != nil {
				bad(p, err)
			}
		case "version":
			var f versionFile
			if err := decodeYAML(data, &f); err != nil {
				bad(p, err)
				continue
			}
			if f.Version != "" && f.Version != name {
				bad(p, fmt.Errorf("version %q does not match the file name %q", f.Version, name))
				continue
			}
			if !gitStatus[f.Status] {
				bad(p, invalid("status is not valid here", "status %q is not valid here (use available, default, deprecated or blocked; missing is set by runtime-manager)", f.Status))
				continue
			}
			v := store.AddonVersion{Addon: addon, Version: name, Artifact: f.Artifact, DefaultValues: f.DefaultValues, ValuesSchema: f.ValuesSchema,
				K8sMin: f.K8sMin, K8sMax: f.K8sMax, ArgoCD: f.ArgoCD, RequiresSecrets: f.RequiresSecrets, Status: f.Status}
			if err := CheckVersion(v); err != nil {
				bad(p, err)
				continue
			}
			if v.Status == "default" {
				defaults++
			}
			af.Versions = append(af.Versions, v)
		case "overlay":
			var f overlayFile
			if err := decodeYAML(data, &f); err != nil {
				bad(p, err)
				continue
			}
			if f.Name != "" && f.Name != name {
				bad(p, fmt.Errorf("name %q does not match the file name %q", f.Name, name))
				continue
			}
			o := store.Overlay{Addon: addon, Name: name, Selector: f.Selector, Priority: f.Priority, Values: f.Values}
			if err := CheckOverlay(o); err != nil {
				bad(p, err)
				continue
			}
			af.Overlays = append(af.Overlays, o)
		default:
			bad(p, errors.New("unknown file (an addon folder holds addon.yaml, versions/<version>.yaml and overlays/<name>.yaml)"))
		}
	}
	if _, ok := files["addon.yaml"]; !ok {
		texts = append(texts, "addons/"+addon+"/addon.yaml is missing")
		problems = append(problems, Problem{"addon.yaml", "the file is missing"})
	}
	if defaults > 1 {
		texts = append(texts, "addons/"+addon+": more than one default version")
		problems = append(problems, Problem{Rule: "more than one default version"})
	}
	return af, texts, problems
}

// fileKind tells what a path inside an addon folder is, and the name its
// file name gives.
func fileKind(p string) (kind, name string) {
	if p == "addon.yaml" {
		return "addon", ""
	}
	dir, file, ok := strings.Cut(p, "/")
	if !ok || strings.Contains(file, "/") {
		return "", ""
	}
	name, ok = strings.CutSuffix(file, ".yaml")
	if !ok || name == "" {
		return "", ""
	}
	switch dir {
	case "versions":
		return "version", name
	case "overlays":
		return "overlay", name
	}
	return "", ""
}

// decodeYAML reads one YAML document into v as if it were the same JSON
// body: a field v does not have is an error, and a value keeps the type it
// would have in JSON (a date stays a string).
func decodeYAML(data []byte, v any) error {
	dec := yaml.NewDecoder(bytes.NewReader(data))
	var doc yaml.Node
	if err := dec.Decode(&doc); err != nil {
		if errors.Is(err, io.EOF) {
			return errors.New("the file is empty")
		}
		return err
	}
	var extra yaml.Node
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return errors.New("the file must hold one YAML document")
	}
	obj, err := jsonValue(&doc)
	if err != nil {
		return err
	}
	if _, ok := obj.(map[string]any); !ok {
		return errors.New("the file must hold a YAML mapping")
	}
	b, err := json.Marshal(obj)
	if err != nil {
		return err
	}
	jd := json.NewDecoder(bytes.NewReader(b))
	jd.DisallowUnknownFields()
	return jd.Decode(v)
}

// errAlias refuses YAML anchors and aliases. An API body is JSON and has
// none. An alias can point to itself or grow very large when expanded, so
// it is never followed.
var errAlias = errors.New("YAML anchors and aliases are not allowed")

// jsonValue turns a YAML node into the value encoding/json would give for
// the same document.
func jsonValue(n *yaml.Node) (any, error) {
	if n.Anchor != "" || n.Kind == yaml.AliasNode {
		return nil, fmt.Errorf("line %d: %w", n.Line, errAlias)
	}
	switch n.Kind {
	case yaml.DocumentNode:
		if len(n.Content) == 0 {
			return nil, nil
		}
		return jsonValue(n.Content[0])
	case yaml.MappingNode:
		m := make(map[string]any, len(n.Content)/2)
		for i := 0; i+1 < len(n.Content); i += 2 {
			k := n.Content[i]
			if k.Kind != yaml.ScalarNode {
				return nil, fmt.Errorf("line %d: a key must be a plain value", k.Line)
			}
			if _, dup := m[k.Value]; dup {
				return nil, fmt.Errorf("line %d: key %q is set twice", k.Line, k.Value)
			}
			v, err := jsonValue(n.Content[i+1])
			if err != nil {
				return nil, err
			}
			m[k.Value] = v
		}
		return m, nil
	case yaml.SequenceNode:
		out := make([]any, 0, len(n.Content))
		for _, c := range n.Content {
			v, err := jsonValue(c)
			if err != nil {
				return nil, err
			}
			out = append(out, v)
		}
		return out, nil
	case yaml.ScalarNode:
		if n.Tag == "!!timestamp" || n.Tag == "!!binary" {
			return n.Value, nil
		}
		var v any
		if err := n.Decode(&v); err != nil {
			return nil, err
		}
		return v, nil
	}
	return nil, fmt.Errorf("line %d: unsupported YAML node", n.Line)
}
