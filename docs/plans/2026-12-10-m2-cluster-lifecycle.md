# M2 cluster lifecycle: implementation plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** everything that happens to a cluster after its first onboarding: 3 more login strategies, new login material, token rotation, a moved endpoint or a renewed CA, offboarding in 2 modes, managed namespaces, capability queries, and addons that install themselves at onboarding.

**Architecture:** one new package, `internal/clusterlogin`, builds the ArgoCD login for a cluster from its endpoint, its strategy and its credential refs, and writes it to ArgoCD. Onboarding, `argocd-auth`, `:rotate-token`, the endpoint change and the hourly credential refresh all go through it. Offboarding and the namespaces Application run in the reconciler, like installs. Login material sent inline lives only in the memory of one request.

**Tech stack:** as M1 (Go 1.26, `pgx/v5`, `client-go`, kin-openapi in tests). New: a `k8s-secret` CredentialStore on `client-go`, a Helm chart `charts/system-namespaces`.

**Spec:** [docs/design/2026-12-08-runtime-manager-design.md](../design/2026-12-08-runtime-manager-design.md) §9 (onboard table, offboard, retire, endpoint, namespaces), §11. Roadmap: [2026-12-09-v1-roadmap.md](2026-12-09-v1-roadmap.md). M1 plan: [2026-12-09-m1-core-loop.md](2026-12-09-m1-core-loop.md).

## Global Constraints

All M1 Global Constraints still apply. In addition:

- Login material (token, client key, client cert) sent inline is **never stored**: not in Postgres, not in an Operation's `params`, not in an audit row, not in a log, not in an API response. Refs (`<scheme>://...`) are stored; the bytes behind them are not.
- Migrations are append-only: M2 adds `0002_cluster_lifecycle.sql` and never edits `0001`.
- Every new endpoint goes into `api/openapi.yaml` and the route table in `internal/api/routes.go`; `TestEveryOperationHasAction` keeps passing and every API test validates its response against the spec.
- The ArgoCD cluster record keeps the name `clusters.name`. Applications keep `destination.name`, so no flow in M2 rewrites an Application because an endpoint or login changed.
- An Application is deleted only by an uninstall or an offboard Operation (M1 rule, spec §13).
- The e2e uses 2 target clusters (`rm-target-1`, `rm-target-2`) and the same pinned ArgoCD and kind versions as M1.
- ArgoCD cluster records are found with `GET /api/v1/clusters?name=` or `?server=` (a list), never with a GET by name: ArgoCD answers `403` for a name it does not have. An empty list means "not there"; a `403` is an error; a `401` is worker-wide (M1). Records are deleted by server URL, never by name: a delete by name removes every record with that name.
- The ArgoCD token needs `clusters: get, create, update, delete` on `*`. The README lists the full ArgoCD RBAC policy (the one `test/e2e/setup.sh` already uses). A token without `clusters, get` sees every cluster as missing.
- The new cluster operations (`argocd-auth`, `:rotate-token`, `argocd-endpoint`, offboard) are admin-only. Namespace writes are operator.

ArgoCD v3.6.6 facts this plan relies on (read from its source; the e2e confirms them):

| Fact | Effect here |
|---|---|
| Cluster create (with or without upsert) and update call the target API server's version endpoint before saving. An unreachable server fails the call and nothing is saved. | No wait for `connectionState`; a failed create changes nothing. |
| Records are keyed by server URL. A create with an existing name and a new server adds a second record. Upsert overwrites any record at the same server, whatever its name. | Endpoint change creates first, then deletes old records by server (D11). Every create checks the server first (D12). |
| Two records with one name make Applications with that `destination.name` report a duplicate-name error. | The window between create and delete stays short, and leftovers are cleaned (D11). |
| GET redacts `caData`, `certData`, `keyData`, `bearerToken`, `execProviderConfig`. `updatedFields` replaces `config` as one block. | Every rewrite sends a full login (D1). Tests check the CA through the fake or the audit row, not by reading ArgoCD. |
| Deleting a cluster record does not touch its Applications. | Offboarding deletes Applications first. |

**Execution:** subagent-driven (`superpowers:subagent-driven-development`): a fresh implementer and a fresh reviewer per task, then one review of the whole branch. Every task reviewer checks Global Constraint 1 (inline material never stored) for the code that task adds.

**The cycle for every task:** write the listed tests, run them and see them fail, implement, run them and see them pass, run `make check`, then commit with `git commit -s`.

## Design decisions this plan makes

The spec leaves these open. Each one is a ruling; change it here before Task 1 if you disagree.

