package api

import (
	"errors"
	"net/http"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"k8s.io/apimachinery/pkg/util/validation"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/instances"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
)

var nsLabel = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)

// reservedAnnotationPrefixes are annotation keys a namespace may not carry.
// ArgoCD and Helm read hook annotations and hook delete policies from them,
// and a hook deletion removes the namespace with every workload in it. The
// chart drops these keys too.
var reservedAnnotationPrefixes = []string{"argocd.argoproj.io/", "helm.sh/"}

// namespaceReq is the body of PUT .../namespaces/{ns}.
type namespaceReq struct {
	Labels      map[string]string `json:"labels"`
	Annotations map[string]string `json:"annotations"`
}

func (s *Server) listNamespaces(w http.ResponseWriter, r *http.Request) {
	p, ok := page(w, r)
	if !ok {
		return
	}
	items, next, err := s.d.Store.ListNamespaces(r.Context(), r.PathValue("c"), p)
	if err != nil {
		s.storeErr(w, r, err)
		return
	}
	writeList(w, items, next)
}

func (s *Server) getNamespace(w http.ResponseWriter, r *http.Request) {
	n, err := s.d.Store.GetNamespace(r.Context(), r.PathValue("c"), r.PathValue("ns"))
	if err != nil {
		s.storeErr(w, r, err)
		return
	}
	SetETag(w, n.RV)
	writeJSON(w, http.StatusOK, n)
}

// clusterReadyTx checks, inside the write's transaction, that the cluster is
// READY and holds a share lock on its row until the write commits, so a write
// cannot race the start of an offboard. It writes the problem and returns
// false when the cluster is missing or not READY.
func (s *Server) clusterReadyTx(w http.ResponseWriter, r *http.Request, tx *store.Tx, cluster string) (bool, error) {
	state, err := tx.ClusterState(cluster)
	switch {
	case errors.Is(err, store.ErrNotFound):
		WriteProblem(w, http.StatusNotFound, "", "cluster "+cluster+" does not exist")
		return false, nil
	case err != nil:
		return false, err
	case state != store.ClusterReady:
		WriteProblem(w, http.StatusConflict, "", "cluster "+cluster+" is "+state+", not READY")
		return false, nil
	}
	return true, nil
}

func (s *Server) putNamespace(w http.ResponseWriter, r *http.Request) {
	cluster, name := r.PathValue("c"), r.PathValue("ns")
	var req namespaceReq
	if !decode(w, r, &req) {
		return
	}
	rv, present, err := IfMatch(r)
	if err != nil {
		WriteProblem(w, http.StatusBadRequest, "", err.Error())
		return
	}
	if len(name) > 63 || !nsLabel.MatchString(name) {
		WriteProblem(w, http.StatusUnprocessableEntity, "", "namespace name "+name+" must be a DNS label")
		return
	}
	for key := range req.Annotations {
		for _, prefix := range reservedAnnotationPrefixes {
			if strings.HasPrefix(key, prefix) {
				WriteProblem(w, http.StatusUnprocessableEntity, "", "annotation "+key+" is reserved: keys under "+strings.Join(reservedAnnotationPrefixes, " and ")+" can make ArgoCD or Helm delete the namespace")
				return
			}
		}
	}
	// One bad key or value would break the sync of every namespace of the
	// cluster (they share one Application), so the syntax is checked here.
	if msg := metadataProblem(req.Labels, req.Annotations); msg != "" {
		WriteProblem(w, http.StatusUnprocessableEntity, "", msg)
		return
	}
	cur, err := s.d.Store.GetNamespace(r.Context(), cluster, name)
	exists := err == nil
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		s.storeErr(w, r, err)
		return
	}
	// The catalog check comes first so the caller learns what to add.
	if _, err := s.d.Store.GetDefaultVersion(r.Context(), instances.NamespacesAddon); errors.Is(err, store.ErrNotFound) {
		WriteProblem(w, http.StatusUnprocessableEntity, "", "add addon "+instances.NamespacesAddon+" to the catalog, with a default version")
		return
	} else if err != nil {
		s.storeErr(w, r, err)
		return
	}
	switch {
	case exists && !present:
		WriteProblem(w, http.StatusPreconditionRequired, "", "namespace "+name+" exists; send If-Match with its ETag")
		return
	case exists && rv != cur.RV, !exists && present:
		s.storeErr(w, r, store.ErrConflict)
		return
	}
	next := store.Namespace{Cluster: cluster, Name: name, Labels: req.Labels, Annotations: req.Annotations, Desired: true}
	if next.Labels == nil {
		next.Labels = map[string]string{}
	}
	if next.Annotations == nil {
		next.Annotations = map[string]string{}
	}
	if exists && cur.Desired && reflect.DeepEqual(cur.Labels, next.Labels) && reflect.DeepEqual(cur.Annotations, next.Annotations) {
		SetETag(w, cur.RV)
		writeJSON(w, http.StatusOK, cur)
		return
	}
	var out store.Namespace
	var refused bool
	err = s.d.Store.InTx(r.Context(), func(tx *store.Tx) error {
		ok, err := s.clusterReadyTx(w, r, tx, cluster)
		if err != nil || !ok {
			refused = !ok
			return err
		}
		var before any
		if exists {
			locked, err := tx.GetNamespaceForUpdate(cluster, name)
			if err != nil || locked.RV != cur.RV {
				if err == nil || errors.Is(err, store.ErrNotFound) {
					err = store.ErrConflict
				}
				return err
			}
			next.RV = locked.RV
			before = locked
		}
		if out, err = tx.PutNamespace(next); err != nil {
			return err
		}
		action := "create"
		if exists {
			action = "update"
		}
		return audit(tx, r, action, "namespace", cluster+"/"+name, before, out)
	})
	if refused {
		return
	}
	if err != nil {
		s.storeErr(w, r, err)
		return
	}
	SetETag(w, out.RV)
	status := http.StatusOK
	if !exists {
		status = http.StatusCreated
	}
	writeJSON(w, status, out)
}

