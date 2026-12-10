// Package credential routes credential refs to the store for their scheme.
package credential

import (
	"context"
	"fmt"
	"strings"

	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
)

// Router implements adapter.CredentialStore over several stores.
type Router struct {
	stores map[string]adapter.CredentialStore
}

// NewRouter builds a router; two stores with one scheme is an error.
func NewRouter(stores ...adapter.CredentialStore) (*Router, error) {
	r := &Router{stores: map[string]adapter.CredentialStore{}}
	for _, s := range stores {
		if _, dup := r.stores[s.Scheme()]; dup {
			return nil, fmt.Errorf("credential: two stores for scheme %q", s.Scheme())
		}
		r.stores[s.Scheme()] = s
	}
	return r, nil
}

// Scheme is empty: the router is not a store of its own.
func (r *Router) Scheme() string { return "" }

func (r *Router) pick(ref string) (adapter.CredentialStore, error) {
	scheme, _, ok := strings.Cut(ref, "://")
	if !ok {
		return nil, fmt.Errorf("credential: ref %q has no scheme", ref)
	}
	s, ok := r.stores[scheme]
	if !ok {
		return nil, fmt.Errorf("credential: no store for scheme %q", scheme)
	}
	return s, nil
}

func (r *Router) Get(ctx context.Context, ref string) ([]byte, error) {
	s, err := r.pick(ref)
	if err != nil {
		return nil, err
	}
	return s.Get(ctx, ref)
}

func (r *Router) Put(ctx context.Context, ref string, v []byte) error {
	s, err := r.pick(ref)
	if err != nil {
		return err
	}
	return s.Put(ctx, ref, v)
}

func (r *Router) Delete(ctx context.Context, ref string) error {
	s, err := r.pick(ref)
	if err != nil {
		return err
	}
	return s.Delete(ctx, ref)
}
