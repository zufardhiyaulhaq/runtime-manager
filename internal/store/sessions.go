package store

import (
	"context"
	"time"
)

// secs turns a duration into seconds for an SQL interval. All times use the
// database clock, so servers with different clocks agree.
func secs(d time.Duration) float64 { return d.Seconds() }

// CreateSession stores a session. idHash is the SHA-256 of the session id.
func (s *Store) CreateSession(ctx context.Context, idHash []byte, subject string, maxAge time.Duration) error {
	_, err := s.pool.Exec(ctx, `INSERT INTO sessions (id_hash, subject, expires_at)
		VALUES ($1, $2, now() + make_interval(secs => $3))`, idHash, subject, secs(maxAge))
	return err
}

// LookupSession reports whether there is a live session: not past its
// absolute end and seen within idle. It writes last_seen_at only when that is
// older than 1 minute.
func (s *Store) LookupSession(ctx context.Context, idHash []byte, idle time.Duration) (bool, error) {
	var ok bool
	if err := s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM sessions
		WHERE id_hash = $1 AND expires_at > now() AND last_seen_at > now() - make_interval(secs => $2))`,
		idHash, secs(idle)).Scan(&ok); err != nil || !ok {
		return false, err
	}
	if _, err := s.pool.Exec(ctx, `UPDATE sessions SET last_seen_at = now()
		WHERE id_hash = $1 AND last_seen_at < now() - interval '1 minute'`, idHash); err != nil {
		return false, err
	}
	return true, nil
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

// PurgeSessions deletes the expired sessions (absolute or idle), and returns
// how many.
func (s *Store) PurgeSessions(ctx context.Context, idle time.Duration) (int64, error) {
	tag, err := s.pool.Exec(ctx, `DELETE FROM sessions
		WHERE expires_at <= now() OR last_seen_at <= now() - make_interval(secs => $1)`, secs(idle))
	return tag.RowsAffected(), err
}
