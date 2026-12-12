package store_test

import (
	"crypto/sha256"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store/storetest"
)

func hashOf(s string) []byte { h := sha256.Sum256([]byte(s)); return h[:] }

func TestSessionLifecycle(t *testing.T) {
	s := storetest.New(t)
	id := hashOf("a")
	if err := s.CreateSession(ctx, id, "alice@example.com", []string{"g1", "g2"}, time.Hour); err != nil {
		t.Fatal(err)
	}
	sub, groups, ok, err := s.LookupSession(ctx, id, time.Hour)
	if err != nil || !ok || sub != "alice@example.com" || strings.Join(groups, ",") != "g1,g2" {
		t.Fatalf("lookup = %q %v %v %v", sub, groups, ok, err)
	}
	if n, err := s.CountActiveSessions(ctx, time.Hour); err != nil || n != 1 {
		t.Fatalf("count = %d %v", n, err)
	}
	if err := s.DeleteSession(ctx, id); err != nil {
		t.Fatal(err)
	}
	if _, _, ok, err := s.LookupSession(ctx, id, time.Hour); err != nil || ok {
		t.Fatalf("after delete ok = %v err = %v", ok, err)
	}
	if _, _, ok, _ := s.LookupSession(ctx, hashOf("none"), time.Hour); ok {
		t.Error("unknown session is ok")
	}
}

func TestSessionNilGroups(t *testing.T) {
	s := storetest.New(t)
	id := hashOf("a")
	if err := s.CreateSession(ctx, id, "bob", nil, time.Hour); err != nil {
		t.Fatal(err)
	}
	_, groups, ok, err := s.LookupSession(ctx, id, time.Hour)
	if err != nil || !ok || len(groups) != 0 {
		t.Fatalf("groups = %v ok = %v err = %v", groups, ok, err)
	}
}

func TestSessionIdleAndMaxAge(t *testing.T) {
	s := storetest.New(t)
	idle, abs := hashOf("idle"), hashOf("abs")
	for _, id := range [][]byte{idle, abs} {
		if err := s.CreateSession(ctx, id, "u", nil, time.Hour); err != nil {
			t.Fatal(err)
		}
	}
	storetest.Exec(t, s, `UPDATE sessions SET last_seen_at = now() - interval '3 hours' WHERE id_hash = $1`, idle)
	storetest.Exec(t, s, `UPDATE sessions SET expires_at = now() - interval '1 second' WHERE id_hash = $1`, abs)
	for name, id := range map[string][]byte{"idle": idle, "abs": abs} {
		if _, _, ok, err := s.LookupSession(ctx, id, 2*time.Hour); err != nil || ok {
			t.Errorf("%s: ok = %v err = %v, want not ok", name, ok, err)
		}
	}
	if n, _ := s.CountActiveSessions(ctx, 2*time.Hour); n != 0 {
		t.Errorf("active = %d, want 0", n)
	}
}

func TestSessionTouchAtMostPerMinute(t *testing.T) {
	s := storetest.New(t)
	id := hashOf("a")
	if err := s.CreateSession(ctx, id, "u", nil, time.Hour); err != nil {
		t.Fatal(err)
	}
	seen := func() time.Time {
		var at time.Time
		if err := s.Pool().QueryRow(ctx, `SELECT last_seen_at FROM sessions WHERE id_hash = $1`, id).Scan(&at); err != nil {
			t.Fatal(err)
		}
		return at
	}
	first := seen()
	for i := 0; i < 2; i++ {
		if _, _, ok, err := s.LookupSession(ctx, id, time.Hour); err != nil || !ok {
			t.Fatalf("lookup ok = %v err = %v", ok, err)
		}
	}
	if !seen().Equal(first) {
		t.Error("last_seen_at changed within 1 minute")
	}
	storetest.Exec(t, s, `UPDATE sessions SET last_seen_at = now() - interval '5 minutes' WHERE id_hash = $1`, id)
	old := seen()
	if _, _, ok, _ := s.LookupSession(ctx, id, time.Hour); !ok {
		t.Fatal("not ok")
	}
	if !seen().After(old.Add(4 * time.Minute)) {
		t.Error("last_seen_at not updated after 5 minutes")
	}
}

