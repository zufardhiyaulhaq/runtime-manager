package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"

	"k8s.io/apimachinery/pkg/labels"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/values"
)

var dnsLabel = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)

func validName(w http.ResponseWriter, what, name string) bool {
	if len(name) > 63 || !dnsLabel.MatchString(name) {
		WriteProblem(w, http.StatusUnprocessableEntity, "", fmt.Sprintf("%s %q must be a DNS label (a-z, 0-9, -; at most 63)", what, name))
		return false
	}
	return true
}

func (s *Server) listAddons(w http.ResponseWriter, r *http.Request) {
	p, ok := page(w, r)
	if !ok {
		return
	}
	items, next, err := s.d.Store.ListAddons(r.Context(), p)
	if err != nil {
		s.storeErr(w, r, err)
		return
	}
	writeList(w, items, next)
}

func (s *Server) getAddon(w http.ResponseWriter, r *http.Request) {
	a, err := s.d.Store.GetAddon(r.Context(), r.PathValue("a"))
	if err != nil {
		s.storeErr(w, r, err)
		return
	}
	SetETag(w, a.RV)
	writeJSON(w, http.StatusOK, a)
}

func checkAddon(w http.ResponseWriter, a store.Addon) bool {
	if !validName(w, "addon name", a.Name) {
		return false
	}
	if a.TargetNamespace == "" || !dnsLabel.MatchString(a.TargetNamespace) {
		WriteProblem(w, http.StatusUnprocessableEntity, "", "target_namespace must be a DNS label")
		return false
	}
	if _, err := labels.Parse(a.InstallSelector); err != nil {
		WriteProblem(w, http.StatusUnprocessableEntity, "", "install_selector: "+err.Error())
		return false
	}
	if a.Type != "" && a.Type != "argocd-helm" {
		WriteProblem(w, http.StatusUnprocessableEntity, "", fmt.Sprintf("addon type %q has no driver", a.Type))
		return false
	}
	return true
}

func (s *Server) createAddon(w http.ResponseWriter, r *http.Request) {
	var a store.Addon
	if !decode(w, r, &a) || !checkAddon(w, a) {
		return
	}
	a.Source = "api"
	err := s.d.Store.InTx(r.Context(), func(tx *store.Tx) (err error) {
		if a, err = tx.CreateAddon(a); err != nil {
			return err
		}
		return audit(tx, r, "create", "addon", a.Name, nil, a)
	})
	if err != nil {
		s.storeErr(w, r, err)
		return
	}
	SetETag(w, a.RV)
	writeJSON(w, http.StatusCreated, a)
}

func (s *Server) updateAddon(w http.ResponseWriter, r *http.Request) {
	rv, ok := requireIfMatch(w, r)
	if !ok {
		return
	}
	cur, err := s.d.Store.GetAddon(r.Context(), r.PathValue("a"))
	if err != nil {
		s.storeErr(w, r, err)
		return
	}
	a, ok := patch(w, r, cur, "name", "source", "created_at", "updated_at")
	if !ok {
		return
	}
	if a.Type != cur.Type && !s.notInUse(w, r, cur.Name, "", "addon "+cur.Name+" has instances; its type cannot change") {
		return
	}
	if !checkAddon(w, a) {
		return
	}
	err = s.d.Store.InTx(r.Context(), func(tx *store.Tx) (err error) {
		if a, err = tx.UpdateAddon(a, rv); err != nil {
			return err
		}
		return audit(tx, r, "update", "addon", a.Name, cur, a)
	})
	if err != nil {
		s.storeErr(w, r, err)
		return
	}
	SetETag(w, a.RV)
	writeJSON(w, http.StatusOK, a)
}

