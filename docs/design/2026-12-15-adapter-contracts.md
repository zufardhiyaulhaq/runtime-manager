# Adapter contracts: OpenAPI files, an HTTP catalog, and adapter-check

## 1. Problem

runtime-manager talks to outside systems through adapters (`docs/concepts/adapters.md`). A team can write an adapter in 2 ways:

- **In Go**, as a private build that implements an interface in `pkg/adapter` and passes it to `server.Run`. The compiler checks the contract.
- **As an HTTP service**, in any language, behind a built-in type: `http` for the approval gate, the inventory and the access provider, and `webhook` for events.

For an HTTP service, the contract is prose in `docs/concepts/*.md`, private Go structs in `pkg/adapter/*/http` and `pkg/adapter/events/webhook`, and for inventory and access also a free-form extension in `api/openapi.yaml` (`x-inventory-http-protocol`, `x-access-http-protocol`). A service author must copy field names by hand, cannot generate a server stub, and gets no warning when our side changes. There is also no `http` type for the catalog, so a catalog system outside git needs Go code.

## 2. Goals, non-goals, anti-goals

**Goals:**
- One OpenAPI 3.1 file per HTTP adapter: approval, inventory, access, events, catalog. A service author can build a service from the file alone and generate a stub from it.
- A new built-in `http` catalog source that reads a structured JSON catalog.
- Tests that fail when a built-in HTTP adapter and its file stop matching.
- A command, `runtime-manager adapter-check`, that calls a running service and reports where it breaks the contract.

**Non-goals:**
- proto or gRPC.
- HTTP contracts for the adapters that stay Go only: `CredentialStore`, `ClusterAuthStrategy`, `Driver`, `Authenticator`, `Authorizer`.
- A check of the approval callback (the service calling runtime-manager back). The checker sends no `callback_url`.
- A config mode for the checker (`--config` plus an entry name). Flags only.
- Serving the files from the runtime-manager API. They are in the repo and in each release.

**Anti-goals (a failure even if it works):**
- A change of the wire format of the 4 existing adapters. A service built from today's docs must keep working with no change.
- A secret in the checker output: no token, no kubeconfig, no answer body that can hold one.
- An HTTP catalog that skips a rule of the git catalog (broken addon keeps its last good state, a version that is gone becomes `missing`, ownership, and so on).

## 3. Approaches considered

| Choice | Picked | Not picked, and why |
|---|---|---|
| Contract format | OpenAPI 3.1 | proto with gRPC: the adapters already speak JSON over HTTP, the repo already uses OpenAPI and code generation, and gRPC would need its own way to sign callbacks. |
| Catalog contract | Structured JSON (addons with their versions and overlays) | A file snapshot (`{revision, files: [{path, content}]}`): simpler for us, but the file cannot describe what is inside `content`, so a schema check proves little, and the author has to write YAML. |
| Checker | Black-box checks against a running service | Running the Go conformance suites: they need a controller that seeds data, publishes or decides tickets, which an outside service does not give us. The checker reuses their rules where it can. |

The owner picked OpenAPI, all 5 adapters including the catalog, the checker now, and structured JSON for the catalog.

## 4. The contract files

- Path: `api/adapters/<name>.yaml` for `approval`, `inventory`, `access`, `events`, `catalog`. Embedded like `api/openapi.yaml`, so tests and the checker read them from the binary.
- Each file describes the service that the author builds. Paths are relative to the `url` in the runtime-manager config.
- Each file stands alone (no `$ref` to another file), so code generators take it as it is. The catalog file copies the schemas it needs from `api/openapi.yaml`; a test checks that the copies match (section 7).
- `info.version` is the contract version, starting at `1.0.0`. A change that breaks a service needs a new major version and a note in `docs/upgrading.md`.
- Each file says how runtime-manager behaves as a client, as it does today: the time limit (10 seconds; 1 minute for the catalog, as for git), the body size limit of an answer it reads, which status codes it reads, that a `404` means "not found" where the docs say so, and that it follows no redirect (the approval gate is the exception: its client follows redirects today, so its file only says that a service must not redirect). Approval, inventory, access and catalog send `Authorization: Bearer <token>` when `token_env` is set. Events send no token: each call is signed, and the answer body is not read.
- The 2 extensions `x-inventory-http-protocol` and `x-access-http-protocol` in `api/openapi.yaml` are replaced by one line each that points to the new file, so there is one copy of each contract. No client reads them, but the change is noted in `docs/upgrading.md`.
- Each file has at least one example for every request and every answer. The tests use them.

**Unknown fields.** For approval, inventory, access and events, a service must ignore fields it does not know, and runtime-manager ignores fields it does not know in answers. So new optional fields can be added in a minor version. The catalog is strict (section 5).

### What each file holds (the wire format of today, unchanged)

