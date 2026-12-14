package store_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
)

// noCanary fails when msg holds a part of the password canary-one/canary-two.
func noCanary(t *testing.T, msg string) {
	t.Helper()
	if strings.Contains(msg, "canary") || strings.Contains(msg, "4242") {
		t.Errorf("the message holds a part of the password: %s", msg)
	}
}

// A special character in the password that is not percent-encoded cuts the URL in
// the wrong place. Parts of the password are then the port, the database or a
// parameter. The error names the setting and never a part of the URL.
func TestOpenBadURL(t *testing.T) {
	t.Parallel()
	const rest = "@postgres.example.com:5432/rm?sslmode=require"
	for name, url := range map[string]string{
		"slash":             "postgres://rm:canary-one/canary-two" + rest,
		"hash":              "postgres://rm:canary-one#canary-two" + rest,
		"question mark":     "postgres://rm:canary-one?canary-two" + rest,
		"percent":           "postgres://rm:canary-one%zzcanary-two" + rest,
		"space":             "postgres://rm:canary-one canary-two" + rest,
		"bracket":           "postgres://rm:canary-one[canary-two" + rest,
		"control character": "postgres://rm:canary-one\ncanary-two" + rest,
		"postgresql scheme": "postgresql://rm:canary-one/canary-two" + rest,
		// These are valid URLs with another meaning: the digits are a port.
		"digits, slash":            "postgres://rm:4242/canary" + rest,
		"digits, hash":             "postgres://rm:4242#canary" + rest,
		"digits, question mark":    "postgres://rm:4242?canary" + rest,
		"digits, question mark, =": "postgres://rm:4242?canary=x&y" + rest,
		"at, slash":                "postgres://rm:x@canary/canary" + rest,
		"at, question mark":        "postgres://rm:x@canary?canary" + rest,
		// The other form that pgx takes.
		"keyword form, space":  "host=postgres.example.com user=rm password=x canary dbname=rm",
		"keyword form, quote":  "host=postgres.example.com user=rm password='canary dbname=rm",
		"bad pool size":        "postgres://rm:x@postgres.example.com/rm?pool_max_conns=canary",
		"bad sslmode":          "postgres://rm:x@postgres.example.com/rm?sslmode=canary",
		"file does not exist":  "postgres://rm:x@postgres.example.com/rm?sslrootcert=/canary",
		"no URL, the password": "canary",
	} {
		t.Run(name, func(t *testing.T) {
			s, err := store.Open(ctx, url)
			if err == nil {
				tctx, cancel := context.WithTimeout(ctx, 2*time.Second)
				defer cancel()
				err = s.Migrate(tctx)
				s.Close()
				noCanary(t, err.Error())
				t.Fatalf("Open took the URL; then: %v", err)
			}
			noCanary(t, err.Error())
			if !errors.Is(err, store.ErrURL) || !strings.Contains(err.Error(), "database_url_env") || !strings.Contains(err.Error(), "percent-encoded") {
				t.Errorf("err = %v", err)
			}
			if inner := errors.Unwrap(err); inner != nil {
				noCanary(t, inner.Error())
			}
		})
	}
}

// With a URL that is right, no error of a database that does not answer has the
// password. 127.0.0.1:1 refuses the connection.
func TestConnectErrorHasNoPassword(t *testing.T) {
	t.Parallel()
	for name, url := range map[string]string{
		"escaped":          "postgres://rm:canary%2F%23%3F%25%40%3A%20canary@127.0.0.1:1/rm?sslmode=disable",
		"2 hosts":          "postgres://rm:canary@127.0.0.1:1,127.0.0.1:2/rm?sslmode=disable",
		"user as param":    "postgres://127.0.0.1:1/rm?user=a@b&password=canary&sslmode=disable",
		"name with at":     "postgres://rm:canary@127.0.0.1:1/rm?application_name=a@b&search_path=x&sslmode=disable",
		"at in password":   "postgres://rm:can@canary@127.0.0.1:1/rm?sslmode=disable",
		"the keyword form": "host=127.0.0.1 port=1 user=rm password=canary dbname=rm sslmode=disable",
	} {
		t.Run(name, func(t *testing.T) {
			s, err := store.Open(ctx, url)
			if err != nil {
				t.Fatalf("Open: %v", err)
			}
			defer s.Close()
			_, migrated := s.Migrated(ctx)
			_, lock := s.LockCluster(ctx, "c1")
			_, leader := pgx.ConnectConfig(ctx, s.ConnConfig())
			for what, err := range map[string]error{"migrate": s.Migrate(ctx), "ping": s.Ping(ctx), "migrated": migrated, "lock": lock, "leader": leader} {
				if err == nil {
					t.Errorf("%s: no error", what)
					continue
				}
				noCanary(t, err.Error())
			}
		})
	}
}