func (s *Server) deleteAddon(w http.ResponseWriter, r *http.Request) {
	rv, ok := requireIfMatch(w, r)
	if !ok {
		return
	}
	name := r.PathValue("a")
	err := s.d.Store.InTx(r.Context(), func(tx *store.Tx) error {
		if err := tx.DeleteAddon(name, rv); err != nil {
			return err
		}
		return audit(tx, r, "delete", "addon", name, nil, nil)
	})
	if err != nil {
		s.storeErr(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) listAddonVersions(w http.ResponseWriter, r *http.Request) {
	p, ok := page(w, r)
	if !ok {
		return
	}
	items, next, err := s.d.Store.ListAddonVersions(r.Context(), r.PathValue("a"), p)
	if err != nil {
		s.storeErr(w, r, err)
		return
	}
	writeList(w, items, next)
}

func (s *Server) getAddonVersion(w http.ResponseWriter, r *http.Request) {
	v, err := s.d.Store.GetAddonVersion(r.Context(), r.PathValue("a"), r.PathValue("v"))
	if err != nil {
		s.storeErr(w, r, err)
		return
	}
	SetETag(w, v.RV)
	writeJSON(w, http.StatusOK, v)
}

var versionStatus = map[string]bool{"available": true, "default": true, "deprecated": true, "blocked": true, "missing": true}

// checkVersion: the schema compiles and the default values pass it.
func checkVersion(w http.ResponseWriter, v store.AddonVersion) bool {
	if v.Version == "" || v.Artifact.RepoURL == "" || v.Artifact.Chart == "" || v.Artifact.TargetRevision == "" {
		WriteProblem(w, http.StatusUnprocessableEntity, "", "version and artifact.repo_url, chart, target_revision are required")
		return false
	}
	if v.Status != "" && !versionStatus[v.Status] {
		WriteProblem(w, http.StatusUnprocessableEntity, "", fmt.Sprintf("status %q is not valid", v.Status))
		return false
	}
	sch, err := values.CompileSchema(v.ValuesSchema)
	if err != nil {
		WriteProblem(w, http.StatusUnprocessableEntity, "Invalid values_schema", err.Error())
		return false
	}
	if v.DefaultValues != nil {
		if err := sch.Validate(v.DefaultValues); err != nil {
			WriteProblem(w, http.StatusUnprocessableEntity, "default_values do not match values_schema", err.Error())
			return false
		}
	}
	return true
}

func (s *Server) createAddonVersion(w http.ResponseWriter, r *http.Request) {
	var v store.AddonVersion
	if !decode(w, r, &v) {
		return
	}
	v.Addon = r.PathValue("a")
	if !checkVersion(w, v) {
		return
	}
	err := s.d.Store.InTx(r.Context(), func(tx *store.Tx) (err error) {
		if v, err = tx.CreateAddonVersion(v); err != nil {
			return err
		}
		return audit(tx, r, "create", "addon_version", v.Addon+"/"+v.Version, nil, v)
	})
	if err != nil {
		s.storeErr(w, r, err)
		return
	}
	SetETag(w, v.RV)
	writeJSON(w, http.StatusCreated, v)
}

func (s *Server) updateAddonVersion(w http.ResponseWriter, r *http.Request) {
	rv, ok := requireIfMatch(w, r)
	if !ok {
		return
	}
	cur, err := s.d.Store.GetAddonVersion(r.Context(), r.PathValue("a"), r.PathValue("v"))
	if err != nil {
		s.storeErr(w, r, err)
		return
	}
	v, ok := patch(w, r, cur, "addon", "version", "created_at", "updated_at")
	if !ok {
		return
	}
	// What a version installs is fixed once instances run it: a change would
	// rewrite every Application with no Operation. Status, the k8s range and
	// the secret list stay editable.
	if !sameJSON(
		[]any{cur.Artifact, cur.DefaultValues, cur.ValuesSchema, cur.ArgoCD},
		[]any{v.Artifact, v.DefaultValues, v.ValuesSchema, v.ArgoCD}) &&
		!s.notInUse(w, r, cur.Addon, cur.Version, "version "+cur.Addon+"/"+cur.Version+" has instances; create a new version instead") {
		return
	}
	if !checkVersion(w, v) {
		return
	}
	err = s.d.Store.InTx(r.Context(), func(tx *store.Tx) (err error) {
		if v, err = tx.UpdateAddonVersion(v, rv); err != nil {
			return err
		}
		return audit(tx, r, "update", "addon_version", v.Addon+"/"+v.Version, cur, v)
	})
	if err != nil {
		s.storeErr(w, r, err)
		return
	}
	SetETag(w, v.RV)
	writeJSON(w, http.StatusOK, v)
}

func (s *Server) deleteAddonVersion(w http.ResponseWriter, r *http.Request) {
	rv, ok := requireIfMatch(w, r)
	if !ok {
		return
	}
	a, v := r.PathValue("a"), r.PathValue("v")
	err := s.d.Store.InTx(r.Context(), func(tx *store.Tx) error {
		if err := tx.DeleteAddonVersion(a, v, rv); err != nil {
			return err
		}
		return audit(tx, r, "delete", "addon_version", a+"/"+v, nil, nil)
	})
	if err != nil {
		s.storeErr(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) listOverlays(w http.ResponseWriter, r *http.Request) {
	p, ok := page(w, r)
	if !ok {
		return
	}
	items, next, err := s.d.Store.ListOverlays(r.Context(), r.PathValue("a"), p)
	if err != nil {
		s.storeErr(w, r, err)
		return
	}
	writeList(w, items, next)
}

func (s *Server) getOverlay(w http.ResponseWriter, r *http.Request) {
	o, err := s.d.Store.GetOverlay(r.Context(), r.PathValue("a"), r.PathValue("o"))
	if err != nil {
		s.storeErr(w, r, err)
		return
	}
	SetETag(w, o.RV)
	writeJSON(w, http.StatusOK, o)
}

func checkOverlay(w http.ResponseWriter, o store.Overlay) bool {
	if !validName(w, "overlay name", o.Name) {
		return false
	}
	if _, err := labels.Parse(o.Selector); err != nil {
		WriteProblem(w, http.StatusUnprocessableEntity, "", "selector: "+err.Error())
		return false
	}
	return true
}

func (s *Server) createOverlay(w http.ResponseWriter, r *http.Request) {
	var o store.Overlay
	if !decode(w, r, &o) {
		return
	}
	o.Addon, o.Source = r.PathValue("a"), "api"
	if !checkOverlay(w, o) {
		return
	}
	err := s.d.Store.InTx(r.Context(), func(tx *store.Tx) (err error) {
		if o, err = tx.CreateOverlay(o); err != nil {
			return err
		}
		return audit(tx, r, "create", "overlay", o.Addon+"/"+o.Name, nil, o)
	})
	if err != nil {
		s.storeErr(w, r, err)
		return
	}
	SetETag(w, o.RV)
	writeJSON(w, http.StatusCreated, o)
}

func (s *Server) updateOverlay(w http.ResponseWriter, r *http.Request) {
	rv, ok := requireIfMatch(w, r)
	if !ok {
		return
	}
	cur, err := s.d.Store.GetOverlay(r.Context(), r.PathValue("a"), r.PathValue("o"))
	if err != nil {
		s.storeErr(w, r, err)
		return
	}
	o, ok := patch(w, r, cur, "addon", "name", "source", "created_at", "updated_at")
	if !ok || !checkOverlay(w, o) {
		return
	}
	err = s.d.Store.InTx(r.Context(), func(tx *store.Tx) (err error) {
		if o, err = tx.UpdateOverlay(o, rv); err != nil {
			return err
		}
		return audit(tx, r, "update", "overlay", o.Addon+"/"+o.Name, cur, o)
	})
	if err != nil {
		s.storeErr(w, r, err)
		return
	}
	SetETag(w, o.RV)
	writeJSON(w, http.StatusOK, o)
}

func (s *Server) deleteOverlay(w http.ResponseWriter, r *http.Request) {
	rv, ok := requireIfMatch(w, r)
	if !ok {
		return
	}
	a, o := r.PathValue("a"), r.PathValue("o")
	err := s.d.Store.InTx(r.Context(), func(tx *store.Tx) error {
		if err := tx.DeleteOverlay(a, o, rv); err != nil {
			return err
		}
		return audit(tx, r, "delete", "overlay", a+"/"+o, nil, nil)
	})
	if err != nil {
		s.storeErr(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// notInUse writes 409 with msg and returns false when instances use the addon
// (or the version, when given).
func (s *Server) notInUse(w http.ResponseWriter, r *http.Request, addon, version, msg string) bool {
	used, err := s.d.Store.InUse(r.Context(), addon, version)
	if err != nil {
		s.storeErr(w, r, err)
		return false
	}
	if used {
		WriteProblem(w, http.StatusConflict, "", msg)
		return false
	}
	return true
}

// sameJSON compares two values by their JSON form.
func sameJSON(a, b any) bool {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return jsonEqual(x, y)
}