| File | Calls | Notes |
|---|---|---|
| `approval.yaml` | `POST /` with `{operation_id, kind, cluster, instance, actor, approval_ref, summary, callback_url}`, answer `{ref}`. `GET /{ref}`, answer `{state, message}`. | All 8 keys are always sent. `callback_url` (and `instance`, for a change with no instance) can be an empty string, and the file allows it. The callback body and its 2 signature headers are documented in the description, with a link to `/v1/operations/{id}:approval-callback` in `api/openapi.yaml`. The rules from `approval.md` (same ref for the same `operation_id`, answer within 10 seconds, Status works after a decision) are in the description. |
| `inventory.yaml` | `GET /clusters`, answer `{clusters: [...]}`. `GET /clusters/{name}`, answer one cluster or `404`. | |
| `access.yaml` | `POST /kubeconfig` with `{cluster: {name, env, provider, labels, endpoint, access_config}}`, answer `{kubeconfig}` or `404`. | States that the kubeconfig may hold only inline data, as `access-providers.md` says. |
| `events.yaml` | `POST /` with the event envelope `{id, type, time, subject, data}` and the 4 `X-Event-*` headers. | `type` lists today's event types and allows any other string, so a generated server does not refuse a later type. `data` is described per type with its known fields and allows more fields. |
| `catalog.yaml` | `GET /catalog?since=<revision>` | Section 5. |

## 5. The HTTP catalog

### Config

```yaml
catalog_sources:
  - {name: platform, type: http, url: https://catalog.example.com/api, token_env: CATALOG_TOKEN, interval: 5m}
```

`url` is `http://` or `https://`. `token_env` is optional and sent as `Authorization: Bearer <token>`. `interval` works as for git, and so does the sync webhook `POST /v1/catalog-sources/<source>:sync`. The call has 1 minute, as a git fetch has.

`http` becomes a reserved type name, as `git` is: a private build that adds a catalog source whose `Name()` is `http` is refused at start. No release exists yet, so no build can break.

### The call

`GET <url>/catalog?since=<revision>`. `since` is empty on the first fetch after a server starts to lead.

```json
{"revision": "r42",
 "addons": [
   {"name": "ingress", "category": "networking", "target_namespace": "ingress",
    "versions": [{"version": "4.11.0", "status": "default",
                  "artifact": {"repo_url": "https://charts.example.com", "chart": "ingress", "target_revision": "4.11.0"},
                  "default_values": {"replicas": 2}}],
    "overlays": [{"name": "prod", "selector": "env=prod", "priority": 10, "values": {"replicas": 3}}]}]}
```

- An addon holds the writable fields of `Addon` from `api/openapi.yaml`, plus `versions` and `overlays`. A version holds the writable fields of `AddonVersion`, with `version` required. An overlay holds the writable fields of `Overlay`, with `name` required. Read-only fields (`source`, `addon`, `created_at`, `updated_at`) are not allowed.
- **Unchanged.** When `revision` equals `since`, the service may leave out `addons`, and the source returns "unchanged". The source decides by the revision only, never by a missing list. When `revision` differs from `since`, `addons` is required; an answer without it is an error.
- A service may ignore `since` and always send the full catalog. The source then compares the revision itself.
- An empty `addons` list is a failed fetch, like an empty git folder. So a broken service cannot mark the whole catalog `missing`.

### How it is applied

The `http` source turns the JSON into the same `CatalogFile` list a git source gives: `addons/<a>/addon.yaml`, `addons/<a>/versions/<v>.yaml`, `addons/<a>/overlays/<o>.yaml`, each written as JSON (valid YAML). The core then applies it with the git rules, with no change to the core. So everything in "How a sync applies the files" in `git-catalog.md` holds for HTTP too.

**Strict, like files.** The source copies every field of an addon, a version or an overlay into its file as it came, and drops none. The core reads files with unknown fields refused, so an unknown field makes the addon broken, as an unknown field in a git file does. Dropping it in silence could lose a value that the author meant to set. A bad value (for example default values that fail the schema) also breaks only that addon, through the core's own checks.

**Whole-answer errors** (the source fails the fetch, nothing changes). The source checks these itself, because the file list cannot carry them to the core: a body that is not JSON, a key that is set twice in one object at any depth, a body that is not valid UTF-8, an escape that is half of a surrogate pair, more than 10,000 addons, versions and overlays in total (the file limit of a git source), no `revision`, an empty `addons` list, no `addons` list with a new revision, an addon with `versions` or `overlays` missing or null, 2 addons with the same name, 2 versions or 2 overlays with the same name in one addon, a version with no `version` or an overlay with no `name`, or a name that cannot be a path segment (empty, holds `/`, or is `.` or `..`). These are contract errors: a correct service never sends them, and the error names the addon and the rule. A JSON reader in Go keeps the last of 2 equal keys and replaces bad text, so the core would not see what it refuses in a git file. That is why the source checks the body itself. Top-level names are exact: `Addons` does not set or override `addons`, and an unknown top-level field is ignored. Both lists are required in each addon, and `[]` means "none". A sync marks every version `missing` and deletes every overlay that is not in the lists, so a service whose query fails and gives null must not look like a service with none. The public `CatalogSnapshot` type does not change.

