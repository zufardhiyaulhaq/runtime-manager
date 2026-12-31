package api

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net/http"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/catalog"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/config"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
)

// The limits of interval_seconds.
const (
	minSourceInterval     = 60
	maxSourceInterval     = 86400
	defaultSourceInterval = 300
)

// listCatalogSources lists the catalog sources of the config and of the API, with
// the result of the last sync of each.
func (s *Server) listCatalogSources(w http.ResponseWriter, r *http.Request) {
	items := []catalog.Status{}
	if s.d.Catalog != nil {
		var err error
		if items, err = s.d.Catalog.Statuses(r.Context()); err != nil {
			s.storeErr(w, r, err)
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

// syncCatalogSource asks the leader to sync a catalog source soon. It needs no
// login (a git webhook or the service of an http source calls it), so it does 2
// small things only: it looks the source up, and sends one NOTIFY for a source
// that is there. It does not read the body. The content always comes from the
// source itself, and the leader runs at most one sync per source every 10 s, so
// many calls cost no more than one.
func (s *Server) syncCatalogSource(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("s")
	var found bool
	if s.d.Catalog != nil {
		var err error
		if found, err = s.d.Catalog.Has(r.Context(), name); err != nil {
			s.storeErr(w, r, err)
			return
		}
	}
	if !found {
		WriteProblem(w, http.StatusNotFound, "", "no catalog source "+name)
		return
	}
	if err := s.d.Store.Notify(r.Context(), catalog.SyncPayload(name)); err != nil {
		s.storeErr(w, r, err)
		return
	}
	w.WriteHeader(http.StatusAccepted)
}

// auditSource is a source in the audit log. It says whether there is a token, and
// never which one.
type auditSource struct {
	store.CatalogSource
	HasToken bool `json:"has_token"`
	NewToken bool `json:"new_token,omitempty"`
}

func (s *Server) getCatalogSource(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("s")
	row, err := s.d.Store.GetCatalogSource(r.Context(), name)
	if err == nil {
		s.writeSource(w, r, http.StatusOK, row)
		return
	}
	if !errors.Is(err, store.ErrNotFound) {
		s.storeErr(w, r, err)
		return
	}
	if s.d.Catalog != nil {
		all, err := s.d.Catalog.Statuses(r.Context())
		if err != nil {
			s.storeErr(w, r, err)
			return
		}
		for _, st := range all {
			if st.Name == name {
				writeJSON(w, http.StatusOK, st) // no ETag: it cannot change here
				return
			}
		}
	}
	WriteProblem(w, http.StatusNotFound, "", "no catalog source "+name)
}

// writeSource answers with a source of the API and the result of its last sync.
// After a write the source is saved, so a result that cannot be read is left out.
func (s *Server) writeSource(w http.ResponseWriter, r *http.Request, code int, row store.CatalogSource) {
	last, err := s.d.Store.GetSyncStatus(r.Context(), store.SyncCatalog, row.Name)
	if err != nil && r.Method == http.MethodGet {
		s.storeErr(w, r, err)
		return
	}
	if err != nil {
		s.log.Warn("cannot read the last sync of a catalog source", "source", row.Name, "err", err)
		last = store.SyncStatus{Kind: store.SyncCatalog, Name: row.Name}
	}
	SetETag(w, row.RV)
	writeJSON(w, code, s.d.Catalog.StatusOf(row, map[string]store.SyncStatus{row.Name: last}))
}

// checkSource applies the rules of a source and cleans c.
func checkSource(w http.ResponseWriter, c *store.CatalogSource, token string) bool {
	spec := catalog.Spec{Name: c.Name, Type: c.Type, URL: c.URL, Branch: c.Branch, Path: c.Path, Token: token}
	if err := spec.Check(); err != nil {
		WriteProblem(w, http.StatusUnprocessableEntity, "", err.Error())
		return false
	}
	if c.IntervalSeconds < minSourceInterval || c.IntervalSeconds > maxSourceInterval {
		WriteProblem(w, http.StatusUnprocessableEntity, "", fmt.Sprintf("interval_seconds must be %d to %d", minSourceInterval, maxSourceInterval))
		return false
	}
	c.URL, c.Branch, c.Path = spec.URL, spec.Branch, spec.Path
	return true
}

func inConfigProblem(w http.ResponseWriter, name string) {
	WriteProblem(w, http.StatusConflict, "", "source "+name+" is set in the server config; change it there")
}

func (s *Server) createCatalogSource(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name            string `json:"name"`
		Type            string `json:"type"`
		URL             string `json:"url"`
		Branch          string `json:"branch"`
		Path            string `json:"path"`
		IntervalSeconds *int   `json:"interval_seconds"`
		Token           string `json:"token"`
	}
	if !decode(w, r, &in) || !validName(w, "catalog source name", in.Name) {
		return
	}
	if config.Reserved(in.Name) {
		WriteProblem(w, http.StatusUnprocessableEntity, "", fmt.Sprintf("catalog source name %q is reserved", in.Name))
		return
	}
	if s.d.Catalog.InConfig(in.Name) {
		inConfigProblem(w, in.Name)
		return
	}
	c := store.CatalogSource{Name: in.Name, Type: in.Type, URL: in.URL, Branch: in.Branch, Path: in.Path, IntervalSeconds: defaultSourceInterval}
	if in.IntervalSeconds != nil {
		c.IntervalSeconds = *in.IntervalSeconds
	}
	if !checkSource(w, &c, in.Token) {
		return
	}
	row, err := s.saveSource(r.Context(), c, in.Token, func(tx *store.Tx, c store.CatalogSource) (store.CatalogSource, error) {
		c, err := tx.CreateCatalogSource(c)
		if err != nil {
			return c, err
		}
		// A result with this name is of a source that is gone.
		if err := tx.DeleteSyncStatus(store.SyncCatalog, c.Name); err != nil {
			return c, err
		}
		return c, audit(tx, r, "create", "catalog_source", c.Name, nil, auditSource{CatalogSource: c, HasToken: c.TokenRef != ""})
	})
	if err != nil {
		s.storeErr(w, r, err)
		return
	}
	s.writeSource(w, r, http.StatusCreated, row)
}

func (s *Server) updateCatalogSource(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("s")
	if s.d.Catalog.InConfig(name) {
		inConfigProblem(w, name)
		return
	}
	rv, ok := requireIfMatch(w, r)
	if !ok {
		return
	}
	cur, err := s.d.Store.GetCatalogSource(r.Context(), name)
	if err != nil {
		s.storeErr(w, r, err)
		return
	}
	// A token that is not in the body, or null, is no change; "" removes it.
	type view struct {
		Name            string  `json:"name"`
		Type            string  `json:"type"`
		URL             string  `json:"url"`
		Branch          string  `json:"branch"`
		Path            string  `json:"path"`
		IntervalSeconds int     `json:"interval_seconds"`
		Token           *string `json:"token"`
	}
	in, ok := patch(w, r, view{cur.Name, cur.Type, cur.URL, cur.Branch, cur.Path, cur.IntervalSeconds, nil}, "name", "type")
	if !ok {
		return
	}
	if cur.RV != rv { // in was made from another row than the caller saw
		s.storeErr(w, r, store.ErrConflict)
		return
	}
	c, token := cur, ""
	c.URL, c.Branch, c.Path, c.IntervalSeconds = in.URL, in.Branch, in.Path, in.IntervalSeconds
	if in.Token != nil {
		token = *in.Token
	}
	if !checkSource(w, &c, token) {
		return
	}
	// The stored token is for the old URL. A new one can be the address of someone
	// who wants to read it.
	if in.Token != nil || c.URL != cur.URL {
		c.TokenRef = ""
	}
	row, err := s.saveSource(r.Context(), c, token, func(tx *store.Tx, c store.CatalogSource) (store.CatalogSource, error) {
		c, err := tx.UpdateCatalogSource(c, rv)
		if err != nil {
			return c, err
		}
		return c, audit(tx, r, "update", "catalog_source", name, auditSource{CatalogSource: cur, HasToken: cur.TokenRef != ""},
			auditSource{CatalogSource: c, HasToken: c.TokenRef != "", NewToken: token != ""})
	})
	if err != nil {
		s.storeErr(w, r, err)
		return
	}
	if row.TokenRef != cur.TokenRef {
		s.deleteSourceToken(r.Context(), name, cur.TokenRef)
	}
	s.writeSource(w, r, http.StatusOK, row)
}

// saveSource stores token, when there is one, under a new ref, and then writes the
// row with write. When the row is not written, the new token is deleted.
func (s *Server) saveSource(ctx context.Context, c store.CatalogSource, token string, write func(*store.Tx, store.CatalogSource) (store.CatalogSource, error)) (store.CatalogSource, error) {
	ref := ""
	if token != "" {
		ref = "db://catalog-source/" + c.Name + "/token/" + rand.Text()
		if err := s.d.Creds.Put(ctx, ref, []byte(token)); err != nil {
			s.deleteSourceToken(ctx, c.Name, ref) // it may be stored all the same
			return c, fmt.Errorf("store the token: %w", err)
		}
		c.TokenRef = ref
	}
	var row store.CatalogSource
	written := false // the transaction got to its commit
	err := s.d.Store.InTx(ctx, func(tx *store.Tx) (err error) {
		if row, err = write(tx, c); err != nil {
			return err
		}
		written = true
		return nil
	})
	if err == nil || ref == "" {
		return row, err
	}
	if written {
		// The commit failed, but the database may have done it. Only a row that
		// is there without this ref proves that nothing needs the token.
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), tokenCleanup)
		defer cancel()
		if now, rerr := s.d.Store.GetCatalogSource(rctx, c.Name); rerr != nil || now.TokenRef == ref {
			s.log.Warn("a token of a catalog source may be left in the credential store", "source", c.Name, "ref", ref, "err", err)
			return row, err
		}
	}
	s.deleteSourceToken(ctx, c.Name, ref)
	return row, err
}