| # | Decision | Why |
|---|---|---|
| D1 | Any flow that rewrites the ArgoCD cluster record calls the strategy's `Login` again. ArgoCD redacts secrets on read, and we never store them, so there is nothing else to send. | One code path for onboarding, `argocd-auth`, rotate, endpoint change and refresh. |
| D2 | `Login` needs no request input when every secret is a ref, the strategy is `exec`, or the strategy is `serviceaccount-token` and the access provider gives a kubeconfig from a stored ref. Otherwise the call must carry `material` and/or `access.kubeconfig` again, or it fails with `422`. The hourly refresh cannot carry input: when a ref of such a cluster changes, it pushes nothing, sets `last_error` to "a ref changed, but this login needs inline material: call PUT argocd-auth with material", and keeps the old hash so the error stays until someone acts. | Follows from D1 and "never stored". ArgoCD cannot update the CA alone. |
| D3 | `PATCH .../argocd-endpoint` runs inside the request (a few seconds: one create and one delete) and still records an Operation (`update-endpoint`). Its `params` hold the old and new endpoint only, never material. `argocd-auth` and `:rotate-token` are synchronous too (`200`). Offboarding is a normal async Operation (`202`). No flow waits for `connectionState`. | Inline material may exist only in the memory of the request that carried it. In M3, a gated endpoint change runs later from `params`, so a cluster whose login needs inline material gets `422` ("a gated endpoint change needs a login built from refs"); M2 changes nothing for that. |
| D4 | The CA can be `argocd_endpoint.ca_data` (base64 PEM) or the new `argocd_endpoint.ca_ref`, not both. `client-cert` reads its PEM bundle (cert + key) from `argocd_endpoint.client_cert_ref`, or from inline `material`. `provided-token` reads `auth.config.token_ref`, or inline `material`. | Matches spec §6 (client cert ref on the endpoint) and §9 (CA as a ref). |
| D5 | The refresh compares a SHA-256 over the bytes of every ref the cluster uses (`clusters.refs_hash`), not the login itself. | A `serviceaccount-token` login cannot be rebuilt each hour without a kubeconfig; the refs can be read. |
| D6 | `serviceaccount-token` token Secrets carry the label `runtime-manager.io/token-for=<sa>`. A rotation creates `<sa>-token-<8 hex>`, pushes it to ArgoCD, then deletes every other token Secret of that ServiceAccount. The M1 name `<sa>-token` is still found and reused. | Stateless: nothing about the current Secret is stored. |
| D7 | Offboarding sets every instance `desired=false` in the API transaction (generation +1, running instance Operations superseded). The reconciler does the deletes. After `OFFBOARDED` the instance rows stay `DISABLED`, so a later onboarding of the same name installs nothing by itself. | Keeps history; makes "offboard, onboard elsewhere, adopt" (M3) start from known rows. |
| D8 | The namespaces Application is `<cluster>-namespaces` and uses the **default** version of the catalog addon `system-namespaces`. The instance name `namespaces` is reserved (`422`). Every Namespace object in the chart carries `argocd.argoproj.io/sync-options: Prune=false,Delete=false`. | Spec §9 namespaces; `Delete=false` keeps namespaces when the Application itself is deleted at offboarding. |
| D9 | `GET /v1/clusters/{c}/namespaces/{ns}` is added (not in spec §8) so a caller can read the ETag before a `PUT` or `DELETE`. | Every write needs `If-Match`. |
| D10 | `install_selector` installs run with the onboarding caller as actor, only on the call that moves the cluster to `READY`. Failures do not fail onboarding; they are listed in the response field `auto_installs`. | Spec: "onboarding only"; onboarding is not an Operation. |
| D11 | A server change creates the new record first, then deletes every record named `<cluster>` whose server is not the new one, by server URL. There is no restore. If the create fails, nothing changed. If a delete fails, the row still moves to the new endpoint (ArgoCD has a working record there), the Operation ends `FAILED` with "new endpoint is live; old record at <server> was not deleted; Applications report a duplicate name until it is gone", and a PATCH with the same endpoint finishes the cleanup. | ArgoCD checks the server before it saves, and keys records by server. The cleanup also removes leftovers of any earlier failed change. Replaced later: only records at the servers in `record_servers` are deleted (design, section 9). |
| D12 | Before any create (onboarding and endpoint change), `List ?server=<server>`. A record with another name returns `409` "server already registered as <name>". A record with our name is upserted. No record: a plain create (no upsert). | Upsert at a server overwrites another cluster's login. |
| D13 | The k8s-secret store needs a non-empty `namespaces` list; with none it refuses every ref. | Fails closed: the service identity can often read far more Secrets than it should hand out. |
| D14 | The `exec` strategy has unit tests only. The kind e2e has no exec plugin or cloud identity to run it against. | Cost; the JSON keys sent to ArgoCD are what can break, and the unit tests pin them. |

## Review Focus

1. **Inline material leaks into storage.** Expected: after onboarding, `argocd-auth` and an endpoint change with inline `material`, the sentinel value appears in no column of `clusters`, `operations` or `audit_log`, in no response body and in no log line. Test: Task 3 `TestInlineMaterialNeverStored`, Task 6 `TestEndpointMaterialNeverStored`.
2. **An endpoint change to a server ArgoCD cannot reach.** Expected: the call returns `502`, the Operation ends `FAILED`, ArgoCD still has exactly one record for the cluster (old server, old config), no Application is touched, and the cluster row keeps the old endpoint. Test: Task 6 `TestEndpointBadServerChangesNothing`; e2e `TestE2EEndpointBadServerChangesNothing`. A related case, the old record that cannot be deleted, is pinned by Task 6 `TestEndpointOldRecordLeftThenCleaned`.
3. **A rotation that fails after the new token Secret exists.** Expected: the old token stays valid and in ArgoCD, the call returns `502`, and a retry succeeds and leaves exactly one token Secret. Test: Task 5 `TestRotateFailsKeepsOldToken`.
4. **The reconciler racing an offboard.** Expected: once a cluster is `OFFBOARDING`, no pass creates or updates any of its Applications, and an instance Operation that was running ends `SUPERSEDED`. Test: Task 8 `TestNoUpsertWhileOffboarding`.
5. **A namespace removed from the service, or the cluster offboarded with `mode=uninstall`.** Expected: the Namespace and its workloads stay on the cluster. Test: Task 9 `TestNamespaceChartKeepsNamespaces` (chart file check); e2e `TestE2ENamespacesSurvive`.

## File structure

```
internal/store/migrations/0002_cluster_lifecycle.sql
internal/store/namespaces.go                 namespace rows
internal/clusterlogin/                       Login, RefsHash, Push
internal/clusterops/                         argocd-auth, rotate, endpoint change, offboard start
internal/reconcile/refresh.go                hourly refs re-read
internal/reconcile/offboard.go               offboard steps
internal/reconcile/namespaces.go             <cluster>-namespaces Application
internal/api/clusterops.go, namespaces.go    new handlers
pkg/adapter/credential/k8ssecret/            k8s-secret CredentialStore
pkg/adapter/credential/credtest/             shared CredentialStore test suite
pkg/adapter/authstrategy/clientcert/, providedtoken/, exec/
charts/system-namespaces/                    Chart.yaml, values.yaml, templates/namespaces.yaml
test/e2e/                                    2 targets, chart server, M2 flows
```

---

### Task 1: Migration, cluster and Operation fields

**Files:** create `internal/store/migrations/0002_cluster_lifecycle.sql`; change `internal/store/clusters.go`, `internal/store/operations.go`, store tests; fix the out-of-date "oapi-codegen" wording in spec §8 and §14 (M1 deferred minor).

