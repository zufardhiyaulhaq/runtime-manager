// Package credtest is a conformance suite for adapter.CredentialStore. A
// private store can run it in its own tests.
package credtest

import (
	"context"
	"strings"
	"testing"

	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
)

// Run checks that s behaves as a CredentialStore. ref builds a ref in s's
// scheme from a short name; each name must give a different ref.
func Run(t *testing.T, s adapter.CredentialStore, ref func(name string) string) {
	t.Helper()
	ctx := context.Background()
	r := ref("conformance")

	if !strings.HasPrefix(r, s.Scheme()+"://") {
		t.Fatalf("ref %q does not start with scheme %q", r, s.Scheme())
	}
	if err := s.Put(ctx, r, []byte("one")); err != nil {
		t.Fatalf("put: %v", err)
	}
	got, err := s.Get(ctx, r)
	if err != nil || string(got) != "one" {
		t.Fatalf("get = %q, %v; want one", got, err)
	}
	if err := s.Put(ctx, r, []byte("two")); err != nil {
		t.Fatalf("overwrite: %v", err)
	}
	if got, err := s.Get(ctx, r); err != nil || string(got) != "two" {
		t.Fatalf("get after overwrite = %q, %v; want two", got, err)
	}
	if err := s.Delete(ctx, r); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if _, err := s.Get(ctx, r); err == nil {
		t.Error("get after delete: want an error")
	}
	if _, err := s.Get(ctx, "other-scheme://x/y/z"); err == nil {
		t.Error("get of a ref in another scheme: want an error")
	}
}
