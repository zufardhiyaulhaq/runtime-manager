package api

import (
	"cmp"
	"errors"
	"fmt"
	"net/http"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/config"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/eventsink"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
)

// sinkSecrets is how an event webhook has its secret.
var sinkSecrets = tokenRows[store.EventSink]{
	what: "event webhook", prefix: "db://event-sink/",
	name: func(e store.EventSink) string { return e.Name },
	ref:  func(e *store.EventSink) *string { return &e.SecretRef },
	get:  (*store.Store).GetEventSink,
}

// auditEventSink is an event webhook in the audit log. It says when the secret is new,
// and never which one.
type auditEventSink struct {
	store.EventSink
	NewSecret bool `json:"new_secret,omitempty"`
}

// listEventSinks lists the sinks of the config and of the API, with what was sent to
// each.
func (s *Server) listEventSinks(w http.ResponseWriter, r *http.Request) {
	items, err := s.d.Events.Statuses(r.Context())
	if err != nil {
		s.storeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) getEventSink(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("s")
	row, err := s.d.Store.GetEventSink(r.Context(), name)
	if err == nil {
		s.writeEventSink(w, r, http.StatusOK, row)
		return
	}
	if !errors.Is(err, store.ErrNotFound) {
		s.storeErr(w, r, err)
		return
	}
	all, err := s.d.Events.Statuses(r.Context())
	if err != nil {
		s.storeErr(w, r, err)
		return
	}
	for _, st := range all {
		if st.Name == name && st.ManagedIn == "config" {
			writeJSON(w, http.StatusOK, st) // no ETag: it cannot change here
			return
		}
	}
	WriteProblem(w, http.StatusNotFound, "", "no event sink "+name)
}

// writeEventSink answers with a webhook of the API and what was sent to it. After a
// write it is saved, so what cannot be read is left out.
func (s *Server) writeEventSink(w http.ResponseWriter, r *http.Request, code int, row store.EventSink) {
	stats, err := s.d.Store.SinkStats(r.Context())
	if err != nil && r.Method == http.MethodGet {
		s.storeErr(w, r, err)
		return
	}
	if err != nil {
		s.log.Warn("cannot read what was sent to an event webhook", "sink", row.Name, "err", err)
	}
	SetETag(w, row.RV)
	writeJSON(w, code, s.d.Events.StatusOf(row, stats[row.Name]))
}

// checkEventSink applies the rules of a webhook and cleans e.
func checkEventSink(w http.ResponseWriter, e *store.EventSink, secret string) bool {
	spec := eventsink.Spec{Name: e.Name, URL: e.URL, Secret: secret, Types: e.Types}
	if err := spec.Check(); err != nil {
		WriteProblem(w, http.StatusUnprocessableEntity, "", err.Error())
		return false
	}
	e.URL = spec.URL
	return true
}

func secretRequired(w http.ResponseWriter) {
	WriteProblem(w, http.StatusUnprocessableEntity, "", "secret is required; it signs each event")
}

func (s *Server) createEventSink(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name   string   `json:"name"`
		URL    string   `json:"url"`
		Types  []string `json:"types"`
		Secret string   `json:"secret"`
	}
	if !decode(w, r, &in) || !validName(w, "event sink name", in.Name) {
		return
	}
	if config.Reserved(in.Name) {
		WriteProblem(w, http.StatusUnprocessableEntity, "", fmt.Sprintf("event sink name %q is reserved", in.Name))
		return
	}
	if s.d.Events.InConfig(in.Name) {
		inConfigProblem(w, "event sink", in.Name)
		return
	}
	e := store.EventSink{Name: in.Name, URL: in.URL, Types: in.Types}
	if !checkEventSink(w, &e, in.Secret) {
		return
	}
	if in.Secret == "" {
		secretRequired(w)
		return
	}
	row, err := saveTokenRow(r.Context(), s, sinkSecrets, e, in.Secret, func(tx *store.Tx, e store.EventSink) (store.EventSink, error) {
		e, err := tx.CreateEventSink(e)
		if err != nil {
			return e, err
		}
		// A delivery with this name is of a sink that is gone.
		if err := tx.DeleteDeliveries(e.Name); err != nil {
			return e, err
		}
		return e, audit(tx, r, "create", "event_sink", e.Name, nil, auditEventSink{EventSink: e})
	})
	if err != nil {
		s.storeErr(w, r, err)
		return
	}
	s.writeEventSink(w, r, http.StatusCreated, row)
}

