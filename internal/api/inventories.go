package api

import (
	"cmp"
	"errors"
	"fmt"
	"net/http"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/config"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/inventory"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
)

// defaultInventoryInterval is the interval_seconds of an inventory.
const defaultInventoryInterval = 3600

// inventoryTokens is how an inventory has its token.
var inventoryTokens = tokenRows[store.Inventory]{
	what: "inventory", prefix: "db://inventory/",
	name: func(i store.Inventory) string { return i.Name },
	ref:  func(i *store.Inventory) *string { return &i.TokenRef },
	get:  (*store.Store).GetInventory,
}

// auditInventory is an inventory in the audit log. It says whether there is a token,
// and never which one.
type auditInventory struct {
	store.Inventory
	HasToken bool `json:"has_token"`
	NewToken bool `json:"new_token,omitempty"`
}

// listInventories lists the inventories of the config and of the API, with the
// result of the last re-read of each.
func (s *Server) listInventories(w http.ResponseWriter, r *http.Request) {
	items := []inventory.Status{}
	if s.d.Inventory != nil {
		var err error
		if items, err = s.d.Inventory.Statuses(r.Context()); err != nil {
			s.storeErr(w, r, err)
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) getInventory(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("i")
	row, err := s.d.Store.GetInventory(r.Context(), name)
	if err == nil {
		s.writeInventory(w, r, http.StatusOK, row)
		return
	}
	if !errors.Is(err, store.ErrNotFound) {
		s.storeErr(w, r, err)
		return
	}
	all, err := s.d.Inventory.Statuses(r.Context())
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
	WriteProblem(w, http.StatusNotFound, "", "no inventory "+name)
}

// writeInventory answers with an inventory of the API and the result of its last
// re-read. After a write it is saved, so what cannot be read is left out.
func (s *Server) writeInventory(w http.ResponseWriter, r *http.Request, code int, row store.Inventory) {
	last, err := s.d.Store.GetSyncStatus(r.Context(), store.SyncInventory, row.Name)
	use, uerr := s.d.Store.InventoryUse(r.Context())
	err = errors.Join(err, uerr)
	if err != nil && r.Method == http.MethodGet {
		s.storeErr(w, r, err)
		return
	}
	if err != nil {
		s.log.Warn("cannot read the last re-read of an inventory", "inventory", row.Name, "err", err)
		last = store.SyncStatus{Kind: store.SyncInventory, Name: row.Name}
	}
	SetETag(w, row.RV)
	writeJSON(w, code, s.d.Inventory.StatusOf(row, map[string]store.SyncStatus{row.Name: last}, use))
}

// checkInventory applies the rules of an inventory and cleans i.
func checkInventory(w http.ResponseWriter, i *store.Inventory, token string) bool {
	spec := inventory.Spec{Name: i.Name, URL: i.URL, Token: token}
	if err := spec.Check(); err != nil {
		WriteProblem(w, http.StatusUnprocessableEntity, "", err.Error())
		return false
	}
	i.URL = spec.URL
	return validInterval(w, i.IntervalSeconds)
}

func (s *Server) createInventory(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name            string `json:"name"`
		URL             string `json:"url"`
		IntervalSeconds *int   `json:"interval_seconds"`
		Token           string `json:"token"`
	}
	if !decode(w, r, &in) || !validName(w, "inventory name", in.Name) {
		return
	}
	if config.Reserved(in.Name) {
		WriteProblem(w, http.StatusUnprocessableEntity, "", fmt.Sprintf("inventory name %q is reserved", in.Name))
		return
	}
	if s.d.Inventory.InConfig(in.Name) {
		inConfigProblem(w, "inventory", in.Name)
		return
	}
	i := store.Inventory{Name: in.Name, URL: in.URL, IntervalSeconds: defaultInventoryInterval}
	if in.IntervalSeconds != nil {
		i.IntervalSeconds = *in.IntervalSeconds
	}
	if !checkInventory(w, &i, in.Token) {
		return
	}
	row, err := saveTokenRow(r.Context(), s, inventoryTokens, i, in.Token, func(tx *store.Tx, i store.Inventory) (store.Inventory, error) {
		i, err := tx.CreateInventory(i)
		if err != nil {
			return i, err
		}
		// A result with this name is of an inventory that is gone.
		if err := tx.DeleteSyncStatus(store.SyncInventory, i.Name); err != nil {
			return i, err
		}
		return i, audit(tx, r, "create", "inventory", i.Name, nil, auditInventory{Inventory: i, HasToken: i.TokenRef != ""})
	})
	if err != nil {
		s.storeErr(w, r, err)
		return
	}
	s.writeInventory(w, r, http.StatusCreated, row)
}

func (s *Server) updateInventory(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("i")
	if s.d.Inventory.InConfig(name) {
		inConfigProblem(w, "inventory", name)
		return
	}
	rv, ok := requireIfMatch(w, r)
	if !ok {
		return
	}
	cur, err := s.d.Store.GetInventory(r.Context(), name)
	if err != nil {
		s.storeErr(w, r, err)
		return
	}
	// A token that is not in the body, or null, is no change; "" removes it.
	type view struct {
		Name            string  `json:"name"`
		URL             string  `json:"url"`
		IntervalSeconds int     `json:"interval_seconds"`
		Token           *string `json:"token"`
	}
	in, ok := patch(w, r, view{cur.Name, cur.URL, cur.IntervalSeconds, nil}, "name")
	if !ok {
		return
	}
	if cur.RV != rv { // in was made from another row than the caller saw
		s.storeErr(w, r, store.ErrConflict)
		return
	}
	i, token := cur, ""
	i.URL, i.IntervalSeconds = in.URL, in.IntervalSeconds
	if in.Token != nil {
		token = *in.Token
	}
	if !checkInventory(w, &i, token) {
		return
	}
	// The stored token is for the old URL. A new one can be the address of someone
	// who wants to read it.
	if in.Token != nil || i.URL != cur.URL {
		i.TokenRef = ""
	}
	row, err := saveTokenRow(r.Context(), s, inventoryTokens, i, token, func(tx *store.Tx, i store.Inventory) (store.Inventory, error) {
		i, err := tx.UpdateInventory(i, rv)
		if err != nil {
			return i, err
		}
		return i, audit(tx, r, "update", "inventory", name, auditInventory{Inventory: cur, HasToken: cur.TokenRef != ""},
			auditInventory{Inventory: i, HasToken: i.TokenRef != "", NewToken: token != ""})
	})
	if err != nil {
		s.storeErr(w, r, err)
		return
	}
	if row.TokenRef != cur.TokenRef {
		deleteRowToken(r.Context(), s, inventoryTokens, name, cur.TokenRef)
	}
	s.writeInventory(w, r, http.StatusOK, row)
}

// deleteInventory deletes an inventory of the API, also a hidden one. Its clusters
// stay as they are and are builtin from then on.
func (s *Server) deleteInventory(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("i")
	cur, err := s.d.Store.GetInventory(r.Context(), name)
	if errors.Is(err, store.ErrNotFound) && s.d.Inventory.InConfig(name) {
		inConfigProblem(w, "inventory", name)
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
		if err := tx.DeleteInventory(name, rv); err != nil {
			return err
		}
		if !s.d.Inventory.InConfig(name) { // else both are of the config inventory
			if err := tx.DeleteSyncStatus(store.SyncInventory, name); err != nil {
				return err
			}
			before, after, err := tx.ReleaseInventoryClusters(name)
			if err != nil {
				return err
			}
			for i := range before {
				if err := audit(tx, r, "set-inventory", "cluster", before[i].Name, before[i], after[i]); err != nil {
					return err
				}
			}
		}
		return audit(tx, r, "delete", "inventory", name, auditInventory{Inventory: cur, HasToken: cur.TokenRef != ""}, nil)
	})
	if err != nil {
		s.storeErr(w, r, err)
		return
	}
	deleteRowToken(r.Context(), s, inventoryTokens, name, cur.TokenRef)
	w.WriteHeader(http.StatusNoContent)
}

