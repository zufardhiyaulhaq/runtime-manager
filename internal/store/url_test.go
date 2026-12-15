package store_test

import (
	"context"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"net/http/httptest"
	"os"
	"path/filepath"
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
		"at, question mark, =":     "postgres://rm:x@canary?a=canary" + rest,
		"at, question mark, hash":  "postgres://rm:x@canary?a#canary" + rest,
		"at, hash":                 "postgres://rm:x@canary#canary" + rest,
		// The URL has no login here, so a host without a dot or a port is found too.
		"digits, slash, short host":       "postgres://rm:4242/canary@postgres/rm",
		"digits, slash, no database":      "postgres://rm:4242/canary@postgres.example.com",
		"digits, slash, only a host":      "postgres://rm:4242/canary@postgres?sslmode=disable",
		"first character, short host":     "postgres://rm:/canary@postgres/rm",
		"digits, 2 slashes, short host":   "postgres://rm:4242/canary/canary@postgres/rm",
		"digits, slash and ?, short host": "postgres://rm:4242/canary?canary@postgres/rm",
		"digits, hash, short host":        "postgres://rm:4242#canary@postgres/rm",
		"digits, ? and =, short host":     "postgres://rm:4242?canary=canary@postgres/rm",
		"at, slash":                       "postgres://rm:x@canary/canary" + rest,
		"at, question mark":               "postgres://rm:x@canary?canary" + rest,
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

// Open takes every URL that has a meaning for pgx and the database, also when a
// raw @ or / looks strange. A service that worked must start after an upgrade.
func TestOpenValidURL(t *testing.T) {
	t.Parallel()
	dir := tlsFiles(t) // has an @ in its path
	for name, tc := range map[string]struct{ url, user, password, database string }{
		"password as parameter":   {"postgres://h/db?user=rm&password=p@ss/word", "rm", "p@ss/word", "db"},
		"passfile":                {"postgres://rm:pw@h/db?passfile=/home/a@b/.pgpass", "rm", "pw", "db"},
		"TLS files":               {"postgres://rm:pw@h/db?sslmode=verify-full&sslrootcert=" + dir + "/ca.pem&sslcert=" + dir + "/ca.pem&sslkey=" + dir + "/key.pem", "rm", "pw", "db"},
		"application_name":        {"postgres://rm:pw@h/db?application_name=a@b/c", "rm", "pw", "db"},
		"database with at":        {"postgres://rm:pw@h/db@x", "rm", "pw", "db@x"},
		"and a parameter":         {"postgres://rm:pw@h/db@x?sslrootcert=" + dir + "/ca.pem", "rm", "pw", "db@x"},
		"database with at, slash": {"postgres://rm:pw@h/a@b/c", "rm", "pw", "a@b/c"},
		"database, no login":      {"postgres://h:5432/db@x?user=rm&password=pw", "rm", "pw", "db@x"},
		// The user comes from PGUSER, so only the database is checked.
		"no login":                   {"postgres://h/db", "", "", "db"},
		"no login, port":             {"postgres://h:5432/db?application_name=a@b/c", "", "", "db"},
		"no login, passfile":         {"postgres://h:5432/db?passfile=/home/a@b/.pgpass", "", "", "db"},
		"no login, TLS file":         {"postgres://h:5432/db?sslrootcert=" + dir + "/ca.pem", "", "", "db"},
		"no login, database with at": {"postgres://h/db@x", "", "", "db@x"},
		"no login, 2 hosts":          {"postgres://h1,h2/db@x", "", "", "db@x"},
		"no login, IPv6":             {"postgres://[::1]/db@x", "", "", "db@x"},
		"no login, socket":           {"postgres:///db@x?host=/run/a@b/pg", "", "", "db@x"},
		"no login, socket and port":  {"postgres:///db?host=/run/a@b/pg&port=5433", "", "", "db"},
		"no login, encoded":          {"postgres://h:5432/db%40x", "", "", "db@x"},
		"user as parameter, port":    {"postgres://h:5432/db@x?sslmode=disable&user=rm", "rm", "", "db@x"},
		"encoded names":              {"postgres://r%40m:p%2Fw%40@h/d%40b%2Fx", "r@m", "p/w@", "d@b/x"},
		"user of a tenant":           {"postgres://rm@tenant:pw@h/db", "rm@tenant", "pw", "db"},
		"socket":                     {"postgres://rm:pw@/db?host=/var/run/postgresql", "rm", "pw", "db"},
		"socket with at":             {"postgres:///db?host=/run/a@b/pg&user=rm&password=pw", "rm", "pw", "db"},
		"2 hosts":                    {"postgres://rm:pw@h1:5432,h2:5433/db?target_session_attrs=read-write", "rm", "pw", "db"},
		"IPv6":                       {"postgres://rm:pw@[::1]:5432/db", "rm", "pw", "db"},
		"options":                    {"postgres://rm:pw@h/db?options=-c%20search_path%3Da@b/c", "rm", "pw", "db"},
		"options, raw":               {"postgres://rm:pw@h/db?options=project%3Da@b/c", "rm", "pw", "db"},
		"search_path":                {"postgres://rm:pw@h/db?search_path=a@b/c", "rm", "pw", "db"},
		"dotted setting":             {"postgres://rm:pw@h/db?app.owner=a@b/c", "rm", "pw", "db"},
		"pool settings":              {"postgres://rm:pw@h/db?pool_max_conns=7&pool_min_conns=1&pool_max_conn_lifetime=1h", "rm", "pw", "db"},
		"keyword form":               {"host=h user=rm password='p@s/w d' dbname=d@b/x application_name=a@b/c", "rm", "p@s/w d", "d@b/x"},
		"keyword form, scheme":       {"host=h user=rm password=postgres://a/b@c/d dbname=db", "rm", "postgres://a/b@c/d", "db"},
	} {
		t.Run(name, func(t *testing.T) {
			s, err := store.Open(ctx, tc.url)
			if err != nil {
				t.Fatal(err)
			}
			c := s.ConnConfig()
			s.Close()
			if tc.user != "" && (c.User != tc.user || c.Password != tc.password && tc.password != "") || c.Database != tc.database {
				t.Errorf("user %q, password %q, database %q; want %q, %q, %q", c.User, c.Password, c.Database, tc.user, tc.password, tc.database)
			}
		})
	}
}

// tlsFiles writes ca.pem (a certificate) and key.pem into a directory a@b.
func tlsFiles(t *testing.T) string {
	t.Helper()
	srv := httptest.NewTLSServer(nil)
	defer srv.Close()
	key, err := x509.MarshalPKCS8PrivateKey(srv.TLS.Certificates[0].PrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "a@b")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, b := range map[string]*pem.Block{
		"ca.pem":  {Type: "CERTIFICATE", Bytes: srv.Certificate().Raw},
		"key.pem": {Type: "PRIVATE KEY", Bytes: key},
	} {
		if err := os.WriteFile(filepath.Join(dir, name), pem.EncodeToMemory(b), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}
