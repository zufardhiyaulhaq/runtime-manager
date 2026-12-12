-- Login: browser sessions and pending logins. Only SHA-256 hashes of the
-- session id and of the login state are stored, never the raw values.
DROP TABLE sessions;

CREATE TABLE sessions (
    id_hash      bytea PRIMARY KEY,
    subject      text NOT NULL,
    groups       text[] NOT NULL DEFAULT '{}',
    created_at   timestamptz NOT NULL DEFAULT now(),
    last_seen_at timestamptz NOT NULL DEFAULT now(),
    expires_at   timestamptz NOT NULL
);
CREATE INDEX sessions_expires_at ON sessions (expires_at);

CREATE TABLE login_states (
    state_hash bytea PRIMARY KEY,
    nonce      text NOT NULL,
    verifier   text NOT NULL,
    return_to  text NOT NULL,
    expires_at timestamptz NOT NULL
);
CREATE INDEX login_states_expires_at ON login_states (expires_at);
