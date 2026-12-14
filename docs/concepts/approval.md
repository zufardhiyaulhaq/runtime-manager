# Approval

A change can wait for a person to approve it before it runs. You set this in the config file. Onboarding is never gated, and neither are the installs it queues from `install_selector`.

```yaml
approval:
  poll_interval: 2m              # how often a waiting change asks its gate (default 2m)
  callback_base_url: ""          # builds the callback_url sent to a gate; empty means none is sent
  gates:
    - {name: change-board, type: http, url: https://approvals.example.com/api, secret_env: RM_APPROVAL_SECRET, token_env: RM_APPROVAL_TOKEN}
  rules:
    - {kinds: [install, update, uninstall, adopt], env: [prod], cluster_selector: {tier: critical}, addons: [], categories: [], gate: change-board}
reconcile:
  max_cascade_deletes_per_minute: 10   # default 10
  orphan_scan_interval: 1h             # default 1h
```

The first rule that matches a change picks its gate. An empty list matches everything, and `cluster_selector` needs every label it lists. A rule with `gate: none` means "not gated", so you can exempt a case before a wider rule. A rule that names a gate that is not defined stops the server at start. So does a rule with an unknown kind, and an `http` gate whose `secret_env` variable is empty or unset. Secrets are never in the file: `secret_env` and `token_env` name environment variables.

## The kinds of change

| Kind | The change |
|---|---|
| `install` | A new addon instance |
| `update` | A change of an addon instance |
| `uninstall` | `DELETE` of an addon instance |
| `adopt` | `:adopt` of an addon instance |
| `offboard` | `DELETE` of a cluster: an offboard, or the release of an adopted cluster |
| `update-endpoint` | `PATCH /v1/clusters/{c}/argocd-endpoint` |
| `namespace-delete` | `DELETE` of a namespace |

A rule with any other kind stops the server at start, and the error lists the kinds. runtime-manager cannot check `env`, `cluster_selector`, `addons` and `categories` in this way, because clusters and addons can come later. A typing mistake there matches nothing, so the change goes on to the next rule, or runs with no approval. Test a new rule with a change that must wait.

## The http gate

runtime-manager talks to your approval service in 3 calls.

- **Request.** `POST <url>` with a JSON body `{operation_id, kind, cluster, instance, actor, approval_ref, summary, callback_url}`. The answer is `{"ref": "<ticket id>"}`. If `token_env` is set, the call carries `Authorization: Bearer <token>`.
- **Status.** `GET <url>/<ref>` answers `{"state": "pending" | "approved" | "rejected", "message": "..."}`. runtime-manager asks every `poll_interval`.
- **Callback (optional).** Your service can answer sooner by calling `POST /v1/operations/{id}:approval-callback` with `{ref, state, message}`. The call needs no bearer token. Its signature is its login. Send 2 headers: `X-Approval-Timestamp` (Unix seconds) and `X-Approval-Signature: sha256=<hex>`, where the hex is the HMAC-SHA256 of `"<timestamp>.<body>"` with the gate secret. A timestamp more than 5 minutes from the server clock is refused.

A private build can add its own gate with `server.WithApprovalGate`. A gate with the same name replaces the built-in or configured one.

## A change that waits

A gated write answers `202` with an Operation in `WAITING_APPROVAL`. Until a decision comes, nothing changes: the instance keeps its version, values and ETag, and ArgoCD gets no new or changed Application.

Some writes answer `202` whether they are gated or not: `DELETE` of an instance, offboard or release (`DELETE /v1/clusters/{c}`) and `:adopt` of an addon instance. The adopt of a cluster (`POST /v1/clusters/{c}:adopt`) is not gated. The status code does not tell you that the change waits, so always read the Operation's `state`: `WAITING_APPROVAL` means it waits for a decision, `RUNNING` means it started. `DELETE` of an instance also has 2 body shapes: not gated, the body is the Operation itself; gated, it is `{"instance": ..., "operation": ...}` with the current row, unchanged.

- **Approved** (by poll or callback): the change runs like any other write, and the Operation ends `SUCCEEDED` or `FAILED`.
- **Rejected**: the Operation is `FAILED` with "rejected by `<gate>`: `<message>`". Nothing changed, so there is nothing to undo.
- **Cancel**: `POST /v1/operations/{id}:cancel` (the same role as the write) answers `200` with the Operation in `CANCELLED`.

The callback answers `204` when it is taken, `401` for a bad signature or a ref that is not the Operation's, `404` for an unknown Operation, `409` when the Operation no longer waits, and `503` with `Retry-After` when the server is busy (send it again).

