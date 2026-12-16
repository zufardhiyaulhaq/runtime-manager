# Adapters

Every outside system that runtime-manager talks to is behind a public Go interface in [`pkg/adapter`](../../pkg/adapter/adapter.go). To connect your own platform (your cloud, your CMDB, your secret store, your change process), write a small Go program that implements the interface and passes it to `server.Run`. You do not need to fork. For 5 of the interfaces you can also build an [HTTP service](#write-an-adapter-service) in any language, with no Go code.

```go
server.Run(ctx, configPath,
    server.WithClusterInventory(myInventory),
    server.WithCredentialStore(myVault),
)
```

| Interface | What it does | Built in |
|---|---|---|
| `ClusterInventory` | Gives a cluster's env, provider, labels and endpoint at onboarding | [`http`](inventories.md) |
| `ClusterAccessProvider` | Gives a one-time kubeconfig to set up a cluster | `inline`, [`http`](access-providers.md) |
| `ClusterAuthStrategy` | Builds how ArgoCD logs in to a cluster | `serviceaccount-token`, `provided-token`, `client-cert`, `exec` |
| `CredentialStore` | Reads a secret from a ref | `db` (encrypted in Postgres), `k8s-secret` |
| `CatalogSource` | Fills the addon catalog | [`git`](git-catalog.md), [`http`](http-catalog.md) |
| `ApprovalGate` | Holds a change until it is approved | `none`, [`http`](approval.md) |
| `EventSink` | Sends events out | [`webhook`](events.md) |
| `Authenticator`, `Authorizer` | Who calls, and what they may do | static tokens, [OIDC login](../setup/login.md), group-to-role mapping |
| `Driver` | Turns an instance into a deployment | ArgoCD + Helm |

## Write an adapter service

5 adapters have a built-in HTTP client. You build the service and set its `url` in the config. One OpenAPI 3.1 file for each kind is the contract: it has every call, every field, the rules and examples. You can make a server stub from it.

| Kind | Contract | Config | How it works |
|---|---|---|---|
| `inventory` | [`inventory.yaml`](../../api/adapters/inventory.yaml) | `inventories[]` with `type: http` | [Inventories](inventories.md) |
| `access` | [`access.yaml`](../../api/adapters/access.yaml) | `access_providers[]` with `type: http` | [Access providers](access-providers.md) |
| `approval` | [`approval.yaml`](../../api/adapters/approval.yaml) | `approval.gates[]` with `type: http` | [Approval](approval.md) |
| `events` | [`events.yaml`](../../api/adapters/events.yaml) | `events.sinks[]` with `type: webhook` | [Events](events.md) |
| `catalog` | [`catalog.yaml`](../../api/adapters/catalog.yaml) | `catalog_sources[]` with `type: http` | [HTTP catalog](http-catalog.md) |

Each file stands alone, so you can copy one into the repository of your service. A later minor version of a file can add fields. Ignore a field that you do not know.

To test your service, run `adapter-check` with the kind and the URL against a test instance:

```console
runtime-manager adapter-check inventory --url https://cmdb.example.com/rm --token-env RM_CMDB_TOKEN
```

It writes `PASS`, `FAIL` or `SKIP` for each check. See [adapter-check](../reference/adapter-check.md) for the flags, the checks and what each kind leaves behind.

`CredentialStore`, `ClusterAuthStrategy`, `Driver`, `Authenticator` and `Authorizer` have no HTTP contract. Write them in Go.

## Test a Go adapter

[`pkg/adapter/conformance`](../../pkg/adapter/conformance) has test suites that check an adapter behaves as the core expects. Run them against your own adapter.

## A login strategy that reads a kubeconfig

`LoginInput.Kubeconfig` comes from outside: from a request, a credential store or an access provider. It can name files of the runtime-manager pod, or commands to run there. Read it only with [`pkg/adapter/kubeconfig`](../../pkg/adapter/kubeconfig), never with `clientcmd`. `Clientset` gives a client that does not follow redirects, and `RESTConfig` gives only the config. Both accept [inline data only](access-providers.md#what-a-kubeconfig-may-hold). Return their error wrapped (`%w`), and the API answers `422`.

## A login strategy that makes tokens

A `ClusterAuthStrategy` can also implement `TokenRotator` (it makes a new token and deletes the old ones) and `Cleaner` (it removes what it made when a cluster is offboarded). Both delete things on a cluster that other tools and other clusters use too. So they follow these rules:

- Delete only what your strategy made, and can prove it, for example with a label. Never go by a name.
- Mark each token with the name of the cluster. Never delete a token with the name of another cluster.
- When `LoginInput.Shared` is set, another live cluster may use what your strategy made on this API server. Then delete only the tokens with the mark of this cluster. Keep every other token and the account.
- Say what you kept. The finish function of `Rotate` returns the names. `Cleanup` returns an error that names what stays and gives the text of `Shared`.

A `Cleaner` can also implement `Leftovers`. It names what a login may have made on the cluster. The message of a `DELETE` shows it when an onboarding ends without a cleanup.

The conformance suite checks the third and the fourth rule. Give it `StrategyFixture.SharedKept`, a function that returns an error when something is gone that the other cluster may use.