// testInventory reads an inventory and reports what it holds. It saves nothing.
func (s *Server) testInventory(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name  string  `json:"name"`
		URL   string  `json:"url"`
		Token *string `json:"token"`
	}
	if !decode(w, r, &in) || (in.Name != "" && !validName(w, "inventory name", in.Name)) {
		return
	}
	spec := inventory.Spec{Name: cmp.Or(in.Name, "new"), URL: in.URL}
	if in.Token != nil {
		spec.Token = *in.Token
	}
	if err := spec.Check(); err != nil {
		WriteProblem(w, http.StatusUnprocessableEntity, "", err.Error())
		return
	}
	if in.Token == nil && in.Name != "" {
		cur, err := s.d.Store.GetInventory(r.Context(), in.Name)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			s.storeErr(w, r, err)
			return
		}
		// The stored token goes only to the URL it was stored for.
		if err == nil && cur.TokenRef != "" && cur.URL == spec.URL {
			token, err := s.d.Creds.Get(r.Context(), cur.TokenRef)
			if err != nil {
				s.log.Warn("cannot read the token of an inventory", "inventory", in.Name, "err", err)
				WriteProblem(w, http.StatusUnprocessableEntity, "", "cannot read the stored token; enter it again")
				return
			}
			spec.Token = string(token)
		}
	}
	res, err := s.d.Inventory.Test(r.Context(), in.Name, spec)
	var unreadable *inventory.UnreadableError
	switch {
	case errors.Is(err, inventory.ErrTestBusy):
		WriteProblem(w, http.StatusTooManyRequests, "", err.Error())
	case errors.As(err, &unreadable):
		WriteProblem(w, http.StatusUnprocessableEntity, "The inventory cannot be read", err.Error())
	case err != nil:
		s.storeErr(w, r, err)
	default:
		writeJSON(w, http.StatusOK, res)
	}
}

// listInventoryClusters reads the clusters that an inventory has now.
func (s *Server) listInventoryClusters(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("i")
	items, err := s.d.Inventory.Clusters(r.Context(), name)
	var unreadable *inventory.UnreadableError
	switch {
	case errors.Is(err, inventory.ErrUnknown):
		WriteProblem(w, http.StatusNotFound, "", "no inventory "+name)
	case errors.As(err, &unreadable):
		WriteProblem(w, http.StatusBadGateway, "The inventory cannot be read", err.Error())
	case err != nil:
		s.storeErr(w, r, err)
	default:
		writeJSON(w, http.StatusOK, map[string]any{"items": items})
	}
}
