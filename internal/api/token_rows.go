package api

import (
	"context"
	"crypto/rand"
	"fmt"
	"net/http"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
)

// The limits of interval_seconds of a catalog source and of an inventory.
const (
	minInterval = 60
	maxInterval = 86400
)

func validInterval(w http.ResponseWriter, seconds int) bool {
	if seconds >= minInterval && seconds <= maxInterval {
		return true
	}
	WriteProblem(w, http.StatusUnprocessableEntity, "", fmt.Sprintf("interval_seconds must be %d to %d", minInterval, maxInterval))
	return false
}

func inConfigProblem(w http.ResponseWriter, what, name string) {
	WriteProblem(w, http.StatusConflict, "", what+" "+name+" is set in the server config; change it there")
}

// tokenRows describes the rows of a table that can have a token in the credential
// store: the catalog sources and the inventories.
type tokenRows[T any] struct {
	what   string // for the log
	prefix string // of a ref
	name   func(T) string
	ref    func(*T) *string
	get    func(*store.Store, context.Context, string) (T, error)
}

// saveTokenRow stores token, when there is one, under a new ref, and then writes the
// row with write. When the row is not written, the new token is deleted.
func saveTokenRow[T any](ctx context.Context, s *Server, k tokenRows[T], row T, token string, write func(*store.Tx, T) (T, error)) (T, error) {
	name, ref := k.name(row), ""
	if token != "" {
		ref = k.prefix + name + "/token/" + rand.Text()
		if err := s.d.Creds.Put(ctx, ref, []byte(token)); err != nil {
			deleteRowToken(ctx, s, k, name, ref) // it may be stored all the same
			return row, fmt.Errorf("store the token: %w", err)
		}
		*k.ref(&row) = ref
	}
	var out T
	written := false // the transaction got to its commit
	err := s.d.Store.InTx(ctx, func(tx *store.Tx) (err error) {
		if out, err = write(tx, row); err != nil {
			return err
		}
		written = true
		return nil
	})
	if err == nil || ref == "" {
		return out, err
	}
	if written {
		// The commit failed, but the database may have done it. Only a row that
		// is there without this ref proves that nothing needs the token.
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), tokenCleanup)
		defer cancel()
		if now, rerr := k.get(s.d.Store, rctx, name); rerr != nil || *k.ref(&now) == ref {
			s.log.Warn("a token of a "+k.what+" may be left in the credential store", "name", name, "ref", ref, "err", err)
			return out, err
		}
	}
	deleteRowToken(ctx, s, k, name, ref)
	return out, err
}

// deleteRowToken deletes a stored token that no row uses any more. A failure is only
// logged: the token is encrypted, and nothing reads it.
func deleteRowToken[T any](ctx context.Context, s *Server, k tokenRows[T], name, ref string) {
	if ref == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), tokenCleanup)
	defer cancel()
	if err := s.d.Creds.Delete(ctx, ref); err != nil {
		s.log.Warn("could not delete the token of a "+k.what, "name", name, "ref", ref, "err", err)
	}
}