func TestLoginStateTakeOnce(t *testing.T) {
	s := storetest.New(t)
	h := hashOf("state")
	want := store.LoginState{Nonce: "n", Verifier: "v", ReturnTo: "/clusters"}
	if err := s.CreateLoginState(ctx, h, want, 10*time.Minute, 10); err != nil {
		t.Fatal(err)
	}
	got, ok, err := s.TakeLoginState(ctx, h)
	if err != nil || !ok || got != want {
		t.Fatalf("take = %+v %v %v", got, ok, err)
	}
	if _, ok, err := s.TakeLoginState(ctx, h); err != nil || ok {
		t.Fatalf("second take ok = %v err = %v", ok, err)
	}
	if err := s.CreateLoginState(ctx, h, want, 10*time.Minute, 10); err != nil {
		t.Fatal(err)
	}
	storetest.Exec(t, s, `UPDATE login_states SET expires_at = now() - interval '1 second'`)
	if _, ok, err := s.TakeLoginState(ctx, h); err != nil || ok {
		t.Fatalf("expired take ok = %v err = %v", ok, err)
	}
}

func TestLoginStateCap(t *testing.T) {
	s := storetest.New(t)
	for i := 0; i < 3; i++ {
		if err := s.CreateLoginState(ctx, hashOf(string(rune('a'+i))), store.LoginState{Nonce: "n"}, time.Minute, 3); err != nil {
			t.Fatal(err)
		}
	}
	err := s.CreateLoginState(ctx, hashOf("d"), store.LoginState{Nonce: "n"}, time.Minute, 3)
	if !errors.Is(err, store.ErrTooManyLogins) {
		t.Fatalf("err = %v, want ErrTooManyLogins", err)
	}
	storetest.Exec(t, s, `UPDATE login_states SET expires_at = now() - interval '1 second'`)
	if err := s.CreateLoginState(ctx, hashOf("d"), store.LoginState{Nonce: "n"}, time.Minute, 3); err != nil {
		t.Fatalf("after expiry: %v", err)
	}
	var n int
	if err := s.Pool().QueryRow(ctx, `SELECT count(*) FROM login_states`).Scan(&n); err != nil || n != 1 {
		t.Errorf("rows = %d %v, want 1 (expired rows deleted)", n, err)
	}
}

func TestPurgeLogin(t *testing.T) {
	s := storetest.New(t)
	for _, n := range []string{"live", "idle", "abs"} {
		if err := s.CreateSession(ctx, hashOf(n), "u", nil, time.Hour); err != nil {
			t.Fatal(err)
		}
	}
	storetest.Exec(t, s, `UPDATE sessions SET last_seen_at = now() - interval '3 hours' WHERE id_hash = $1`, hashOf("idle"))
	storetest.Exec(t, s, `UPDATE sessions SET expires_at = now() - interval '1 second' WHERE id_hash = $1`, hashOf("abs"))
	for _, n := range []string{"a", "b", "c"} {
		if err := s.CreateLoginState(ctx, hashOf(n), store.LoginState{Nonce: "n"}, time.Minute, 10); err != nil {
			t.Fatal(err)
		}
	}
	storetest.Exec(t, s, `UPDATE login_states SET expires_at = now() - interval '1 second' WHERE state_hash IN ($1, $2)`, hashOf("a"), hashOf("b"))
	sessions, logins, err := s.PurgeLogin(ctx, 2*time.Hour)
	if err != nil || sessions != 2 || logins != 2 {
		t.Fatalf("purge = %d %d %v, want 2 2", sessions, logins, err)
	}
	if _, _, ok, _ := s.LookupSession(ctx, hashOf("live"), 2*time.Hour); !ok {
		t.Error("live session was purged")
	}
}

func TestNoRawIDStored(t *testing.T) {
	s := storetest.New(t)
	raw := "raw-session-id-value"
	if err := s.CreateSession(ctx, hashOf(raw), "u", nil, time.Hour); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateLoginState(ctx, hashOf(raw), store.LoginState{Nonce: "n"}, time.Minute, 10); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := s.Pool().QueryRow(ctx, `SELECT count(*) FROM sessions WHERE octet_length(id_hash) = 32 AND position($1::bytea in id_hash) = 0`, raw).Scan(&n); err != nil || n != 1 {
		t.Errorf("sessions = %d %v", n, err)
	}
	if err := s.Pool().QueryRow(ctx, `SELECT count(*) FROM login_states WHERE octet_length(state_hash) = 32 AND position($1::bytea in state_hash) = 0`, raw).Scan(&n); err != nil || n != 1 {
		t.Errorf("login_states = %d %v", n, err)
	}
}
