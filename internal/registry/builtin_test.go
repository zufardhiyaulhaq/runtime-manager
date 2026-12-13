package registry_test

import (
	"context"
	"errors"
	"testing"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/registry"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store/storetest"
)

// creds is a credential store in memory. onGet runs before each read.
type creds struct {
	m     map[string]string
	onGet func()
}

func (c *creds) Scheme() string { return "db" }
func (c *creds) Get(_ context.Context, ref string) ([]byte, error) {
	if c.onGet != nil {
		c.onGet()
	}
	v, ok := c.m[ref]
	if !ok {
		return nil, errors.New("not found")
	}
	return []byte(v), nil
}
func (c *creds) Put(_ context.Context, ref string, v []byte) error {
	c.m[ref] = string(v)
	return nil
}
func (c *creds) Delete(_ context.Context, ref string) error { delete(c.m, ref); return nil }

// A token that is replaced between the read of the row and the read of the token
// gives the new token, with the url of its own row.
func TestGetWhileTokenIsReplaced(t *testing.T) {
	st := storetest.New(t)
	storetest.Exec(t, st, `INSERT INTO argocd_instances (name, url, token_ref) VALUES ('a1', 'https://one.example.com', 'db://one')`)
	c := &creds{m: map[string]string{"db://one": "tok-1"}}
	c.onGet = func() {
		c.onGet = nil
		storetest.Exec(t, st, `UPDATE argocd_instances SET url = 'https://two.example.com', token_ref = 'db://two'`)
		c.m = map[string]string{"db://two": "tok-2"}
	}
	got, err := registry.NewBuiltin(st, c).Get(t.Context(), "a1")
	if err != nil || got.URL != "https://two.example.com" || got.Token != "tok-2" {
		t.Errorf("instance = %+v, err = %v", got, err)
	}
	c.m = map[string]string{}
	if _, err := registry.NewBuiltin(st, c).Get(t.Context(), "a1"); err == nil {
		t.Error("a token that is gone gives no error")
	}
}

func TestNewTokenRefIsNew(t *testing.T) {
	if a, b := registry.NewTokenRef("a1"), registry.NewTokenRef("a1"); a == b {
		t.Errorf("2 calls gave %s", a)
	}
}
