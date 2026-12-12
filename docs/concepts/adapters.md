# Adapters

Every outside system that runtime-manager talks to is behind a public Go interface in [`pkg/adapter`](../../pkg/adapter/adapter.go). To connect your own platform (your cloud, your CMDB, your secret store, your change process), write a small Go program that implements the interface and passes it to `server.Run`. You do not need to fork.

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
| `CatalogSource` | Fills the addon catalog | [`git`](git-catalog.md) |
| `ApprovalGate` | Holds a change until it is approved | `none`, [`http`](approval.md) |
| `EventSink` | Sends events out | [`webhook`](events.md) |
| `Authenticator`, `Authorizer` | Who calls, and what they may do | static tokens, [OIDC login](../setup/login.md), group-to-role mapping |
| `Driver` | Turns an instance into a deployment | ArgoCD + Helm |

[`pkg/adapter/conformance`](../../pkg/adapter/conformance) has test suites that check an adapter behaves as the core expects. Run them against your own adapter.
