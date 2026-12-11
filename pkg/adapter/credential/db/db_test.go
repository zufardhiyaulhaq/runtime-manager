package db_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"strings"
	"testing"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/store/storetest"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/conformance"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/credential"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/credential/db"
)

var ctx = context.Background()

func key() []byte { k := make([]byte, 32); _, _ = rand.Read(k); return k }

func TestDBRoundTrip(t *testing.T) {
	s := storetest.New(t)
	c, err := db.New(s.Pool(), key())
	if err != nil {
		t.Fatal(err)
	}
	if c.Scheme() != "db" {
		t.Errorf("scheme = %s", c.Scheme())
	}
	if err := c.Put(ctx, "db://argocd/a1/token", []byte("s3cret")); err != nil {
		t.Fatal(err)
	}
	got, err := c.Get(ctx, "db://argocd/a1/token")
	if err != nil || string(got) != "s3cret" {
		t.Fatalf("got %q err %v", got, err)
	}
	if err := c.Put(ctx, "db://argocd/a1/token", []byte("n3w")); err != nil {
		t.Fatal(err)
	}
	if got, _ := c.Get(ctx, "db://argocd/a1/token"); string(got) != "n3w" {
		t.Errorf("after overwrite got %q", got)
	}
	if err := c.Delete(ctx, "db://argocd/a1/token"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Get(ctx, "db://argocd/a1/token"); err == nil {
		t.Error("get after delete: want error")
	}
}

func TestDBCiphertextNotPlain(t *testing.T) {
	s := storetest.New(t)
	c, _ := db.New(s.Pool(), key())
	_ = c.Put(ctx, "db://x", []byte("s3cret"))
	var ct []byte
	if err := s.Pool().QueryRow(ctx, `SELECT ciphertext FROM credentials WHERE ref = 'db://x'`).Scan(&ct); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(ct, []byte("s3cret")) {
		t.Error("ciphertext holds the plaintext")
	}
}

func TestDBWrongKeyFails(t *testing.T) {
	s := storetest.New(t)
	c1, _ := db.New(s.Pool(), key())
	c2, _ := db.New(s.Pool(), key())
	_ = c1.Put(ctx, "db://x", []byte("s3cret"))
	if _, err := c2.Get(ctx, "db://x"); err == nil {
		t.Fatal("want error with another key")
	}
}

func TestDBRejectsShortKey(t *testing.T) {
	if _, err := db.New(nil, make([]byte, 16)); err == nil {
		t.Fatal("want error for a 16-byte key")
	}
}

func TestRouterUnknownScheme(t *testing.T) {
	s := storetest.New(t)
	c, _ := db.New(s.Pool(), key())
	r, err := credential.NewRouter(c)
	if err != nil {
		t.Fatal(err)
	}
	_, err = r.Get(ctx, "vault://x")
	if err == nil || !strings.Contains(err.Error(), "vault") {
		t.Fatalf("err = %v", err)
	}
	if err := r.Put(ctx, "db://y", []byte("v")); err != nil {
		t.Fatal(err)
	}
	if got, _ := r.Get(ctx, "db://y"); string(got) != "v" {
		t.Errorf("router get = %q", got)
	}
}

func TestDBStoreConformance(t *testing.T) {
	s := storetest.New(t)
	c, err := db.New(s.Pool(), key())
	if err != nil {
		t.Fatal(err)
	}
	conformance.CredentialStore(t, c, func(n string) string { return "db://conformance/" + n })
}