**Interfaces:**
- Produces:
  - `Operation.Params json.RawMessage` (`db:"params" json:"params"`, default `{}`); `CreateOperation` stores it.
  - `Cluster.RefsHash string` (`json:"-"`), `Cluster.RefsCheckedAt *time.Time` (`json:"-"`), `Cluster.LastError string` (`json:"last_error"`).
  - `(*Tx).SetClusterLogin(name string, ep adapter.Endpoint, authConfig json.RawMessage, refsHash string) (Cluster, error)`: bumps `rv`, clears `last_error`.
  - `(*Store).SetClusterRefs(ctx, name, refsHash, lastError string) error`: sets `refs_checked_at = now()`, does not bump `rv`.
  - `(*Store).SetClusterError(ctx, name, msg string) error`: no `rv` bump.

```sql
ALTER TABLE operations ADD COLUMN params jsonb NOT NULL DEFAULT '{}';
ALTER TABLE clusters ADD COLUMN refs_hash text NOT NULL DEFAULT '';
ALTER TABLE clusters ADD COLUMN refs_checked_at timestamptz;
ALTER TABLE clusters ADD COLUMN last_error text NOT NULL DEFAULT '';
```

- [ ] **Tests:**
```go
TestMigrate0002Idempotent        // Migrate twice; MigrationNames ends with "0002_cluster_lifecycle.sql"
TestOperationParamsRoundTrip     // CreateOperation{Params: {"mode":"orphan"}} → GetOperation has the same params
TestSetClusterLoginBumpsRV       // rv+1, endpoint and auth_config replaced, refs_hash set, last_error ""
TestSetClusterRefsKeepsRV        // rv unchanged, refs_checked_at set
```
- [ ] **Run, see fail. Implement. Run, see pass.** The openapi `Cluster` schema gets `last_error`; `Operation` gets `params` (object).
- [ ] **Commit:** `feat: add cluster login and operation params columns`.

### Task 2: Adapter additions, k8s-secret store, config

**Files:** change `pkg/adapter/adapter.go`, `internal/config/config.go`, `pkg/server/server.go` (register `k8s-secret` when its config section is present); create `pkg/adapter/credential/k8ssecret/k8ssecret.go`, `pkg/adapter/credential/credtest/credtest.go`, tests.

**Interfaces:**
- Produces in `pkg/adapter`:
  - `Endpoint.CARef string` (`json:"ca_ref,omitempty"`).
  - `LoginInput.Material json.RawMessage` (request-only, never stored) and `LoginInput.CA []byte` (the resolved CA PEM, set by the core).
  - `type TokenRotator interface { Rotate(ctx context.Context, in LoginInput) (cfg argocd.ClusterConfig, finish func(context.Context) error, err error) }`: `finish` deletes the old token; it is called only after ArgoCD accepted `cfg`.
  - `type Cleaner interface { Cleanup(ctx context.Context, in LoginInput) error }`: removes what the strategy created on the cluster.
  - `type RefLister interface { Refs(c ClusterInfo) []string }`: the CredentialStore refs a strategy reads (the core adds `ca_ref` and `client_cert_ref` itself).
- Produces `k8ssecret.New(o Options) adapter.CredentialStore` with `Options{Clientset kubernetes.Interface; Namespaces []string}`; scheme `k8s-secret`; ref `k8s-secret://<namespace>/<name>/<key>`. `Get` reads one key; `Put` creates or updates the Secret's key; `Delete` removes the key and the Secret when it has no keys left. A namespace outside `Namespaces` is an error. `k8ssecret.Clientset(kubeconfigPath string) (kubernetes.Interface, error)`: `""` means in-cluster.
- Produces `credtest.Run(t *testing.T, s adapter.CredentialStore, ref func(name string) string)`: put, get, overwrite, delete, get-after-delete is an error, a ref of another scheme is an error.
- Config:
```yaml
credential_stores:
  k8s_secret:              # absent = store not enabled
    kubeconfig_path: ""    # "" = in-cluster
    namespaces: [rm-e2e]   # required, non-empty (D13)
reconcile:
  credential_refresh: 1h   # default
```
  `config.Load` refuses a `k8s_secret` section with an empty `namespaces` list, and any duration `<= 0` (M1 deferred minor: `interval: 0s` panicked). `k8ssecret.New` also refuses an empty `Namespaces`.

- [ ] **Tests:**
```go
TestDBStoreConformance           // credtest.Run on the db store (M1 store passes unchanged)
TestK8sSecretConformance         // credtest.Run on k8ssecret with a fake clientset
TestK8sSecretBadRef              // "k8s-secret://ns/name" (no key) → error naming the format
TestK8sSecretNamespaceNotAllowed // Namespaces ["a"], ref in "b" → error
TestConfigCredentialStores       // section parsed; absent → nil
TestConfigK8sSecretNeedsNamespaces // section with namespaces: [] → error naming the field
TestConfigRejectsZeroDuration    // interval: 0s → error naming the field
```
- [ ] **Run, see fail. Implement. Run, see pass.**
- [ ] **Commit:** `feat: add k8s-secret credential store and login adapter interfaces`.

### Task 3: clusterlogin, and onboarding on top of it

**Files:** create `internal/clusterlogin/login.go`, `push.go`, tests; change `internal/argocd/client.go`, `internal/argocd/argocdfake/fake.go`, `internal/reconcile/worker.go` (M1 version read), `internal/onboard/onboard.go`, `pkg/adapter/authstrategy/satoken/satoken.go`, `pkg/server/server.go`, `api/openapi.yaml`; create `README.md` (ArgoCD RBAC; the repo has none yet).

