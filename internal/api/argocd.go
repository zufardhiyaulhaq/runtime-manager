package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/argocd"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/clusterlogin"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/onboard"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/registry"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/validate"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
	argoapi "github.com/zufardhiyaulhaq/runtime-manager/pkg/argocd"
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
	// The token was checked against the old url. A new one can be a mistake, or
	// the address of someone who wants to read the token.
	moved := !cur.SameURL(i.URL)
	if moved {
		i.TokenRef = ""
	}
	err = s.d.Store.InTx(r.Context(), func(tx *store.Tx) (err error) {
		if cur.RV != rv { // i was made from another row than the caller saw
			return store.ErrConflict
		}
		if i, err = tx.UpdateArgoCDInstance(i, rv); err != nil {
			return err
		}
		if moved {
			// Their records can be in another ArgoCD. An onboarding that runs now
			// cannot write its list again: see clusterlogin.MineOfOnboarding, and
			// neither can its offboard. The lists of other clusters stay: sameArgoCD
			// checks that these are here.
			if err := tx.ForgetOnboardingRecords(i.Name); err != nil {
				return err
			}
		}
		return audit(tx, r, "update", "argocd_instance", i.Name, cur, i)
	})
	if err != nil {
		s.storeErr(w, r, err)
		return
	}
	if moved {
		s.deleteToken(r.Context(), cur.Name, cur.TokenRef)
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
	s.deleteToken(r.Context(), name, cur.TokenRef)
	w.WriteHeader(http.StatusNoContent)
}

// tokenCleanup bounds the cleanup of a token after its call is decided.
const tokenCleanup = 10 * time.Second

// deleteToken deletes a stored token that no row uses any more. A failure is only
// logged: the token is encrypted, and nothing reads it. A caller that goes away
// does not stop it.
func (s *Server) deleteToken(ctx context.Context, instance, ref string) {
	if ref == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), tokenCleanup)
	defer cancel()
	if err := s.d.Creds.Delete(ctx, ref); err != nil {
		s.log.Warn("could not delete ArgoCD token", "instance", instance, "ref", ref, "err", err)
	}
}

// deleteUnusedToken deletes the token at ref after a save of the row that failed
// with err, unless the row uses it: a commit can work and its answer get lost.
func (s *Server) deleteUnusedToken(ctx context.Context, instance, ref string, err error) {
	if !errors.Is(err, store.ErrConflict) && !errors.Is(err, store.ErrNotFound) {
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), tokenCleanup)
		defer cancel()
		var now store.ArgoCDInstance
		// With the lock, this waits for a commit that still runs.
		rerr := s.d.Store.InTx(rctx, func(tx *store.Tx) (err error) {
			now, err = tx.ShareArgoCDInstance(instance)
			return err
		})
		switch {
		case rerr != nil && !errors.Is(rerr, store.ErrNotFound):
			s.log.Warn("an ArgoCD token may be left in the credential store: could not read whether the instance uses it", "instance", instance, "ref", ref, "err", rerr)
			return
		case rerr == nil && now.TokenRef == ref:
			return
		}
	}
	s.deleteToken(ctx, instance, ref)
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

// putArgoCDCredentials checks the token against ArgoCD, then stores it. The save
// needs the row that the check ran on, so a token is never stored for a url that
// it was not checked against: a change in between is 412.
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
	if !s.sameArgoCD(w, r, c) {
		return
	}
	ref := registry.NewTokenRef(cur.Name)
	if err := s.d.Creds.Put(r.Context(), ref, []byte(in.Token)); err != nil {
		s.deleteToken(r.Context(), cur.Name, ref) // it may be there all the same
		s.internal(w, r, err)
		return
	}
	err = s.d.Store.InTx(r.Context(), func(tx *store.Tx) error {
		upd := cur
		upd.TokenRef = ref
		if _, err := tx.UpdateArgoCDInstance(upd, cur.RV); err != nil {
			return err
		}
		return audit(tx, r, "set-credentials", "argocd_instance", cur.Name, nil, nil)
	})
	if err != nil {
		s.deleteUnusedToken(r.Context(), cur.Name, ref, err)
		s.storeErr(w, r, err)
		return
	}
	s.deleteToken(r.Context(), cur.Name, cur.TokenRef)
	w.WriteHeader(http.StatusNoContent)
}

