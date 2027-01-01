# One admin login, no roles

Status: approved 2027-01-01. Target release: 0.8.0 (breaking). The owner does not want compatibility code: nobody else uses this yet.

## 1. Problem

runtime-manager has 3 roles, groups that map to the roles, static tokens that have groups, SSO with groups from a claim, and 2 adapters to replace all of it. To log in with one token, the config needs this:

```yaml
auth:
  static_tokens:
    - {name: admin, token_env: RM_ADMIN_TOKEN, groups: [admins]}
  roles:
    admin: [admins]
```

This has 3 problems:

1. **It is hard to understand.** A person who wants to log in must first learn about tokens, groups and roles.
2. **The roles do not help a team.** They are global. There is no role for one team or one cluster, so an operator can change every cluster.
3. **The service is not public.** A few people who run the clusters use it, over a port-forward or an internal address. They all need full control.

## 2. Goal and non-goals

**Goal:** one admin token. Who has it can do everything. Who does not have it can do nothing. The config needs no line for it.

**Non-goals:**
- A server with no login. See approach B.
- Names of people in the audit log.
- Read-only access.
- SSO in runtime-manager. A proxy in front can ask for SSO first, and runtime-manager then still asks for the token.
- Several tokens. A script uses the admin token.

## 3. Approaches

| | What | Trade-off |
|---|---|---|
| A. One admin token (chosen) | One secret from the env. The login page and the API take it. No role, group or SSO. | Little to learn and to configure. People share one secret, and the audit log cannot say who made a change. |
| B. No login | Who reaches the address can do everything. | Nothing to configure. But by default every pod of the cluster reaches a ClusterIP Service. One bad pod could then install anything on every cluster. |
| C. One admin token, and SSO where every user is an admin | As A, and `auth.oidc` stays with no groups. | The audit log keeps names. But a wrong provider setting makes every employee an admin, and most of the login code stays. |

## 4. Design

### Config

- The `auth` block is removed. The server does not start when the config still has it, and the error says what to do: remove `auth`, and put the admin token in `RM_ADMIN_TOKEN`. To ignore the block would be wrong: someone could believe that their SSO or their read-only users still work.
- New key `admin_token_env`, default `RM_ADMIN_TOKEN`, next to `database_url_env` and `db_key_env`.
- The server does not start when that env var is empty or has fewer than 32 characters. There is no limit on wrong tries, so a short token is easy to guess. The error names the env var and the minimum, and never shows the token.
- The chart does not make a token. A chart that ArgoCD renders would make a new one at every sync.
- `external_url` stays, and stays optional. It makes the cookie `Secure` and fixes the allowed `Origin`.

So the env Secret of the install guide is enough, and the chart needs no value for the login.

### Login

What stays, with the same rules as today:

- `POST /auth/token-login` takes the token and sets the session cookie. A session ends after 12 hours, or after 2 hours with no request.
- `Authorization: Bearer <token>` for scripts.
- The CSRF header and the `Origin` check for a change that is made with the cookie.
- The token is compared in constant time. The database has only the hash of a session id.
- The 2 times of a session are fixed. There is no setting for them.
- A session is tied to the token. When the token changes, all sessions end.

The last rule becomes the rule for **every** session. So a session that SSO started on 0.7.0 does not work on 0.8.0.

What is removed: `GET /auth/login`, `GET /auth/callback`, JWTs of a provider, and the page that says that login is not configured.

### API

- A request is logged in or not. Each route needs the login, except the 3 that check the request in another way or change nothing: `POST /auth/token-login`, the approval callback and the sync call of a catalog source.
- The sync call of a catalog source stays open, because a git webhook cannot log in. It changes no setting and shows no data.
- With no login, nothing is readable. The pages show cluster addresses, addon values and the audit log.
- `403` is left only for the CSRF and `Origin` checks.
- `GET /v1/me` has only `csrf_token`. `subject`, `groups` and `roles` are removed.

### Audit log and events

The actor of a change by a person or a script is `admin`. The other actors stay: `system:refresh`, `system:auto-install` and `gate:<name>`. Old rows keep their names, for example `token:admin`. The approval and event contracts do not change: `actor` is then `admin`.

### Free-form values

An addon has the flag `allow_freeform_values`: may a user set values that the schema does not know? An admin always may. With only an admin, the flag does nothing, so it is removed from the API, the catalog contract, the catalog files and the UI. The **Free-form values** box is always there on the install page. A catalog file that still has the flag is an error of that addon, and the addon keeps its last good state.

### Adapters

`Authenticator` and `Authorizer` are removed, with `Principal`, `Action`, `server.WithAuthenticator`, `server.WithAuthorizer` and the conformance test of an Authenticator. 7 adapters are left: `CatalogSource`, `ClusterInventory`, `ApprovalGate`, `EventSink`, `CredentialStore`, `ClusterAuthStrategy` and `Driver`.

`ClusterAuthStrategy` has a similar name, but it is how ArgoCD logs in to a cluster. It does not change.

### UI

- Every button and page is always there. The role checks and the "not allowed" page are removed.
- The sidebar shows **Log out**, and no name or role.

### Database

**No migration.** The server stops using the table `login_states`, the column `groups` of `sessions` and the column `allow_freeform_values` of `addons`. So `helm rollback` to 0.7.0 works, with the old values. The next version that has a migration removes them.

### Metrics

`runtime_manager_oidc_ready` is removed. `runtime_manager_logins_total` and `runtime_manager_sessions_active` stay.

### Chart

The `auth` example, the check for `external_url` with SSO and its tests are removed. The default values then start a server that a person can log in to.

## 5. Upgrade

1. Check that the env Secret has `RM_ADMIN_TOKEN` with at least 32 characters. For another name, set `admin_token_env`.
2. Remove `auth` from the config.
3. Remove `allow_freeform_values` from catalog files and from a catalog service.
4. Scripts with another token or a JWT: give them the admin token.
5. Upgrade. Browsers that used SSO log in again with the token.

The token is the only lock now, so make it random, for example with `openssl rand -hex 32`.

## 6. Tests

- Config: the default env var, another env var, an empty one, one with 31 and one with 32 characters, and a config with `auth`. No error shows the token.
- Every route except the 3 open ones answers `401` with no login and with a wrong token. The test walks the route list, so a new route is in it by itself.
- A session of an old token, and a session with no tie to the token (as SSO made it), answer `401`.
- A change with the cookie and no CSRF header answers `403`.
- A change writes the actor `admin` in the audit log, the Operation and the event.
- Free-form values install on an addon whose old column says `false`.
- The 0.7.0 server starts on a database that 0.8.0 used.
- UI: log in, a wrong token, log out, a session that ends. Each page shows its buttons.
- End to end: the login test uses the token page, and Dex is removed from the setup.
