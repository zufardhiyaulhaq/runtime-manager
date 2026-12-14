package api

import (
	"errors"
	"net/http"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/instances"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
)

func (s *Server) instErr(w http.ResponseWriter, r *http.Request, err error) {
	var ie *instances.Error
	if errors.As(err, &ie) {
		WriteProblem(w, ie.Status, "", ie.Msg)
		return
	}
	s.storeErr(w, r, err)
}

func (s *Server) listInstances(w http.ResponseWriter, r *http.Request) {
	p, ok := page(w, r)
	if !ok {
		return
	}
	items, next, err := s.d.Store.ListInstances(r.Context(), r.PathValue("c"), p)
	if err != nil {
		s.storeErr(w, r, err)
		return
	}
	writeList(w, items, next)
}

func (s *Server) getInstance(w http.ResponseWriter, r *http.Request) {
	i, err := s.d.Store.GetInstance(r.Context(), r.PathValue("c"), r.PathValue("n"))
	if err != nil {
		s.storeErr(w, r, err)
		return
	}
	SetETag(w, i.RV)
	writeJSON(w, http.StatusOK, i)
}

func (s *Server) putInstance(w http.ResponseWriter, r *http.Request) {
	var req instances.PutRequest
	if !decode(w, r, &req) {
		return
	}
	rv, present, err := IfMatch(r)
	if err != nil {
		WriteProblem(w, http.StatusBadRequest, "", err.Error())
		return
	}
	var ifMatch *int64
	if present {
		ifMatch = &rv
	}
	inst, op, created, err := s.d.Instances.Put(r.Context(), PrincipalFrom(r.Context()), r.PathValue("c"), r.PathValue("n"), req, ifMatch, instances.PutOptions{})
	if err != nil {
		s.instErr(w, r, err)
		return
	}
	if op != nil && op.State == store.OpWaitingApproval {
		writeWaiting(w, inst, op)
		return
	}
	SetETag(w, inst.RV)
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	writeJSON(w, status, struct {
		Instance  store.Instance   `json:"instance"`
		Operation *store.Operation `json:"operation"`
	}{inst, op})
}

func (s *Server) deleteInstance(w http.ResponseWriter, r *http.Request) {
	rv, ok := requireIfMatch(w, r)
	if !ok {
		return
	}
	inst, op, err := s.d.Instances.Delete(r.Context(), PrincipalFrom(r.Context()), r.PathValue("c"), r.PathValue("n"), rv)
	if err != nil {
		s.instErr(w, r, err)
		return
	}
	if op != nil && op.State == store.OpWaitingApproval {
		writeWaiting(w, inst, op)
		return
	}
	writeJSON(w, http.StatusAccepted, op)
}

// writeWaiting answers a write that waits for approval: 202 with the
// Operation and the current row, unchanged. The row is left out when there
// is none yet (a new install).
func writeWaiting(w http.ResponseWriter, inst store.Instance, op *store.Operation) {
	body := struct {
		Instance  *store.Instance  `json:"instance,omitempty"`
		Operation *store.Operation `json:"operation"`
	}{Operation: op}
	if inst.Instance != "" {
		SetETag(w, inst.RV)
		body.Instance = &inst
	}
	writeJSON(w, http.StatusAccepted, body)
}

// importInstance records an addon another tool installed: 201 for a new
// row, 200 over an IMPORTED or fully uninstalled row.
func (s *Server) importInstance(w http.ResponseWriter, r *http.Request) {
	var req instances.ImportRequest
	if !decode(w, r, &req) {
		return
	}
	rv, present, err := IfMatch(r)
	if err != nil {
		WriteProblem(w, http.StatusBadRequest, "", err.Error())
		return
	}
	var ifMatch *int64
	if present {
		ifMatch = &rv
	}
	inst, created, err := s.d.Instances.Import(r.Context(), PrincipalFrom(r.Context()), r.PathValue("c"), r.PathValue("n"), req, ifMatch)
	if err != nil {
		s.instErr(w, r, err)
		return
	}
	SetETag(w, inst.RV)
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	writeJSON(w, status, inst)
}

// adoptInstance starts the takeover of an IMPORTED instance: 202 with the
// adopt Operation, RUNNING or WAITING_APPROVAL. The body is optional.
func (s *Server) adoptInstance(w http.ResponseWriter, r *http.Request) {
	rv, ok := requireIfMatch(w, r)
	if !ok {
		return
	}
	var req instances.AdoptRequest
	if !decodeOptional(w, r, &req) {
		return
	}
	op, err := s.d.Instances.Adopt(r.Context(), PrincipalFrom(r.Context()), r.PathValue("c"), r.PathValue("n"), rv, req)
	if err != nil {
		s.instErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusAccepted, struct {
		Operation *store.Operation `json:"operation"`
	}{op})
}

// previewInstance answers what a write would do and writes nothing. With
// allow_invalid=true, values that do not match the schema are no refusal.
func (s *Server) previewInstance(w http.ResponseWriter, r *http.Request) {
	allowInvalid, ok := boolQuery(w, r, "allow_invalid")
	if !ok {
		return
	}
	var req instances.PutRequest
	if !decode(w, r, &req) {
		return
	}
	pv, err := s.d.Instances.Preview(r.Context(), PrincipalFrom(r.Context()), r.PathValue("c"), r.PathValue("n"), req, instances.PreviewOptions{AllowInvalid: allowInvalid})
	if err != nil {
		s.instErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, pv)
}

func (s *Server) listOperations(w http.ResponseWriter, r *http.Request) {
	p, ok := page(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	items, next, err := s.d.Store.ListOperations(r.Context(), store.OperationFilter{Cluster: q.Get("cluster"), State: q.Get("state")}, p)
	if err != nil {
		s.storeErr(w, r, err)
		return
	}
	writeList(w, items, next)
}

func (s *Server) getOperation(w http.ResponseWriter, r *http.Request) {
	id, ok := opID(w, r)
	if !ok {
		return
	}
	o, err := s.d.Store.GetOperation(r.Context(), id)
	if err != nil {
		s.storeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, o)
}