**Interfaces:**
- Consumes: Task 1 `SetClusterLogin`; Task 2 `LoginInput.CA`, `Material`, `RefLister`, `Endpoint.CARef`.
- Produces:
```go
type Deps struct {
    Strategies map[string]adapter.ClusterAuthStrategy
    Access     map[string]adapter.ClusterAccessProvider
    Creds      adapter.CredentialStore
}
type Input struct { Kubeconfig []byte; Material json.RawMessage } // request-only
type Result struct { Config api.ClusterConfig; RefsHash string; Kubeconfig []byte }
type Error struct { Status int; Msg string } // 422 bad or missing input, 502 cluster failed

func (d Deps) Login(ctx context.Context, cl store.Cluster, ep adapter.Endpoint, in Input) (Result, error)
func (d Deps) RefsHash(ctx context.Context, cl store.Cluster, ep adapter.Endpoint) (string, error)
func (d Deps) Kubeconfig(ctx context.Context, cl store.Cluster, in Input) ([]byte, error) // nil, nil when the provider has none
func Push(ctx context.Context, c *argocd.Client, next api.Cluster) (stale []string, err error)
var ErrServerTaken = errors.New("server already registered") // wrapped with the other name; maps to 409
```
- `internal/argocd` replaces `GetCluster` and `DeleteCluster` (both by name) with:
```go
func (c *Client) ListClusters(ctx context.Context, name, server string) ([]api.Cluster, error) // GET /api/v1/clusters?name=&server=; empty filters are left out
func (c *Client) CreateCluster(ctx context.Context, cl api.Cluster, upsert bool) (api.Cluster, error)
func (c *Client) DeleteClusterByServer(ctx context.Context, server string) error // DELETE /api/v1/clusters/{server, path-escaped}
```
  `UpsertCluster` goes; its callers use `CreateCluster(.., true)` only after the D12 check. M1's hourly version read in `worker.go` uses `ListClusters(name, "")`; an empty list keeps the M1 "not found" handling.
- `Login`: resolves the CA (`ca_data` or `ca_ref`; both set is `422`), gets a kubeconfig when `NeedsBootstrap()`, calls the strategy with `LoginInput{Cluster, Kubeconfig, Credentials, Material, CA}`, then sets `TLSClientConfig.ServerName` and `ProxyURL` from `ep`, and `CAData` from the resolved CA when there is one. `RefsHash` is SHA-256 over the sorted refs (`ca_ref`, `client_cert_ref`, `RefLister.Refs`) and the bytes each one returns.
- `Push` (D11, D12): `ListClusters("", next.Server)`. A record with another name returns `ErrServerTaken`. A record with `next.Name`: `CreateCluster(next, upsert=true)`. None: `CreateCluster(next, upsert=false)`. If the create fails, return the error; nothing else was sent. Then `ListClusters(next.Name, "")` and `DeleteClusterByServer` for every record whose server is not `next.Server`. Returns the servers it could not delete in `stale`, with the first delete error. Applications are never touched.
- Onboarding maps `ErrServerTaken` to `409`. A non-empty `stale` at onboarding cannot happen for a new name; on a repeated onboarding call it is returned as `502` and the next call retries.
- `argocdfake`: records are keyed by server, as in ArgoCD. It serves `GET /api/v1/clusters` with `name` and `server` filters, honours `upsert` (a create without it over an existing server with another spec is `400`), deletes by server, and adds `RejectServer(server string)` (a create or upsert to that server fails with `400` "failed to get server version", the ArgoCD behaviour) and `FailClusterDelete(server string)`. `ClusterCalls() []string` (method + path + query) lets tests count calls.
- `satoken` reads `in.CA` first, then the Secret's `ca.crt`; it no longer decodes `Endpoint.CAData` itself.
- Onboarding: request gets `auth.material` (object, request-only). Steps 2–3 become `Deps.Login` + `Push`; the cluster row stores `refs_hash`. The M1 onboarding tests keep passing unchanged.

- [ ] **Tests:**
```go
TestLoginCAFromRef               // ca_ref in the db store → Config.TLSClientConfig.CAData is those bytes
TestLoginCADataAndRef422         // both set → *Error 422
TestLoginNeedsKubeconfig422      // serviceaccount-token, no request kubeconfig, no kubeconfig_ref → 422 "send access.kubeconfig"
TestRefsHashChangesWithRefBytes  // same refs, changed bytes → different hash; unchanged → same hash
TestPushSameServerUpserts        // existing record, same name and server → 1 POST upsert=true, 0 DELETE
TestPushNewServerCreatesThenDeletes // record c1@old; push c1@new → POST (no upsert) before DELETE of old by server; 1 record left
TestPushServerTaken              // record c2@new; push c1@new → ErrServerTaken naming c2; c2 unchanged; no DELETE
TestPushRejectedServerChangesNothing // RejectServer(new) → error; records unchanged; no DELETE
TestPushReportsStale             // FailClusterDelete(old) → stale == [old]; second Push → stale empty, 1 record
TestOnboardServerTaken409        // c2 onboarded at server S; onboard c1 at S → 409; c2's record unchanged
TestVersionReadUsesList          // worker version read sends GET /api/v1/clusters?name=c1, never /api/v1/clusters/c1
TestInlineMaterialNeverStored    // onboard provided-token with material {"token":"SENTINEL-TOKEN"} (Task 4 strategy stubbed here by a test strategy) → no row in clusters/operations/audit_log and no response contains "SENTINEL-TOKEN"
```
- [ ] **Run, see fail. Implement. Run, see pass.** `README.md` gets a section "ArgoCD permissions" with the policy from `test/e2e/setup.sh` and the note that a token without `clusters, get` sees every cluster as missing.
- [ ] **Commit:** `feat: add clusterlogin and route onboarding through it`.

### Task 4: client-cert, provided-token and exec strategies

**Files:** create `pkg/adapter/authstrategy/clientcert/`, `providedtoken/`, `exec/` with tests; change `pkg/server/server.go` (built-ins).

**Interfaces:**
- Consumes: Task 2 `LoginInput`, `RefLister`; Task 3 sets `CA`, `ServerName`, `ProxyURL`.
- Produces `clientcert.New()`, `providedtoken.New()`, `exec.New()`, each an `adapter.ClusterAuthStrategy` with `NeedsBootstrap() == false`, named `client-cert`, `provided-token`, `exec`.
  - `client-cert`: material `{"cert_data": "<b64 PEM>", "key_data": "<b64 PEM>"}`, or the PEM bundle at `Endpoint.ClientCertRef`; exactly one source. Checks the pair with `tls.X509KeyPair`. Sets `CertData`, `KeyData`. `Refs`: `[client_cert_ref]` when set.
  - `provided-token`: material `{"token": "..."}` or `auth.config.token_ref`; exactly one. Sets `BearerToken`. `Refs`: `[token_ref]`.
  - `exec`: `auth.config` holds exactly one of `exec_provider_config` (`command`, `args`, `env`, `api_version`, `install_hint`) or `aws_auth_config` (`cluster_name`, `role_arn`, `profile`). It is copied into `ExecProviderConfig` / `AWSAuthConfig` with ArgoCD's camelCase keys (`apiVersion`, `installHint`, `clusterName`, `roleARN`). Material is refused (`422`).

