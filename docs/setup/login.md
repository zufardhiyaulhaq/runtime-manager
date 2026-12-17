# Login

There are 2 ways to log in with a browser:

- **With a token** from `auth.static_tokens`. It needs no other service, so use it for the first setup or when only you use runtime-manager.
- **With an OpenID Connect provider** (SSO), from `auth.oidc`. Use it for a team, so each person has their own name in the audit log.

Scripts and services use a bearer token: a static token, or a JWT from the same provider.

## Log in with a token

Add a static token to the config. The token itself is in an env var:

```yaml
auth:
  static_tokens:
    - name: admin
      token_env: RM_ADMIN_TOKEN
      groups: [admins]
  roles:
    admin: [admins]
```

Open runtime-manager. The login page asks for the token. With the names of the [install guide](install.md), this command prints it:

```console
kubectl -n runtime-manager get secret runtime-manager-env -o jsonpath='{.data.RM_ADMIN_TOKEN}' | base64 -d; echo
```

- The browser gets a session cookie. It does not store the token.
- Everybody with the same token has the same name in the audit log, for example `token:admin`.
- The session has the groups that the token has in the config. When you change or remove the token and restart, its sessions end.
- Every static token can log in, also one that you made for a script. It gives no more rights than it has in the API. Make long random tokens, for example with `openssl rand -hex 32`: there is no limit on wrong tries.
- `external_url` is not needed. When it is set, the login works only at that address. Set it when a proxy in front changes the `Host` header, or when people use `https`: the cookie is then `Secure`.
- With `auth.oidc` too, the browser goes to the provider. Open `/login` to use a token, for example when the provider is down.

## Log in with a provider

```yaml
external_url: https://rm.example.com   # how browsers reach the service: scheme://host[:port], no path
auth:
  oidc:
    issuer: https://idp.example.com    # exactly as the iss claim of the tokens
    client_id: runtime-manager
    client_secret_env: RM_OIDC_SECRET  # optional; leave it out for a public client
    scopes: [openid, email, profile, groups]   # default; must hold openid
    audiences: [runtime-manager]       # accepted aud of bearer JWTs; default [client_id]
    subject_claim: email               # default; the subject is user:<value>
    groups_claim: groups               # default
    session_max_age: 12h               # default
    session_idle_timeout: 2h           # default; not longer than session_max_age
```

`external_url` must be set when `auth.oidc` is set. A default port is dropped (`:443` for `https`, `:80` for `http`), and the scheme and host are put in lower case, so the value is the same as the `Origin` header a browser sends and the redirect URI is the same every time. With `https`, the cookies are `Secure` and their names start with `__Host-`.

## Set up the provider

- Add the redirect URI `<external_url>/auth/callback`, for example `https://rm.example.com/auth/callback`.
- Allow the scopes in `scopes`.
- Put the `groups` claim (or your `groups_claim`) in the **ID token**. The login reads groups only from the ID token. The roles in `auth.roles` map these groups.
- When `subject_claim` is `email`, a token with `email_verified: false` is refused.
- For bearer JWTs from scripts: the token's `aud` must be one of `audiences`. Give the client of the script that audience at the provider.

## How a login works

1. The browser opens `GET /auth/login?return_to=/some/path`. `return_to` is optional, and it must be a path on this service; anything else goes to `/`.
2. The service sends the browser to the provider (code flow with PKCE S256). The provider sends it back to `/auth/callback`.
3. The service checks the ID token, makes a session, sets the session cookie (`rm_session`, or `__Host-rm_session` with `https`) and sends the browser to `return_to`.

A started login is kept for 10 minutes, in its own cookie (`rm_login_<8 hex characters>`, or `__Host-rm_login_<...>` with `https`). So several tabs of one browser can log in at the same time.

About 10 000 started logins are kept. When there are 10 000, a new one drops the oldest one. So a flood of started logins cannot lock users out. But a login started during a very fast flood may be dropped, and then the user must start it again. The limit is soft: starts do not wait for each other, so for a moment there can be a few more rows than 10 000 (at most one more per start that runs at the same time).

## Session rules

- A session ends 12 hours after login (`session_max_age`), or after 2 hours with no request (`session_idle_timeout`). Without `auth.oidc`, these 2 times cannot be changed.
- The groups of a provider login are read once, at login. To get new groups, log in again. A new login in the same browser ends its old session.
- No refresh token is kept. The database keeps only the SHA-256 of the session id.
- `POST /auth/logout` ends the session and clears the cookie (`204`). It needs the CSRF header, like every change.

## CSRF rule

A change (`POST`, `PUT`, `PATCH`, `DELETE`) made with the session cookie needs the header `X-CSRF-Token`. Its value is `csrf_token` from `GET /v1/me`. Without it, or with a wrong value, the answer is `403`. When the request has an `Origin` header, it must be `external_url`, else the answer is `403`. Without `external_url`, the `Origin` is checked only at the login with a token.

A request with an `Authorization: Bearer ...` header (the word `Bearer` in any case) never uses the cookie. So a bad bearer token with a good cookie gets `401`. Another `Authorization` scheme, such as `Basic` from an auth proxy in front of the service, does not hide the cookie; the CSRF rule above still applies to it.

## Login order

The service tries these in order, and the first one that knows the request wins: the Authenticators added with `server.WithAuthenticator`, then provider JWTs, then static tokens, then the session cookie. A JWT from our issuer that fails a check gets `401`; it is not passed on to the static tokens.

## When the provider is down

The service starts anyway. It tries the provider again every 30 seconds, on every replica. Until it works, `/auth/login` answers `503` and JWTs from the provider get `401`. Static tokens and existing sessions still work. `/readyz` does not wait for the provider.

## When login is off

With no `auth.oidc`, `GET /auth/login` and `GET /auth/callback` answer `404`. With no static token, `POST /auth/token-login` answers `404`. With neither of them, the UI says "Browser login is not configured on this server".

## End the sessions of a user

There is no API for it. Run this SQL in the service's database:

```sql
DELETE FROM sessions WHERE subject = 'user:<email>';
```

For a static token, the subject is `token:<name>`. Or change the token.

## Metrics

- `runtime_manager_logins_total{result="ok"|"failed"}`: finished browser logins. `failed` also counts failed attempts by anyone, with no login (a bad callback URL, a start while the provider is down), so do not alert on it alone.
- `runtime_manager_sessions_active`: live sessions. The leader counts them every minute. Only the leader counts it; other replicas show 0. Use max() across replicas. The leader also deletes the old sessions and started logins every hour.
- `runtime_manager_oidc_ready`: 1 once this replica reached the provider, else 0. It stays 0 when login is off.