func (s *Server) updateEventSink(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("s")
	if s.d.Events.InConfig(name) {
		inConfigProblem(w, "event sink", name)
		return
	}
	rv, ok := requireIfMatch(w, r)
	if !ok {
		return
	}
	cur, err := s.d.Store.GetEventSink(r.Context(), name)
	if err != nil {
		s.storeErr(w, r, err)
		return
	}
	// A secret that is not in the body, or null, is no change.
	type view struct {
		Name   string   `json:"name"`
		URL    string   `json:"url"`
		Types  []string `json:"types"`
		Secret *string  `json:"secret"`
	}
	in, ok := patch(w, r, view{cur.Name, cur.URL, cur.Types, nil}, "name")
	if !ok {
		return
	}
	if cur.RV != rv { // in was made from another row than the caller saw
		s.storeErr(w, r, store.ErrConflict)
		return
	}
	e, secret := cur, ""
	e.URL, e.Types = in.URL, in.Types
	if in.Secret != nil {
		if secret = *in.Secret; secret == "" {
			secretRequired(w)
			return
		}
	}
	if !checkEventSink(w, &e, secret) {
		return
	}
	// A new URL keeps the secret. It is never sent, only a signature made with it.
	row, err := saveTokenRow(r.Context(), s, sinkSecrets, e, secret, func(tx *store.Tx, e store.EventSink) (store.EventSink, error) {
		e, err := tx.UpdateEventSink(e, rv)
		if err != nil {
			return e, err
		}
		return e, audit(tx, r, "update", "event_sink", name, auditEventSink{EventSink: cur}, auditEventSink{EventSink: e, NewSecret: secret != ""})
	})
	if err != nil {
		s.storeErr(w, r, err)
		return
	}
	if row.SecretRef != cur.SecretRef {
		deleteRowToken(r.Context(), s, sinkSecrets, name, cur.SecretRef)
	}
	s.writeEventSink(w, r, http.StatusOK, row)
}

// deleteEventSink deletes a webhook of the API, also a hidden one, and its events that
// were not sent.
func (s *Server) deleteEventSink(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("s")
	cur, err := s.d.Store.GetEventSink(r.Context(), name)
	if errors.Is(err, store.ErrNotFound) && s.d.Events.InConfig(name) {
		inConfigProblem(w, "event sink", name)
		return
	}
	if err != nil {
		s.storeErr(w, r, err)
		return
	}
	rv, ok := requireIfMatch(w, r)
	if !ok {
		return
	}
	err = s.d.Store.InTx(r.Context(), func(tx *store.Tx) error {
		if err := tx.DeleteEventSink(name, rv); err != nil {
			return err
		}
		if !s.d.Events.InConfig(name) { // else the deliveries are of the config sink
			if err := tx.DeleteDeliveries(name); err != nil {
				return err
			}
		}
		return audit(tx, r, "delete", "event_sink", name, auditEventSink{EventSink: cur}, nil)
	})
	if err != nil {
		s.storeErr(w, r, err)
		return
	}
	deleteRowToken(r.Context(), s, sinkSecrets, name, cur.SecretRef)
	w.WriteHeader(http.StatusNoContent)
}

// testEventSink sends one test event to a webhook. It saves nothing.
func (s *Server) testEventSink(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name   string  `json:"name"`
		URL    string  `json:"url"`
		Secret *string `json:"secret"`
	}
	if !decode(w, r, &in) || (in.Name != "" && !validName(w, "event sink name", in.Name)) {
		return
	}
	spec := eventsink.Spec{Name: cmp.Or(in.Name, "new"), URL: in.URL}
	if in.Secret != nil {
		spec.Secret = *in.Secret
	}
	if err := spec.Check(); err != nil {
		WriteProblem(w, http.StatusUnprocessableEntity, "", err.Error())
		return
	}
	if in.Secret == nil && in.Name != "" {
		cur, err := s.d.Store.GetEventSink(r.Context(), in.Name)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			s.storeErr(w, r, err)
			return
		}
		if err == nil {
			secret, err := s.d.Creds.Get(r.Context(), cur.SecretRef)
			if err != nil {
				s.log.Warn("cannot read the secret of an event webhook", "sink", in.Name, "err", err)
				WriteProblem(w, http.StatusUnprocessableEntity, "", "cannot read the stored secret; enter it again")
				return
			}
			spec.Secret = string(secret)
		}
	}
	if spec.Secret == "" {
		secretRequired(w)
		return
	}
	res, err := s.d.Events.Test(r.Context(), spec)
	var refused *eventsink.NotTakenError
	switch {
	case errors.Is(err, eventsink.ErrTestBusy):
		WriteProblem(w, http.StatusTooManyRequests, "", err.Error())
	case errors.As(err, &refused):
		WriteProblem(w, http.StatusUnprocessableEntity, "The service did not take the test event", err.Error())
	case err != nil:
		s.storeErr(w, r, err)
	default:
		writeJSON(w, http.StatusOK, res)
	}
}