- [ ] **Tests:**
```go
TestClientCertInline             // material pair → CertData/KeyData set; Refs empty
TestClientCertFromRef            // bundle at client_cert_ref → pair set; Refs == [ref]
TestClientCertBothOrNeither      // error naming both sources
TestClientCertBadPair            // key of another cert → error
TestProvidedTokenInlineAndRef    // both shapes work; both set → error
TestExecProviderConfigKeys       // JSON sent to ArgoCD has "apiVersion", "installHint"
TestExecAWSKeys                  // "clusterName", "roleARN"
TestExecRefusesMaterial          // material set → error
TestRunHasBuiltinStrategies      // pkg/server: onboarding with each of the 4 names is accepted
```
- [ ] **Run, see fail. Implement. Run, see pass.**
- [ ] **Commit:** `feat: add client-cert, provided-token and exec strategies`.

### Task 5: argocd-auth and rotate-token

**Files:** create `internal/clusterops/clusterops.go`, `internal/api/clusterops.go`, tests; change `satoken.go`, `api/openapi.yaml`, `internal/api/routes.go`, `internal/api/handlers.go` (`Services.ClusterOps *clusterops.Service`), `pkg/server/server.go` (build it).

**Interfaces:**
- Consumes: Task 3 `clusterlogin`; Task 2 `TokenRotator`.
- Produces:
```go
type Service struct {
    Store     *store.Store
    Registry  adapter.ArgoCDRegistry
    Login     clusterlogin.Deps
    NewArgoCD func(adapter.ArgoCDInstance) *argocd.Client
}
func (s *Service) SetAuth(ctx context.Context, p adapter.Principal, cluster string, ifMatch int64, req AuthRequest) (store.Cluster, error)
func (s *Service) Rotate(ctx context.Context, p adapter.Principal, cluster string, ifMatch int64, in clusterlogin.Input) (store.Cluster, error)
type AuthRequest struct { Config json.RawMessage `json:"config"`; Material json.RawMessage `json:"material"`; Access struct{ Kubeconfig string `json:"kubeconfig"` } `json:"access"` }
```
- Routes (admin, `If-Match` on the cluster):
  - `PUT /v1/clusters/{c}/argocd-auth` returns `200` cluster. `409` for a `TokenRotator` strategy ("use :rotate-token") or a cluster that is not `READY`. A new `config` replaces `auth_config`; the row gets the new `refs_hash`. Audit action `argocd-auth`, with no material.
  - `POST /v1/clusters/{c}:rotate-token` body `{access?: {kubeconfig}}` returns `200` cluster. `409` when the strategy is not a `TokenRotator`. Audit action `rotate-token`.
- `satoken` implements `TokenRotator` and `Cleaner` (D6). `Rotate`: create `<sa>-token-<8 hex>` with the label, wait for its token, return the config and a `finish` that deletes every other token Secret of the ServiceAccount (labelled, or named `<sa>-token`). Onboarding (`Login`) reuses the newest token Secret it finds. `Cleanup` deletes the token Secrets, the ClusterRoleBinding and the ServiceAccount, ignoring not-found.

- [ ] **Tests:**
```go
TestSetAuthProvidedTokenRef      // new token_ref → ArgoCD record has the new token; auth_config updated; audit row has no token
TestSetAuthRotatorStrategy409    // serviceaccount-token → 409 "use :rotate-token"
TestSetAuthNeedsMaterial422      // provided-token onboarded inline, PUT with no material → 422
TestRotateReplacesToken          // ArgoCD gets the new token; old Secret deleted; 1 token Secret left
TestRotateFailsKeepsOldToken     // fake ArgoCD RejectServer on the cluster's server → 502; old Secret still there and still in ArgoCD; retry → 200, 1 Secret left
TestRotateNotRotator409          // provided-token → 409
TestOnboardReusesLegacyTokenName // a Secret named <sa>-token (M1) is reused, not duplicated
TestCleanupRemovesObjects        // SA, CRB, token Secrets gone; second Cleanup is nil
```
- [ ] **Run, see fail. Implement. Run, see pass.**
- [ ] **Commit:** `feat: add argocd-auth and rotate-token`.

### Task 6: Endpoint change

**Files:** change `internal/clusterops/clusterops.go`, `internal/api/clusterops.go`, `api/openapi.yaml`, routes, tests. Spec §9 "Change endpoint" already describes D3 and D11.

**Interfaces:**
- Consumes: Task 3 `Login`, `Push`, `ErrServerTaken`; Task 1 `Operation.Params`, `SetClusterLogin`.
- Produces `func (s *Service) MoveEndpoint(ctx context.Context, p adapter.Principal, cluster string, ifMatch int64, req EndpointRequest) (store.Cluster, store.Operation, error)` with `EndpointRequest{ArgoCDEndpoint json.RawMessage; Material json.RawMessage; Access struct{Kubeconfig string}}`.
- Route `PATCH /v1/clusters/{c}/argocd-endpoint` (admin, `If-Match`). Body `{"argocd_endpoint": {<fields to replace>}, "material"?, "access"?}`; each named field of the endpoint replaces the current one (M1 PATCH rule). `200 {cluster, operation}` on success. On failure `502` problem+json with the extension member `operation_id`.

