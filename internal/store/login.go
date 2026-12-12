package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// LoginState is what the callback needs to finish one login.
type LoginState struct {
	Nonce    string
	Verifier string
	ReturnTo string
}

// secs turns a duration into seconds for an SQL interval. All times use the
// database clock, so servers with different clocks agree.
func secs(d time.Duration) float64 { return d.Seconds() }

// CreateSession stores a session. idHash is the SHA-256 of the session id.
func (s *Store) CreateSession(ctx context.Context, idHash []byte, subject string, groups []string, maxAge time.Duration) error {
	if groups == nil {
		groups = []string{}
	}
	_, err := s.pool.Exec(ctx, `INSERT INTO sessions (id_hash, subject, groups, expires_at)
		VALUES ($1, $2, $3, now() + make_interval(secs => $4))`, idHash, subject, groups, secs(maxAge))
	return err
}

// LookupSession finds a live session: not past its absolute end and seen
// within idle. It writes last_seen_at only when that is older than 1 minute.
func (s *Store) LookupSession(ctx context.Context, idHash []byte, idle time.Duration) (subject string, groups []string, ok bool, err error) {
	err = s.pool.QueryRow(ctx, `SELECT subject, groups FROM sessions
		WHERE id_hash = $1 AND expires_at > now() AND last_seen_at > now() - make_interval(secs => $2)`,
		idHash, secs(idle)).Scan(&subject, &groups)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil, false, nil
	}
	if err != nil {
		return "", nil, false, err
	}
	if _, err = s.pool.Exec(ctx, `UPDATE sessions SET last_seen_at = now()
		WHERE id_hash = $1 AND last_seen_at < now() - interval '1 minute'`, idHash); err != nil {
		return "", nil, false, err
	}
	return subject, groups, true, nil
}

// DeleteSession ends a session. A missing session is not an error.
func (s *Store) DeleteSession(ctx context.Context, idHash []byte) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM sessions WHERE id_hash = $1`, idHash)
	return err
}

// CountActiveSessions counts the sessions that LookupSession would accept.
func (s *Store) CountActiveSessions(ctx context.Context, idle time.Duration) (int64, error) {
	var n int64
	err := s.pool.QueryRow(ctx, `SELECT count(*) FROM sessions
		WHERE expires_at > now() AND last_seen_at > now() - make_interval(secs => $1)`, secs(idle)).Scan(&n)
	return n, err
}

// PurgeLogin deletes the expired sessions (absolute or idle) and the expired
// login states, and returns how many of each.
func (s *Store) PurgeLogin(ctx context.Context, idle time.Duration) (sessions, logins int64, err error) {
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `DELETE FROM sessions
			WHERE expires_at <= now() OR last_seen_at <= now() - make_interval(secs => $1)`, secs(idle))
		if err != nil {
			return err
		}
		sessions = tag.RowsAffected()
		tag, err = tx.Exec(ctx, `DELETE FROM login_states WHERE expires_at <= now()`)
		if err != nil {
			return err
		}
		logins = tag.RowsAffected()
		return nil
	})
	return sessions, logins, err
}

// loginLockKey is the advisory lock key that serializes CreateLoginState in
// this schema: a class of its own, then the schema.
const loginLockKey = `1819240297, hashtext(current_schema() || '/login_states')`

// CreateLoginState stores a pending login. It first deletes the expired
// ones, then the oldest pending ones (by expires_at, then state_hash) so that
// at most max-1 remain, then inserts. A flood of starts so evicts old logins
// and never refuses the newest one. Concurrent callers take turns, so there
// are never more than max rows.
func (s *Store) CreateLoginState(ctx context.Context, stateHash []byte, st LoginState, ttl time.Duration, max int) error {
	keep := 0
	if max > 1 {
		keep = max - 1
	}
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(`+loginLockKey+`)`); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM login_states WHERE expires_at <= now()`); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM login_states WHERE state_hash IN (
			SELECT state_hash FROM login_states ORDER BY expires_at DESC, state_hash DESC OFFSET $1)`, keep); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO login_states (state_hash, nonce, verifier, return_to, expires_at)
			VALUES ($1, $2, $3, $4, now() + make_interval(secs => $5))`,
			stateHash, st.Nonce, st.Verifier, st.ReturnTo, secs(ttl))
		return err
	})
}

// TakeLoginState deletes and returns a pending login. It is ok only once, and
// only before the state expires.
func (s *Store) TakeLoginState(ctx context.Context, stateHash []byte) (LoginState, bool, error) {
	var st LoginState
	err := s.pool.QueryRow(ctx, `DELETE FROM login_states WHERE state_hash = $1 AND expires_at > now()
		RETURNING nonce, verifier, return_to`, stateHash).Scan(&st.Nonce, &st.Verifier, &st.ReturnTo)
	if errors.Is(err, pgx.ErrNoRows) {
		return LoginState{}, false, nil
	}
	if err != nil {
		return LoginState{}, false, err
	}
	return st, true, nil
}