// sameArgoCD checks that c talks to the ArgoCD that has the READY and OFFBOARDING
// clusters of its instance: one of them must have its record there. A record at
// store.InClusterServer proves nothing, whatever its name is: every ArgoCD can have
// one, for the cluster it runs in. There the cluster's project must be there too,
// with our label. In another ArgoCD everything looks gone, so an uninstall or an
// offboard would end SUCCEEDED and leave it all in the first one. When it returns
// false, it wrote the answer.
func (s *Server) sameArgoCD(w http.ResponseWriter, r *http.Request, c *argocd.Client) bool {
	name := c.Instance().Name
	live, err := s.d.Store.ClustersOf(r.Context(), name)
	if err != nil {
		s.storeErr(w, r, err)
		return false
	}
	live = slices.DeleteFunc(live, func(cl store.Cluster) bool {
		// One whose onboarding never finished proves nothing, as while it is
		// ONBOARDING: it may have no record, or one in a wrong ArgoCD.
		return cl.State != store.ClusterReady && (cl.State != store.ClusterOffboarding || cl.Unfinished)
	})
	if len(live) == 0 {
		return true
	}
	recs, err := c.ListClusters(r.Context(), "", "")
	if err != nil {
		WriteProblem(w, http.StatusBadGateway, "", "ArgoCD cluster records: "+err.Error())
		return false
	}
	local := "" // the cluster with a record at store.InClusterServer
	for _, cl := range live {
		for _, rec := range recs {
			if !isRecordOf(rec, cl) {
				continue
			}
			if clusterlogin.TrimServer(rec.Server) != store.InClusterServer {
				return true
			}
			local = cl.Name
		}
	}
	if local != "" {
		p, found, err := c.FindProject(r.Context(), onboard.ProjectName(local))
		if err != nil {
			WriteProblem(w, http.StatusBadGateway, "", "ArgoCD project: "+err.Error())
			return false
		}
		if found && onboard.ManagedByUs(p.Metadata) {
			return true
		}
	}
	WriteProblem(w, http.StatusConflict, "", otherArgoCD(name, live, recs, local))
	return false
}

// isRecordOf reports whether rec has the name of cl and a server of it.
func isRecordOf(rec argoapi.Cluster, cl store.Cluster) bool {
	server := clusterlogin.TrimServer(rec.Server)
	return rec.Name == cl.Name && (server == clusterlogin.TrimServer(cl.Endpoint.Server) || slices.Contains(cl.RecordServers, server))
}

// otherArgoCD is the answer when no record in recs proves that this is the ArgoCD
// of the clusters in live: what did not match, and what to do. local is the cluster
// with a record at store.InClusterServer and no project of ours, or "".
func otherArgoCD(instance string, live []store.Cluster, recs []argoapi.Cluster, local string) string {
	const shown = 3
	var looked []string
	for _, cl := range live[:min(len(live), shown)] {
		text := cl.Name + " at " + validate.ShownURL(clusterlogin.TrimServer(cl.Endpoint.Server))
		for _, rec := range recs {
			if rec.Name == cl.Name && !isRecordOf(rec, cl) {
				text += " (it is at " + validate.ShownURL(rec.Server) + ")"
				break
			}
		}
		looked = append(looked, text)
	}
	msg := fmt.Sprintf("this ArgoCD has no record of the clusters of instance %s: it looks like another ArgoCD; check the url. Nothing was stored. Looked for %s", instance, strings.Join(looked, ", "))
	if n := len(live) - shown; n > 0 {
		msg += fmt.Sprintf(" and %d more", n)
	}
	switch {
	case local != "":
		return msg + fmt.Sprintf(". Every ArgoCD can have a record at %s, so the record %s proves nothing, and there is no project %s with the label %s=%s. If this is the right ArgoCD, create that project with the label, then send this call again.",
			store.InClusterServer, local, onboard.ProjectName(local), onboard.LabelManagedBy, onboard.ManagedBy)
	case len(recs) == 0:
		msg += ". The token sees no cluster record. ArgoCD leaves out what a token may not read, so check that it has the permission clusters, get"
	default:
		msg += fmt.Sprintf(". The token sees only other records (%d). ArgoCD leaves out what a token may not read, so check its permission clusters, get", len(recs))
	}
	return msg + ". If this is the right ArgoCD and somebody deleted the records, register one of these clusters there again, with the same name and server, then send this call again."
}