Steps, in the request:
1. Cluster must be `READY` (`409`). Create Operation `update-endpoint`, `RUNNING`, `params {"from": <old endpoint>, "to": <new endpoint>}` with its audit row. Endpoints hold refs and public CA data only.
2. `Login` with the new endpoint. Failure: finish `FAILED`, nothing pushed, `422`/`502`.
3. `Push(new)`. `ErrServerTaken`: Operation `FAILED`, `409`, row unchanged. Create failed: Operation `FAILED` with ArgoCD's message, `502`, row unchanged (ArgoCD saved nothing).
4. Create succeeded: `SetClusterLogin(new endpoint, auth_config, refs_hash)` in every case below, because ArgoCD now has a working record at the new server.
   - `stale` empty: Operation `SUCCEEDED`, `200`.
   - `stale` not empty: Operation `FAILED` with the D11 message naming each stale server, cluster `last_error` set to the same text, `502` with `operation_id`. A PATCH with the same endpoint (an empty field set is allowed) runs steps 2 to 4 again and finishes the cleanup.

- [ ] **Tests:**
```go
TestEndpointSameServerNewCA      // ca_data changes → 1 upsert; row and ArgoCD have the new CA; op SUCCEEDED, params.from/to set
TestEndpointNewServer            // server changes → create, then delete old by server; 1 record, new server; Applications in the fake untouched
TestEndpointBadServerChangesNothing // RejectServer(new) → 502, op FAILED; 1 record with old server and config; row = old endpoint
TestEndpointServerTaken409       // new server already registered as c2 → 409, op FAILED; c1 and c2 records unchanged
TestEndpointOldRecordLeftThenCleaned // FailClusterDelete(old) → 502, op FAILED naming old; row = new endpoint; last_error set; same PATCH again → 200, 1 record, last_error ""
TestEndpointNotReady409          // ONBOARDING cluster → 409
TestEndpointMaterialNeverStored  // provided-token inline, PATCH with material "SENTINEL-TOKEN" → absent from operations.params, audit_log, response
TestEndpointStaleETag412
```
- [ ] **Run, see fail. Implement. Run, see pass.**
- [ ] **Commit:** `feat: add endpoint change`.

### Task 7: Hourly credential refresh

**Files:** create `internal/reconcile/refresh.go`, `internal/reconcile/refresh_test.go`; change `internal/reconcile/manager.go` (`Deps.Login clusterlogin.Deps`), `pkg/server/server.go`.

**Interfaces:**
- Consumes: Task 3 `RefsHash`, `Login`, `Push`; Task 1 `SetClusterRefs`, `SetClusterLogin`.
- Produces `func (m *Manager) refresh(ctx context.Context, c *argocd.Client, cl store.Cluster) error`, called per `READY` cluster in each pass when `refs_checked_at` is older than `credential_refresh` (or empty).

Rules: compute `RefsHash`. Same as the row: only `SetClusterRefs(hash, "")`. Row hash empty (an M1 row): store it, push nothing. Different: `Login(cl, cl.Endpoint, Input{})`, `Push(next)` (same server, so one upsert), then `SetClusterLogin` and an audit row (actor `system:refresh`, action `refresh-login`). `Login` returns `422` for a login that needs inline material: push nothing and use the D2 text as the error. Any error: `SetClusterRefs(old hash, error)`, so the next pass retries, and the cluster shows `last_error`; the reconciler logs it at most once per pass. A refresh error never stops the worker or the instance work of that cluster.

- [ ] **Tests:**
```go
TestRefreshPushesChangedCA       // change bytes at ca_ref → within a few passes ArgoCD has the new CA; audit row refresh-login
TestRefreshNoChangeNoPush        // no POST to /api/v1/clusters after the first pass
TestRefreshCannotRebuildLogin    // provided-token inline + ca_ref changed → no POST to /api/v1/clusters; last_error contains "call PUT argocd-auth with material"; refs_hash unchanged; instances still reconcile
TestRefreshRespectsInterval      // credential_refresh 1h → refs read once across 5 passes
```
- [ ] **Run, see fail. Implement. Run, see pass.**
- [ ] **Commit:** `feat: re-read cluster credential refs and push changes`.

### Task 8: Offboard

**Files:** change `internal/clusterops/clusterops.go`, `internal/api/clusterops.go`, `internal/store/instances.go`, `internal/reconcile/worker.go`; create `internal/reconcile/offboard.go`, tests; openapi, routes.

**Interfaces:**
- Consumes: Task 1 `Operation.Params`; Task 2 `Cleaner`; Task 3 `Deps.Kubeconfig`.
- Produces:
  - `func (s *Service) Offboard(ctx context.Context, p adapter.Principal, cluster string, ifMatch int64, mode string) (store.Operation, error)`.
  - `(*Tx).DisableClusterInstances(cluster string) ([]Instance, error)`: every `desired` instance gets `desired=false`, `generation+1`; their running Operations become `SUPERSEDED`.
  - `func (m *Manager) offboard(ctx context.Context, c *argocd.Client, inst adapter.ArgoCDInstance, cl store.Cluster) error`, called by `pass` for `OFFBOARDING` clusters.
- Route `DELETE /v1/clusters/{c}?mode=orphan|uninstall` (admin, `If-Match`, default `orphan`, other values `400`) returns `202` Operation `offboard`, `params {"mode": ...}`. `READY`: set `OFFBOARDING`, disable the instances, create the Operation, all in one transaction. `OFFBOARDING` with a running offboard: return it (`202`). `OFFBOARDING` with none (it failed): start a new one. Other states: `409`.

Reconciler steps for an `OFFBOARDING` cluster with a running `offboard` Operation (without one, the pass does nothing for it):
1. For each instance whose Application exists in `addons-<cluster>`: `orphan` mode deletes every Application with `cascade=false`. `uninstall` mode deletes an Application only when no other Application still present on this cluster belongs to an addon that `depends_on` its addon, with `cascade = (uninstall_policy == "cascade")`. While any Application remains: Operation message "deleting N Applications", stop this pass.
2. Delete `<cluster>-namespaces` with `cascade=false`.
3. `DeleteProject("addons-<cluster>")` (not-found is fine), then `ListClusters(<cluster>, "")` and `DeleteClusterByServer` for every record found. An empty list means done; a `403` is an error and the pass retries.
4. If the strategy is a `Cleaner`: get a kubeconfig with `Deps.Kubeconfig(cl, Input{})`. With one, `Cleanup`. Without one, or on error, the final message says "ServiceAccount kept: <reason>".
5. One transaction: instances `state=DISABLED`, `observed_generation=generation`; cluster `OFFBOARDED`; Operation `SUCCEEDED`; audit `offboard`.