// deleteSourceToken deletes a stored token that no row uses any more. A failure is
// only logged: the token is encrypted, and nothing reads it.
func (s *Server) deleteSourceToken(ctx context.Context, source, ref string) {
	if ref == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), tokenCleanup)
	defer cancel()
	if err := s.d.Creds.Delete(ctx, ref); err != nil {
		s.log.Warn("could not delete the token of a catalog source", "source", source, "ref", ref, "err", err)
	}
}

// deleteCatalogSource deletes a source of the API, also a hidden one. Its addons
// stay, and the API may change them from then on.
func (s *Server) deleteCatalogSource(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("s")
	cur, err := s.d.Store.GetCatalogSource(r.Context(), name)
	if errors.Is(err, store.ErrNotFound) && s.d.Catalog.InConfig(name) {
		inConfigProblem(w, name)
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
		if cur.RV != rv {
			return store.ErrConflict
		}
		if err := tx.DeleteCatalogSource(name, rv); err != nil {
			return err
		}
		if !s.d.Catalog.InConfig(name) { // else the result is of the config source
			if err := tx.DeleteSyncStatus(store.SyncCatalog, name); err != nil {
				return err
			}
		}
		return audit(tx, r, "delete", "catalog_source", name, auditSource{CatalogSource: cur, HasToken: cur.TokenRef != ""}, nil)
	})
	if err != nil {
		s.storeErr(w, r, err)
		return
	}
	s.deleteSourceToken(r.Context(), name, cur.TokenRef)
	w.WriteHeader(http.StatusNoContent)
}

