// Package catalog holds the rules for catalog data that the API and the
// catalog sync share. The functions are pure: no HTTP types, no store calls.
package catalog

import (
	"errors"
	"fmt"
	"math"

	"k8s.io/apimachinery/pkg/labels"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/nschart"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/validate"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/values"
)

// Invalid is a catalog object that breaks a rule. The API answers it with 422
// and the same Title and Detail. An empty Title means the default title. Rule
// says which rule it is, and holds no value of the object.
type Invalid struct {
	Title, Detail, Rule string
}

func (e *Invalid) Error() string { return e.Detail }

func invalid(rule, format string, args ...any) error {
	return &Invalid{Detail: fmt.Sprintf(format, args...), Rule: rule}
}

// ErrOwned is matched (errors.Is) by the error CheckOwner returns.
var ErrOwned = errors.New("addon is owned by a catalog source")

// OwnedError says which source owns an addon.
type OwnedError struct {
	Addon, Source string
}

func (e *OwnedError) Error() string {
	return fmt.Sprintf("addon %s is owned by catalog source %s; change it in the source", e.Addon, e.Source)
}

// Is makes errors.Is(err, ErrOwned) true.
func (e *OwnedError) Is(target error) bool { return target == ErrOwned }

// CheckOwner returns an *OwnedError when the addon belongs to a configured
// catalog source (configured reports whether a source name is in the
// config). Only the API may change an addon whose source is "api". An addon
// of a source that is not configured any more (removed or renamed) is
// released: the API may change it too, see Released. Versions and overlays
// belong to the addon they sit under.
func CheckOwner(a store.Addon, configured func(string) bool) error {
	if a.Source == "" || a.Source == "api" || Released(a, configured) {
		return nil
	}
	return &OwnedError{Addon: a.Name, Source: a.Source}
}

// Released reports whether the addon belongs to a catalog source that is
// not configured: its source is not "api" (or empty) and configured does not
// know it. A nil configured knows no source. The first API write to a
// released addon makes the API its owner; the first sync of a configured
// source that holds it takes it over.
func Released(a store.Addon, configured func(string) bool) bool {
	if a.Source == "" || a.Source == "api" {
		return false
	}
	return configured == nil || !configured(a.Source)
}

func checkName(what, name string) error {
	if !validate.DNSLabel(name) {
		return invalid(what+" must be a DNS label", "%s %q must be a DNS label (a-z, 0-9, -; at most 63)", what, name)
	}
	return nil
}

// CheckAddon checks an addon's name, namespace, selector and type. The name
// of the built-in namespaces chart is reserved: the server builds that
// Application itself.
func CheckAddon(a store.Addon) error {
	if err := checkName("addon name", a.Name); err != nil {
		return err
	}
	if a.Name == nschart.AddonName {
		return invalid("addon name is reserved", "%s is built in; set namespaces.chart in the config to change its chart", nschart.AddonName)
	}
	if !validate.DNSLabel(a.TargetNamespace) {
		return invalid("target_namespace must be a DNS label", "target_namespace must be a DNS label")
	}
	if _, err := labels.Parse(a.InstallSelector); err != nil {
		return invalid("install_selector is not a valid label selector", "install_selector: %s", err)
	}
	if a.Type != "" && a.Type != "argocd-helm" {
		return invalid("type must be argocd-helm", "addon type %q has no driver", a.Type)
	}
	return nil
}

var versionStatus = map[string]bool{"available": true, "default": true, "deprecated": true, "blocked": true, "missing": true}

// CheckVersion checks the required fields and status, that the values schema
// compiles, and that the default values pass it. Empty default values count as
// not given: the schema can want a key that only the user can give, and the
// database has {} for such a version. An install checks the final values.
func CheckVersion(v store.AddonVersion) error {
	if v.Version == "" || v.Artifact.RepoURL == "" || v.Artifact.Chart == "" || v.Artifact.TargetRevision == "" {
		const rule = "version and artifact.repo_url, chart, target_revision are required"
		return invalid(rule, rule)
	}
	if v.Status != "" && !versionStatus[v.Status] {
		return invalid("status is not valid", "status %q is not valid", v.Status)
	}
	sch, err := values.CompileSchema(v.ValuesSchema)
	if err != nil {
		return &Invalid{Title: "Invalid values_schema", Detail: err.Error(), Rule: "values_schema is not a valid JSON Schema"}
	}
	if len(v.DefaultValues) > 0 {
		if err := sch.Validate(v.DefaultValues); err != nil {
			return &Invalid{Title: "default_values do not match values_schema", Detail: err.Error(), Rule: "default_values do not match values_schema"}
		}
	}
	return nil
}

// CheckOverlay checks an overlay's name, selector and priority. The database
// stores the priority as a 32-bit integer.
func CheckOverlay(o store.Overlay) error {
	if err := checkName("overlay name", o.Name); err != nil {
		return err
	}
	if _, err := labels.Parse(o.Selector); err != nil {
		return invalid("selector is not a valid label selector", "selector: %s", err)
	}
	if o.Priority < math.MinInt32 || o.Priority > math.MaxInt32 {
		rule := fmt.Sprintf("priority must be from %d to %d", math.MinInt32, math.MaxInt32)
		return invalid(rule, "%s", rule)
	}
	return nil
}