Timeouts use M1's `progress`: the Operation fails after `operation_timeout`, the cluster stays `OFFBOARDING`, and `DELETE` retries it. `pass` never runs the M1 instance logic, the project upsert or the refresh for a cluster that is not `READY`.

- [ ] **Tests:**
```go
TestOffboardOrphan               // 2 apps → both deleted cascade=false; project and cluster deleted in ArgoCD; state OFFBOARDED; instances DISABLED
TestOffboardDeletesEveryRecord   // 2 records named c1 (left by a failed endpoint change) → both deleted by server
TestOffboardMissingRecordIsDone  // no record named c1 in ArgoCD → op SUCCEEDED; no GET /api/v1/clusters/c1 sent
TestOffboardUninstallOrder       // b depends_on a → c1-b deleted first; c1-a deleted only after c1-b is gone; cascade follows each addon's policy
TestOffboardSkipsCleanupWithoutKubeconfig // message "ServiceAccount kept"; op SUCCEEDED
TestOffboardRunsCleanup          // kubeconfig_ref set → SA, CRB, Secrets gone on the fake clientset
TestNoUpsertWhileOffboarding     // running install op + DELETE cluster → op SUPERSEDED; no POST /api/v1/applications after the DELETE
TestOffboardIdempotentAndRetry   // DELETE twice → same op id; op FAILED (timeout) → DELETE → new op
TestOffboardBadMode400
TestReonboardAfterOffboard       // POST /v1/clusters same name → READY; old instances still DISABLED
TestDeleteArgoCDAfterOffboard    // DELETE argocd instance: 409 before, 204 after both clusters OFFBOARDED (M1 rule, now end to end)
```
- [ ] **Run, see fail. Implement. Run, see pass.**
- [ ] **Commit:** `feat: add cluster offboarding`.

### Task 9: Namespaces and the system-namespaces chart

**Files:** create `internal/store/namespaces.go`, `internal/api/namespaces.go`, `internal/reconcile/namespaces.go`, `charts/system-namespaces/{Chart.yaml,values.yaml,templates/namespaces.yaml}`, tests; change `internal/instances/service.go` (reserved name), openapi, routes.

**Interfaces:**
- Produces:
  - `type Namespace struct { Cluster, Name string; Labels, Annotations map[string]string; Desired bool; RV int64; CreatedAt, UpdatedAt time.Time }` (rv as ETag, `json:"-"`).
  - `(*Tx).PutNamespace(n Namespace) (Namespace, error)`: `RV == 0` creates (`ErrExists` on a duplicate), else updates only when `rv` matches (`ErrConflict`), same rule as M1 `PutInstance`.
  - `(*Store).GetNamespace(ctx, cluster, name)`, `(*Store).ListNamespaces(ctx, cluster string, p Page) ([]Namespace, string, error)`.
  - `func (m *Manager) namespaces(ctx context.Context, c *argocd.Client, inst adapter.ArgoCDInstance, cl store.Cluster) error`, called in the `READY` cluster pass.
- Routes (operator for writes, viewer for reads):
  - `GET /v1/clusters/{c}/namespaces`, `GET /v1/clusters/{c}/namespaces/{ns}` (D9).
  - `PUT /v1/clusters/{c}/namespaces/{ns}` body `{labels?, annotations?}` returns `201`/`200`; `If-Match` for an existing row. The name must be a DNS label.
  - `DELETE /v1/clusters/{c}/namespaces/{ns}` returns `204`; sets `desired=false` (the row stays).
  - Writes need a `READY` cluster (`409`) and a default version of addon `system-namespaces` (`422` "add addon system-namespaces to the catalog").
- Chart values: `{"namespaces": [{"name", "labels", "annotations"}]}` from the desired rows, sorted by name. Template: one `v1 Namespace` per entry, with the given labels and annotations plus `argocd.argoproj.io/sync-options: Prune=false,Delete=false` (D8).
- Reconciler: with at least one row (desired or not), build the Application with the `system-namespaces` driver and default version, instance `namespaces`, namespace `default`, values above. Create or upsert it with the same rules as instances (M1 `apply`, refactored into a shared `ensureApp`). Errors go to the cluster's `last_error`.
- `PUT /v1/clusters/{c}/instances/namespaces` returns `422` "instance name namespaces is reserved".

- [ ] **Tests:**
```go
TestNamespacePutCreateUpdate     // 201, then 200 with If-Match; 428 without it on the update
TestNamespaceDeleteKeepsRow      // DELETE → 204; GET → desired false
TestNamespaceNeedsCatalogAddon   // no system-namespaces default → 422
TestNamespacesApplication        // 2 rows → app c1-namespaces with values sorted; DELETE one → its entry gone from values
TestNamespaceChartKeepsNamespaces // the template file contains "Prune=false,Delete=false" on the Namespace kind
TestReservedInstanceName422
```
- [ ] **Run, see fail. Implement. Run, see pass.**
- [ ] **Commit:** `feat: add managed namespaces and the system-namespaces chart`.

### Task 10: Capabilities and install_selector

**Files:** change `internal/store/instances.go`, `internal/api/clusters.go`, `internal/onboard/onboard.go`, openapi, routes, tests.

**Interfaces:**
- Produces:
  - `type Capability struct { Category, Instance, Addon, Version string }`; `(*Store).ClusterCapabilities(ctx, cluster string) ([]Capability, error)`: instances that are `desired`, `state=READY` and `health=Healthy`, joined with their addon's `category`.
  - `GET /v1/clusters/{c}/capabilities` (read) returns `{"cluster": "c1", "categories": {"<category>": [{"instance", "addon", "version"}]}}`. An empty cluster gives `"categories": {}`.
  - `onboard.Service.Instances *instances.Service`. Onboarding response gets `auto_installs: [{"addon", "operation_id"?, "error"?}]` (empty list when nothing matched).
- `install_selector` (D10): only on the call that sets `READY`. Take every addon whose non-empty `install_selector` matches the cluster labels (`values.Matches`) and that has a default version. Order them so each comes after the addons it depends on. For each one with no instance of that name yet: `Instances.Put(p, cluster, addon, PutRequest{Addon: addon}, nil)`. A failure is recorded in `auto_installs` and the rest continue.