// testCatalogSource reads a source and reports what it holds. It saves nothing.
func (s *Server) testCatalogSource(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name   string  `json:"name"`
		Type   string  `json:"type"`
		URL    string  `json:"url"`
		Branch string  `json:"branch"`
		Path   string  `json:"path"`
		Token  *string `json:"token"`
	}
	if !decode(w, r, &in) || (in.Name != "" && !validName(w, "catalog source name", in.Name)) {
		return
	}
	spec := catalog.Spec{Name: cmp.Or(in.Name, "new"), Type: in.Type, URL: in.URL, Branch: in.Branch, Path: in.Path}
	if in.Token != nil {
		spec.Token = *in.Token
	}
	if err := spec.Check(); err != nil {
		WriteProblem(w, http.StatusUnprocessableEntity, "", err.Error())
		return
	}
	if in.Token == nil && in.Name != "" {
		cur, err := s.d.Store.GetCatalogSource(r.Context(), in.Name)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			s.storeErr(w, r, err)
			return
		}
		// The stored token goes only to the URL it was stored for.
		if err == nil && cur.TokenRef != "" && cur.URL == spec.URL && cur.Type == spec.Type {
			token, err := s.d.Creds.Get(r.Context(), cur.TokenRef)
			if err != nil {
				s.log.Warn("cannot read the token of a catalog source", "source", in.Name, "err", err)
				WriteProblem(w, http.StatusUnprocessableEntity, "", "cannot read the stored token; enter it again")
				return
			}
			spec.Token = string(token)
		}
	}
	res, err := s.d.Catalog.Test(r.Context(), in.Name, spec)
	var unreadable *catalog.UnreadableError
	switch {
	case errors.Is(err, catalog.ErrTestBusy):
		WriteProblem(w, http.StatusTooManyRequests, "", err.Error())
	case errors.As(err, &unreadable):
		WriteProblem(w, http.StatusUnprocessableEntity, "The source cannot be read", err.Error())
	case err != nil:
		s.storeErr(w, r, err)
	default:
		writeJSON(w, http.StatusOK, res)
	}
}
