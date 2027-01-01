# Login

There is one login: the **admin token**. Who has it can do everything. Who does not have it sees nothing. There are no users, no roles and no SSO.

So treat the token like the admin password of all your clusters, and do not expose runtime-manager to the internet. Use a port-forward or an internal address. If you want SSO, put a proxy that asks for it in front. runtime-manager then still asks for the token. The proxy must not send its own `Authorization: Bearer` header to runtime-manager: that header is checked as the admin token, so every request after the login gets `401`.

## The token

The token is in the env var `RM_ADMIN_TOKEN`. With the chart, it is a key of the Secret in `existingSecret`. The config needs no line for it. For another env var, set `admin_token_env`.

- It needs at least 32 characters, or the server does not start. There is no limit on wrong tries, so make a random one, for example with `openssl rand -hex 32`.
- To change it, change the Secret and restart the pods. All sessions then end. Scripts need the new token too.

## In the browser

Open runtime-manager and paste the token in the login page. With the names of the [install guide](install.md), this command prints it:

```console
kubectl -n runtime-manager get secret runtime-manager-env -o jsonpath='{.data.RM_ADMIN_TOKEN}' | base64 -d; echo
```

- The browser gets a session cookie. It does not store the token.
- A session ends 12 hours after the login, or after 2 hours with no request. These times cannot be changed.
- A new login in the same browser ends its old session. **Log out** ends the session too.
- `external_url` is not needed. When it is set, the login works only at that address. Set it when a proxy in front changes the `Host` header, or when people use `https`: the cookie is then `Secure` and its name starts with `__Host-`.

## In a script

Send the same token with each request:

```console
curl -H "Authorization: Bearer $TOKEN" http://localhost:8080/v1/clusters
```

## The audit log

The actor of every change is `admin`, from a browser and from a script. So the audit log says what changed and when, but not which person did it. Changes that runtime-manager makes by itself have another actor, for example `system:auto-install`.

## What needs no login

- `POST /auth/token-login`: the login itself.
- `POST /v1/operations/{id}:approval-callback`: it has a signature. See [Approval](../concepts/approval.md).
- `POST /v1/catalog-sources/{name}:sync`: a git webhook cannot log in. It only starts a read of a source that you have, and shows no data.
- The pages and files of the UI. They hold no data.
- `/healthz`, `/readyz` and `/metrics`, on their own port.

## CSRF rule

A change (`POST`, `PUT`, `PATCH`, `DELETE`) made with the session cookie needs the header `X-CSRF-Token`. Its value is `csrf_token` from `GET /v1/me`. Without it, or with a wrong value, the answer is `403`. When the request has an `Origin` header, it must be `external_url`, else the answer is `403`. Without `external_url`, the `Origin` is checked only at the login.

A request with an `Authorization: Bearer ...` header (the word `Bearer` in any case) never uses the cookie. So a bad token with a good cookie gets `401`. Another `Authorization` scheme, such as `Basic` from a proxy in front of the service, does not hide the cookie. The CSRF rule above still applies to it.

## End all sessions

Change the token, or run this SQL in the service's database. It keeps only the SHA-256 of each session id.

```sql
DELETE FROM sessions;
```

## Metrics

- `runtime_manager_logins_total{result="ok"|"failed"}`: logins in the browser. Anyone who reaches the service can make `failed` go up.
- `runtime_manager_sessions_active`: live sessions. The leader counts them every minute, and the other replicas show 0, so use `max()` across replicas. The leader also deletes old sessions every hour.