- [ ] **Tests:**
```go
TestCapabilitiesHealthyOnly      // healthy + unhealthy + disabled instances → only the healthy one listed, under its category
TestCapabilitiesEmpty            // {"categories": {}}
TestInstallSelectorOnOnboard     // addons a (env=prod), b (env=dev) → only a installed; auto_installs has its operation_id
TestInstallSelectorDependsOrder  // b depends_on a, both match → a installed before b; both succeed
TestInstallSelectorOnlyOnce      // second (idempotent) onboarding call → no new instances, auto_installs []
TestInstallSelectorFailureListed // matching version with k8s range on a cluster of unknown version → error in auto_installs; cluster READY
```
- [ ] **Run, see fail. Implement. Run, see pass.**
- [ ] **Commit:** `feat: add capabilities and install_selector`.

### Task 11: kind e2e with 2 targets

**Files:** change `test/e2e/versions.env`, `setup.sh`, `teardown.sh`, `e2e_test.go`; create `test/e2e/chartserver.yaml`.

**Interfaces:**
- Consumes: the public REST API only, plus `client-go` against the target clusters and the `rm-argocd` cluster to check results and to write Secrets for the `k8s-secret` store.

`setup.sh` changes:
- Clusters `rm-argocd`, `rm-target-1` and `rm-target-2` (replacing `rm-target`).
- A chart server in `rm-argocd`: `charts/system-namespaces` packaged with `tar czf`, a hand-written `index.yaml`, both in a ConfigMap served by an nginx Deployment at `http://charts.rm-charts.svc`.
- Namespace `rm-e2e` in `rm-argocd` with these Secrets, used by the `k8s-secret` store (the test sets `credential_stores.k8s_secret.kubeconfig_path` to the `rm-argocd` kubeconfig and `namespaces` to `[rm-e2e]`):
  - `target1-admin` (`kubeconfig`: target 1's kubeconfig with the in-network server URL).
  - `target2-login` (`ca.crt`, and `client.pem` holding kind's admin cert and key).
  - `target1-token` (a ServiceAccount token on target 1, used for the provided-token onboarding).
- `.work/env` also gets `E2E_TARGET1_IP`, the container IP of `rm-target-1-control-plane` on the `kind` network. kind's API server certificate includes it.

- [ ] **Tests** (in order, one `t.Run` chain like M1):
```go
TestE2EOnboardBoth               // t1 serviceaccount-token with kubeconfig_ref; t2 client-cert with client_cert_ref + ca_ref; podinfo addon with install_selector env=test → auto-installed on both
TestE2ECapabilities              // podinfo's category lists the instance on both clusters
TestE2ENamespacesSurvive         // PUT ns team-a on t1 → exists; DELETE → still exists on the cluster
TestE2ERotateToken               // t1: rotate → 1 token Secret, a new name; values change → op SUCCEEDED
TestE2EEndpointMove              // t1: server → https://<E2E_TARGET1_IP>:6443 → 200; values change → op SUCCEEDED
TestE2EEndpointBadServerChangesNothing // t1: server → https://10.255.255.1:6443 → 502, op FAILED; ?name=t1 lists 1 record with the old server; values change still SUCCEEDED
TestE2EEndpointServerTaken       // t2: server → t1's server → 409; t1 and t2 records unchanged
TestE2ERenewCA                   // t2: write ca.crt = real CA + a second throwaway CA (credential_refresh 3s) → audit refresh-login; values change SUCCEEDED
TestE2EArgoCDAuth                // t2: PUT argocd-auth with the same cert inline as material → 200
TestE2EDrainAndOffboard          // a1 draining → onboarding a new name 409; DELETE a1 → 409
TestE2EOffboardUninstall         // t1 mode=uninstall → podinfo Deployment gone, ns team-a still there, SA argocd-manager gone, ArgoCD cluster gone
TestE2EReonboardProvidedToken    // t1 again with provided-token, token_ref → READY (a1 back to active first); then offboard orphan
TestE2EOffboardOrphan            // t2 mode=orphan → podinfo Deployment still on t2; its Application gone
TestE2EDeleteArgoCD              // all clusters OFFBOARDED → DELETE a1 → 204
```
- [ ] **Run, see fail:** `make e2e` with the old setup.
- [ ] **Implement** the setup changes and the tests.
- [ ] **Run, see pass:** `make e2e`. The e2e keeps the RBAC policy in `setup.sh` unchanged, so it runs with exactly the permissions the README lists. If ArgoCD saves a record for the unreachable server (the source says it does not), stop and record it in the ledger: D11 depends on it.
- [ ] **Commit:** `test: extend kind e2e to the cluster lifecycle`.

---

## Spec coverage

| Spec | Task |
|---|---|
| §6 `argocd_endpoint` (CA, client cert ref), `namespaces`, operation params | 1, 2, 9 |
| §8 `DELETE /clusters/{c}`, `:rotate-token`, `argocd-auth`, `argocd-endpoint`, `capabilities`, namespaces | 5, 6, 8, 9, 10 |
| §9 onboard table (4 strategies), steps 2–3 through one login path, step 5 `install_selector` | 3, 4, 10 |
| §9 offboard (both modes, reverse `depends_on`, SA cleanup or "kept"), retire an ArgoCD instance | 8, 11 |
| §9 change endpoint or certificate, hourly re-read of refs | 6, 7 |
| §9 namespaces (`Prune=false`), `system-namespaces` chart | 9 |
| §11 `CredentialStore` `k8s-secret`, `ClusterAuthStrategy` ×4 | 2, 4 |
| §14 kind e2e with 2 targets | 11 |

Already done in M1 and only exercised end to end here: ArgoCD instance `draining` refuses onboarding, and `DELETE` of an instance is refused while a cluster that is not `OFFBOARDED` uses it.

Left for later milestones on purpose: the approval gate on offboard and endpoint change, `:cancel` (M3); `ClusterAccessProvider` `http`, inventory (M4); publishing the `system-namespaces` chart with each release (M6).
