// Package registry is the builtin ArgoCDRegistry: the argocd_instances table,
// with tokens from the CredentialStore.
package registry

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
)

// Builtin reads instances from Postgres.
type Builtin struct {
	st    *store.Store
	creds adapter.CredentialStore
}

// NewBuiltin returns the builtin registry.
func NewBuiltin(st *store.Store, creds adapter.CredentialStore) *Builtin {
	return &Builtin{st: st, creds: creds}
}

// TokenRef is where an older build stores the token of instance name.
func TokenRef(name string) string { return "db://argocd/" + name + "/token" }

// NewTokenRef is a place for a new token of instance name. No ref is used for a
// second token. So the url and the ref in one row always belong together, and a
// token never goes to a url that it was not checked against.
func NewTokenRef(name string) string { return TokenRef(name) + "/" + rand.Text() }

func (b *Builtin) resolve(ctx context.Context, i store.ArgoCDInstance) (adapter.ArgoCDInstance, error) {
	out := adapter.ArgoCDInstance{Name: i.Name, URL: i.URL, Namespace: i.Namespace, Status: i.Status}
	if i.TokenRef == "" {
		return out, fmt.Errorf("ArgoCD instance %s has no credentials; PUT /v1/argocd-instances/%s/credentials", i.Name, i.Name)
	}
	tok, err := b.creds.Get(ctx, i.TokenRef)
	if err != nil {
		return out, err
	}
	out.Token = string(tok)
	return out, nil
}

// Get returns one instance with its token. A token that is replaced is deleted
// soon after, so when it cannot be read, the row is read again.
func (b *Builtin) Get(ctx context.Context, name string) (adapter.ArgoCDInstance, error) {
	tried := ""
	for {
		i, err := b.st.GetArgoCDInstance(ctx, name)
		if err != nil {
			return adapter.ArgoCDInstance{}, err
		}
		out, err := b.resolve(ctx, i)
		if err == nil || i.TokenRef == "" || i.TokenRef == tried {
			return out, err
		}
		tried = i.TokenRef
	}
}

// List returns every instance that has credentials. An instance whose token
// cannot be read is left out and named in the returned error, next to the
// instances that could be read.
func (b *Builtin) List(ctx context.Context) ([]adapter.ArgoCDInstance, error) {
	var out []adapter.ArgoCDInstance
	var bad []error
	p := store.Page{Limit: 500}
	for {
		items, next, err := b.st.ListArgoCDInstances(ctx, p)
		if err != nil {
			return nil, err
		}
		for _, i := range items {
			if i.TokenRef == "" {
				continue
			}
			r, err := b.resolve(ctx, i)
			if err != nil {
				bad = append(bad, fmt.Errorf("argocd instance %s: %w", i.Name, err))
				continue
			}
			out = append(out, r)
		}
		if next == "" {
			return out, errors.Join(bad...)
		}
		p.Cursor = next
	}
}