## 6. adapter-check

```
runtime-manager adapter-check <approval|inventory|access|events|catalog> --url <url>
    [--token-env NAME] [--secret-env NAME] [--request FILE] [--create-ticket] [--wait 5m]
```

It prints one line per check, `PASS`, `FAIL` or `SKIP`, with a short reason, and exits `1` if any check fails. A schema error names the JSON path and the rule, never the value. It never prints a token, a kubeconfig or an answer body. Each call has the same time limit as the server (10 seconds, or 1 minute for the catalog), and a slower answer fails its check.

| Kind | Checks | Side effects |
|---|---|---|
| inventory | `GET /clusters` matches the file; names are set, used once and DNS labels; labels are valid; `GET /clusters/<each>` equals its list entry (at most 20); an unknown name answers `404`. | None. |
| access | Needs `--request FILE`, a JSON file with the request body for a cluster the service knows (`{cluster: {...}}`, as the server would send it). The checker first checks the file against `access.yaml`. Then `POST /kubeconfig` matches the file, and the kubeconfig passes `pkg/adapter/kubeconfig` (inline data only). The same body with the name `adapter-check-missing` and the server `https://adapter-check.invalid` answers `404`. When it answers `2xx` and the file has a non-empty `access_config`, this check is `SKIP`: the service may find the kubeconfig by `access_config`. | Gets a real admin kubeconfig. It is checked in memory and thrown away. |
| approval | Needs `--create-ticket`, or it refuses to run. It sends all 8 keys, with `callback_url` empty. `POST /` gives a ref; the same request again gives the same ref; `GET /{ref}` gives a valid state. With `--wait`, it polls until a person decides, then checks that Status still gives the decision. | Opens one ticket with kind `install`, cluster and instance `adapter-check`, and a summary that says it is a test. |
| events | Needs `--secret-env`. A signed test event of type `adapter.check` is taken (`2xx`); the same event again is taken; an event with a bad signature is refused; an event with a timestamp older than 5 minutes is refused. | Sends 4 test events. |
| catalog | `GET /catalog` matches the file; the JSON turns into files that the core's catalog parser accepts, with no broken addon; `GET /catalog?since=<revision>` is unchanged. | None. |

A refused bad signature or old timestamp is a `FAIL`, not a warning: a receiver that takes unsigned events can be fed fake ones. `adapter.check` is a new event type that only the checker sends; it goes in the `events.yaml` enum, and its description says a receiver may drop it.

## 7. Keeping code and files in step

Go tests, with `kin-openapi` (already used by the API tests):

- For each built-in HTTP adapter, a test server records the request the adapter sends and checks it against the file: method, path, headers and body.
- The test server answers with each example from the file, and the adapter must accept it. It answers with each documented error status, and the adapter must give the documented error.
- Events: an event of every type in the enum, built the way the core builds it, matches the file. A test fails when the core emits a type that is not in the enum.
- Catalog: the copied schemas in `catalog.yaml` match the writable part of `Addon`, `AddonVersion` and `Overlay` in `api/openapi.yaml`.
- Each file is valid OpenAPI 3.1: a Go test like `TestOpenAPIValid` (`internal/api/base_test.go`) loads and validates it, so `make check` covers it.
- The HTTP catalog source has its own tests for the 4 cases of `conformance.CatalogSource` (first fetch, unchanged, new publish, cancelled context). That suite cannot run it, because its `Publisher` publishes raw YAML files and compares the bytes. Every whole-answer error in section 5 has a test.

## 8. Docs

- `docs/concepts/adapters.md`: a section "Write an adapter service" that links the 5 files and `adapter-check`.
- Each concept doc (`approval.md`, `inventories.md`, `access-providers.md`, `events.md`) links its file. The file is the contract; the prose explains it.
- New `docs/concepts/http-catalog.md` for the HTTP catalog, which links to `git-catalog.md` for the shared rules.
- `docs/reference/adapter-check.md` for the command.
- `docs/upgrading.md`: the new catalog type and the reserved name `http`, the new event type `adapter.check`, the new command, and the 2 replaced extensions in `api/openapi.yaml`.
- Fix `approval.md`: with an empty `callback_base_url`, `callback_url` is sent as an empty string, not left out.
- `events.md`: a receiver must refuse a bad signature and a timestamp more than 5 minutes from its clock, as the approval callback does. adapter-check tests both, so the docs must ask for both.

## 9. Left to the builder

- The library for the schema check at run time in the catalog source and the checker (`kin-openapi` is the default).
- The body size limit of the catalog answer (at least 32 MiB).
- How the 5 files share common parts, as long as each file stands alone when published.
- The exact wording of check lines.
- The order of the work, and whether it lands in one pull request or more.
