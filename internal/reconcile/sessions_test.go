package reconcile_test

import (
	"context"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/config"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/reconcile"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store/storetest"
)

// count returns the number of rows of a table.
func count(t *testing.T, st *store.Store, table string) int {
	t.Helper()
	var n int
	if err := st.Pool().QueryRow(bg, `SELECT count(*) FROM `+table).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// TestLeaderCountsAndPurgesSessions: the leader sets the active sessions
// gauge on each count tick and deletes the expired sessions and login
// states on each purge tick.
func TestLeaderCountsAndPurgesSessions(t *testing.T) {
	e := newEnv(t, config.Reconcile{Interval: time.Hour})
	st := e.store
	// One live session, one idle for 3 h (idle limit 2 h), one past its
	// absolute end, one expired and one live login state.
	if err := st.CreateSession(bg, []byte("live-1"), "user:a@example.com", nil, time.Hour); err != nil {
		t.Fatal(err)
	}
	storetest.Exec(t, st, `INSERT INTO sessions (id_hash, subject, last_seen_at, expires_at) VALUES ('idle', 'user:b', now() - interval '3 hours', now() + interval '1 hour')`)
	storetest.Exec(t, st, `INSERT INTO sessions (id_hash, subject, expires_at) VALUES ('ended', 'user:c', now() - interval '1 minute')`)
	storetest.Exec(t, st, `INSERT INTO login_states (state_hash, nonce, verifier, return_to, expires_at) VALUES ('old', 'n', 'v', '/', now() - interval '1 minute')`)
	storetest.Exec(t, st, `INSERT INTO login_states (state_hash, nonce, verifier, return_to, expires_at) VALUES ('new', 'n', 'v', '/', now() + interval '10 minutes')`)

	e.deps.Sessions = st
	e.deps.SessionIdle = 2 * time.Hour
	e.deps.SessionsCountInterval = 20 * time.Millisecond
	e.deps.SessionsPurgeInterval = 50 * time.Millisecond
	e.start()
	gauge := func() float64 { return testutil.ToFloat64(e.deps.Metrics.SessionsActive) }

	waitFor(t, 5*time.Second, "1 active session", func() bool { return gauge() == 1 })
	waitFor(t, 5*time.Second, "the expired rows gone", func() bool {
		return count(t, st, "sessions") == 1 && count(t, st, "login_states") == 1
	})
	// Later ticks see new rows: the gauge follows, and a session that ended
	// after the first purge goes on the next one.
	if err := st.CreateSession(bg, []byte("live-2"), "user:d@example.com", nil, time.Hour); err != nil {
		t.Fatal(err)
	}
	storetest.Exec(t, st, `INSERT INTO sessions (id_hash, subject, expires_at) VALUES ('ended-2', 'user:e', now() - interval '1 minute')`)
	waitFor(t, 5*time.Second, "2 active sessions", func() bool { return gauge() == 2 })
	waitFor(t, 5*time.Second, "the new expired session gone", func() bool { return count(t, st, "sessions") == 2 })
	var left []string
	rows, err := st.Pool().Query(context.Background(), `SELECT encode(id_hash, 'escape') FROM sessions ORDER BY 1`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var s string
		_ = rows.Scan(&s)
		left = append(left, s)
	}
	rows.Close()
	if len(left) != 2 || left[0] != "live-1" || left[1] != "live-2" {
		t.Errorf("sessions left = %v, want [live-1 live-2]", left)
	}
}

// TestSessionsGaugeResetsWhenLeadingEnds: a replica that stops leading shows
// 0, so only the leader reports live sessions.
func TestSessionsGaugeResetsWhenLeadingEnds(t *testing.T) {
	e := newEnv(t, config.Reconcile{Interval: time.Hour})
	if err := e.store.CreateSession(bg, []byte("live-1"), "user:a@example.com", nil, time.Hour); err != nil {
		t.Fatal(err)
	}
	e.deps.Sessions = e.store
	e.deps.SessionIdle = 2 * time.Hour
	e.deps.SessionsCountInterval = 20 * time.Millisecond
	m := reconcile.New(e.deps)
	ctx, cancel := context.WithCancel(bg)
	done := make(chan struct{})
	go func() { defer close(done); _ = m.Run(ctx) }()
	gauge := func() float64 { return testutil.ToFloat64(e.deps.Metrics.SessionsActive) }
	waitFor(t, 5*time.Second, "1 active session", func() bool { return gauge() == 1 })
	cancel()
	<-done
	if g := gauge(); g != 0 {
		t.Errorf("sessions_active after leading ended = %v, want 0", g)
	}
}

// TestSessionIdleDefaultsTo2h: with Sessions set and SessionIdle 0, the
// leader uses 2 h, so the purge does not delete every session.
func TestSessionIdleDefaultsTo2h(t *testing.T) {
	e := newEnv(t, config.Reconcile{Interval: time.Hour})
	st := e.store
	if err := st.CreateSession(bg, []byte("live-1"), "user:a@example.com", nil, time.Hour); err != nil {
		t.Fatal(err)
	}
	storetest.Exec(t, st, `INSERT INTO sessions (id_hash, subject, last_seen_at, expires_at) VALUES ('idle', 'user:b', now() - interval '3 hours', now() + interval '1 hour')`)
	storetest.Exec(t, st, `INSERT INTO login_states (state_hash, nonce, verifier, return_to, expires_at) VALUES ('old', 'n', 'v', '/', now() - interval '1 minute')`)
	e.deps.Sessions = st // SessionIdle stays 0
	e.deps.SessionsCountInterval = 20 * time.Millisecond
	e.start()
	// The purge deletes sessions and login states in one transaction, so
	// once the expired login state is gone the sessions are purged too.
	waitFor(t, 5*time.Second, "the first purge", func() bool { return count(t, st, "login_states") == 0 })
	if n := count(t, st, "sessions"); n != 1 {
		t.Errorf("sessions after the purge = %d, want 1 (the live one)", n)
	}
	waitFor(t, 5*time.Second, "1 active session", func() bool { return testutil.ToFloat64(e.deps.Metrics.SessionsActive) == 1 })
}
