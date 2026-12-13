package api

import (
	"net/http"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/registry"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/validate"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
)

type argocdView struct {
	store.ArgoCDInstance
	HasCredentials bool `json:"has_credentials"`
}

func view(i store.ArgoCDInstance) argocdView {
	return argocdView{ArgoCDInstance: i, HasCredentials: i.TokenRef != ""}
}

func (s *Server) listArgoCDInstances(w http.ResponseWriter, r *http.Request) {
	p, ok := page(w, r)
	if !ok {
		return
	}
	items, next, err := s.d.Store.ListArgoCDInstances(r.Context(), p)
	if err != nil {
		s.storeErr(w, r, err)
		return
	}
	out := make([]argocdView, len(items))
	for i, it := range items {
		out[i] = view(it)
	}
	writeList(w, out, next)
}

func (s *Server) getArgoCDInstance(w http.ResponseWriter, r *http.Request) {
	i, err := s.d.Store.GetArgoCDInstance(r.Context(), r.PathValue("i"))
	if err != nil {
		s.storeErr(w, r, err)
		return
	}
	SetETag(w, i.RV)
	writeJSON(w, http.StatusOK, view(i))
}

// checkArgoCD checks an instance before it is written. storedURL is the URL it
// has now ("" for a new one): only a changed one is checked, so an instance from
// before the check can still change its other fields.
func checkArgoCD(w http.ResponseWriter, i store.ArgoCDInstance, storedURL string) bool {
	if !validName(w, "ArgoCD instance name", i.Name) {
		return false
	}
	if i.URL == "" {
		WriteProblem(w, http.StatusUnprocessableEntity, "", "url is required")
		return false
	}
	if i.URL != storedURL {
		if err := validate.HTTPURL(i.URL); err != nil {
			WriteProblem(w, http.StatusUnprocessableEntity, "", "url "+err.Error())
			return false
		}
	}
	if i.Status != "" && i.Status != "active" && i.Status != "draining" {
		WriteProblem(w, http.StatusUnprocessableEntity, "", "status must be active or draining")
		return false
	}
	return true
}

func (s *Server) createArgoCDInstance(w http.ResponseWriter, r *http.Request) {
	var in struct {
		store.ArgoCDInstance
		HasCredentials *bool `json:"has_credentials"`
	}
	if !decode(w, r, &in) {
		return
	}
	i := in.ArgoCDInstance
	i.TokenRef = ""
	if !checkArgoCD(w, i, "") {
		return
	}
	err := s.d.Store.InTx(r.Context(), func(tx *store.Tx) (err error) {
		if i, err = tx.CreateArgoCDInstance(i); err != nil {
			return err
		}
		return audit(tx, r, "create", "argocd_instance", i.Name, nil, i)
	})
	if err != nil {
		s.storeErr(w, r, err)
		return
	}
	SetETag(w, i.RV)
	writeJSON(w, http.StatusCreated, view(i))
}

func (s *Server) updateArgoCDInstance(w http.ResponseWriter, r *http.Request) {
	rv, ok := requireIfMatch(w, r)
	if !ok {
		return
	}
	cur, err := s.d.Store.GetArgoCDInstance(r.Context(), r.PathValue("i"))
	if err != nil {
		s.storeErr(w, r, err)
		return
	}
	v, ok := patch(w, r, view(cur), "name", "has_credentials", "created_at", "updated_at")
	if !ok {
		return
	}
	i := v.ArgoCDInstance
	i.TokenRef = cur.TokenRef
	if !checkArgoCD(w, i, cur.URL) {
		return
	}
	err = s.d.Store.InTx(r.Context(), func(tx *store.Tx) (err error) {
		if i, err = tx.UpdateArgoCDInstance(i, rv); err != nil {
			return err
		}
		return audit(tx, r, "update", "argocd_instance", i.Name, cur, i)
	})
	if err != nil {
		s.storeErr(w, r, err)
		return
	}
	SetETag(w, i.RV)
	writeJSON(w, http.StatusOK, view(i))
}

func (s *Server) deleteArgoCDInstance(w http.ResponseWriter, r *http.Request) {
	rv, ok := requireIfMatch(w, r)
	if !ok {
		return
	}
	name := r.PathValue("i")
	cur, err := s.d.Store.GetArgoCDInstance(r.Context(), name)
	if err != nil {
		s.storeErr(w, r, err)
		return
	}
	err = s.d.Store.InTx(r.Context(), func(tx *store.Tx) error {
		if err := tx.DeleteArgoCDInstance(name, rv); err != nil {
			return err
		}
		return audit(tx, r, "delete", "argocd_instance", name, cur, nil)
	})
	if err != nil {
		s.storeErr(w, r, err)
		return
	}
	if cur.TokenRef != "" {
		if err := s.d.Creds.Delete(r.Context(), cur.TokenRef); err != nil {
			s.log.Warn("could not delete ArgoCD token", "instance", name, "err", err)
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

// resetDeleteBreaker clears the delete breaker of an ArgoCD instance. The
// leader sees the row change on its next pass and empties its window.
func (s *Server) resetDeleteBreaker(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("i")
	cur, err := s.d.Store.GetArgoCDInstance(r.Context(), name)
	if err != nil {
		s.storeErr(w, r, err)
		return
	}
	var out store.ArgoCDInstance
	err = s.d.Store.InTx(r.Context(), func(tx *store.Tx) (err error) {
		if out, err = tx.ResetDeleteBreaker(name); err != nil {
			return err
		}
		return audit(tx, r, "reset-delete-breaker", "argocd_instance", name, cur, out)
	})
	if err != nil {
		s.storeErr(w, r, err)
		return
	}
	SetETag(w, out.RV)
	writeJSON(w, http.StatusOK, view(out))
}

// putArgoCDCredentials checks the token against ArgoCD, then stores it.
func (s *Server) putArgoCDCredentials(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Token string `json:"token"`
	}
	if !decode(w, r, &in) {
		return
	}
	if in.Token == "" {
		WriteProblem(w, http.StatusUnprocessableEntity, "", "token is required")
		return
	}
	cur, err := s.d.Store.GetArgoCDInstance(r.Context(), r.PathValue("i"))
	if err != nil {
		s.storeErr(w, r, err)
		return
	}
	c := s.d.NewArgoCD(adapter.ArgoCDInstance{Name: cur.Name, URL: cur.URL, Namespace: cur.Namespace, Token: in.Token})
	if _, err := c.Version(r.Context()); err != nil {
		WriteProblem(w, http.StatusUnprocessableEntity, "ArgoCD refused the token", err.Error())
		return
	}
	ref := registry.TokenRef(cur.Name)
	if err := s.d.Creds.Put(r.Context(), ref, []byte(in.Token)); err != nil {
		s.internal(w, r, err)
		return
	}
	err = s.d.Store.InTx(r.Context(), func(tx *store.Tx) error {
		if cur.TokenRef != ref {
			upd := cur
			upd.TokenRef = ref
			if _, err := tx.UpdateArgoCDInstance(upd, cur.RV); err != nil {
				return err
			}
		}
		return audit(tx, r, "set-credentials", "argocd_instance", cur.Name, nil, nil)
	})
	if err != nil {
		s.storeErr(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