// deleteNamespace stops managing a namespace: desired becomes false and the
// row stays. The namespace itself stays on the cluster.
func (s *Server) deleteNamespace(w http.ResponseWriter, r *http.Request) {
	cluster, name := r.PathValue("c"), r.PathValue("ns")
	rv, ok := requireIfMatch(w, r)
	if !ok {
		return
	}
	cur, err := s.d.Store.GetNamespace(r.Context(), cluster, name)
	if err != nil {
		s.storeErr(w, r, err)
		return
	}
	if cur.RV != rv {
		s.storeErr(w, r, store.ErrConflict)
		return
	}
	var refused bool
	err = s.d.Store.InTx(r.Context(), func(tx *store.Tx) error {
		ok, err := s.clusterReadyTx(w, r, tx, cluster)
		if err != nil || !ok {
			refused = !ok
			return err
		}
		locked, err := tx.GetNamespaceForUpdate(cluster, name)
		if err != nil {
			return err
		}
		if locked.RV != cur.RV {
			return store.ErrConflict
		}
		if !locked.Desired {
			return nil // already unmanaged
		}
		next := locked
		next.Desired = false
		after, err := tx.PutNamespace(next)
		if err != nil {
			return err
		}
		return audit(tx, r, "delete", "namespace", cluster+"/"+name, locked, after)
	})
	if refused {
		return
	}
	if err != nil {
		s.storeErr(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// metadataProblem checks label keys and values and annotation keys as
// Kubernetes does. It returns "" when they are valid.
func metadataProblem(labels, annotations map[string]string) string {
	for _, k := range sortedKeys(labels) {
		if errs := validation.IsQualifiedName(k); len(errs) > 0 {
			return "label key " + strconv.Quote(k) + " is not valid: " + strings.Join(errs, "; ")
		}
		if errs := validation.IsValidLabelValue(labels[k]); len(errs) > 0 {
			return "value of label " + strconv.Quote(k) + " is not valid: " + strings.Join(errs, "; ")
		}
	}
	for _, k := range sortedKeys(annotations) {
		if errs := validation.IsQualifiedName(k); len(errs) > 0 {
			return "annotation key " + strconv.Quote(k) + " is not valid: " + strings.Join(errs, "; ")
		}
	}
	return ""
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
