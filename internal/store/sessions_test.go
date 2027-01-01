package store_test

import (
	"crypto/sha256"
	"testing"
	"time"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/store/storetest"
)

func hashOf(s string) []byte { h := sha256.Sum256([]byte(s)); return h[:] }

func TestSessionLifecycle(t *testing.T) {
	s := storetest.New(t)
	id := hashOf("a")
	if err := s.CreateSession(ctx, id, "alice@example.com", time.Hour); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.LookupSession(ctx, id, time.Hour); err != nil || !ok {
		t.Fatalf("lookup = %v %v", ok, err)
	}
	if n, err := s.CountActiveSessions(ctx, time.Hour); err != nil || n != 1 {
		t.Fatalf("count = %d %v", n, err)
	}
	if err := s.DeleteSession(ctx, id); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.LookupSession(ctx, id, time.Hour); err != nil || ok {
		t.Fatalf("after delete ok = %v err = %v", ok, err)
	}
	if ok, _ := s.LookupSession(ctx, hashOf("none"), time.Hour); ok {
		t.Error("unknown session is ok")
	}
}

func TestSessionIdleAndMaxAge(t *testing.T) {
	s := storetest.New(t)
	idle, abs := hashOf("idle"), hashOf("abs")
	for _, id := range [][]byte{idle, abs} {
		if err := s.CreateSession(ctx, id, "u", time.Hour); err != nil {
			t.Fatal(err)
		}
	}
	storetest.Exec(t, s, `UPDATE sessions SET last_seen_at = now() - interval '3 hours' WHERE id_hash = $1`, idle)
	storetest.Exec(t, s, `UPDATE sessions SET expires_at = now() - interval '1 second' WHERE id_hash = $1`, abs)
	for name, id := range map[string][]byte{"idle": idle, "abs": abs} {
		if ok, err := s.LookupSession(ctx, id, 2*time.Hour); err != nil || ok {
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
	if err := s.CreateSession(ctx, id, "u", time.Hour); err != nil {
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
		if ok, err := s.LookupSession(ctx, id, time.Hour); err != nil || !ok {
			t.Fatalf("lookup ok = %v err = %v", ok, err)
		}
	}
	if !seen().Equal(first) {
		t.Error("last_seen_at changed within 1 minute")
	}
	storetest.Exec(t, s, `UPDATE sessions SET last_seen_at = now() - interval '5 minutes' WHERE id_hash = $1`, id)
	old := seen()
	if ok, _ := s.LookupSession(ctx, id, time.Hour); !ok {
		t.Fatal("not ok")
	}
	if !seen().After(old.Add(4 * time.Minute)) {
		t.Error("last_seen_at not updated after 5 minutes")
	}
}

func TestPurgeSessions(t *testing.T) {
	s := storetest.New(t)
	for _, n := range []string{"live", "idle", "abs"} {
		if err := s.CreateSession(ctx, hashOf(n), "u", time.Hour); err != nil {
			t.Fatal(err)
		}
	}
	storetest.Exec(t, s, `UPDATE sessions SET last_seen_at = now() - interval '3 hours' WHERE id_hash = $1`, hashOf("idle"))
	storetest.Exec(t, s, `UPDATE sessions SET expires_at = now() - interval '1 second' WHERE id_hash = $1`, hashOf("abs"))
	if n, err := s.PurgeSessions(ctx, 2*time.Hour); err != nil || n != 2 {
		t.Fatalf("purge = %d %v, want 2", n, err)
	}
	if ok, _ := s.LookupSession(ctx, hashOf("live"), 2*time.Hour); !ok {
		t.Error("live session was purged")
	}
}

func TestNoRawIDStored(t *testing.T) {
	s := storetest.New(t)
	raw := "raw-session-id-value"
	if err := s.CreateSession(ctx, hashOf(raw), "u", time.Hour); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := s.Pool().QueryRow(ctx, `SELECT count(*) FROM sessions WHERE octet_length(id_hash) = 32 AND position($1::bytea in id_hash) = 0`, raw).Scan(&n); err != nil || n != 1 {
		t.Errorf("sessions = %d %v", n, err)
	}
}
