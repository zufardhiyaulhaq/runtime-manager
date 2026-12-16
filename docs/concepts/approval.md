# Approval

A change can wait for a person to approve it before it runs. You set this in the config file. Onboarding is never gated, and neither are the installs it queues from `install_selector`.

```yaml
approval:
  poll_interval: 2m              # how often a waiting change asks its gate (default 2m)
  callback_base_url: ""          # builds the callback_url sent to a gate; when empty, callback_url is sent as ""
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

runtime-manager talks to your approval service in 3 calls. The full contract is the OpenAPI file [`api/adapters/approval.yaml`](../../api/adapters/approval.yaml). To test your service, run [`adapter-check approval`](../reference/adapter-check.md#approval).

- **Request.** `POST <url>` with a JSON body `{operation_id, kind, cluster, instance, actor, approval_ref, summary, callback_url}`. The answer is `{"ref": "<ticket id>"}`. The same `operation_id` can come more than once, see [below](#what-your-approval-service-must-do). If `token_env` is set, the call carries `Authorization: Bearer <token>`.
- **Status.** `GET <url>/<ref>` answers `{"state": "pending" | "approved" | "rejected", "message": "..."}`. runtime-manager asks every `poll_interval`.
- **Callback (optional).** Your service can answer sooner by calling `POST /v1/operations/{id}:approval-callback` with `{ref, state, message}`. The call needs no bearer token. Its signature is its login. Send 2 headers: `X-Approval-Timestamp` (Unix seconds) and `X-Approval-Signature: sha256=<hex>`, where the hex is the HMAC-SHA256 of `"<timestamp>.<body>"` with the gate secret. A timestamp more than 5 minutes from the server clock is refused.

A private build can add its own gate with `server.WithApprovalGate`. A gate with the same name replaces the built-in or configured one. The rules below are the same for it.

### What your approval service must do

- **Answer with the same `ref` for the same `operation_id`.** runtime-manager sends a request again when it got no ref: the call took too long, the answer got lost, or runtime-manager stopped. 2 replicas can also send it at the same time. Open one ticket for each `operation_id`, and answer a repeated request with the ref of that ticket, also when it is already decided. The link from the `operation_id` to the ref must survive a restart of your service, and all its replicas must share it. runtime-manager keeps the first ref that it stored. A second ticket has no effect: its callback gets `401`, and the change still waits.
- **Go on answering Status for a decided ticket.** runtime-manager can read the decision much later, for example when your callback did not arrive.
- **Answer within 10 seconds.** A call that takes longer is ended. When a person or a slow system must work on the request, answer with the ref first.

A client that stops waiting does not stop the request to the gate: runtime-manager still waits for the ref and stores it.

### When a gate is slow or down

The change waits. Nothing runs without a decision, and runtime-manager asks again at the next `poll_interval`.

In each poll, every gate is asked on its own, so a gate that hangs does not hold up the decisions of another gate in that poll. After the first call that takes longer than 10 seconds, or after 1 minute of calls, the gate gets no new call in this poll. The next poll goes on with the change after that one. So with many waiting changes, a slow gate needs more than one poll to answer for all of them. The next poll starts when all gates have ended this one, so a slow gate can delay it by up to about 70 seconds.

A callback does not wait for a poll. But it works only after runtime-manager stored the ref. One that comes before that gets `401`, and runtime-manager then reads the decision with Status in a later poll.

## A change that waits

A gated write answers `202` with an Operation in `WAITING_APPROVAL`. Until a decision comes, nothing changes: the instance keeps its version, values and ETag, and ArgoCD gets no new or changed Application.

Some writes answer `202` whether they are gated or not: `DELETE` of an instance, offboard or release (`DELETE /v1/clusters/{c}`) and `:adopt` of an addon instance. The adopt of a cluster (`POST /v1/clusters/{c}:adopt`) is not gated. The status code does not tell you that the change waits, so always read the Operation's `state`: `WAITING_APPROVAL` means it waits for a decision, `RUNNING` means it started. `DELETE` of an instance also has 2 body shapes: not gated, the body is the Operation itself; gated, it is `{"instance": ..., "operation": ...}` with the current row, unchanged.

- **Approved** (by poll or callback): the change runs like any other write, and the Operation ends `SUCCEEDED` or `FAILED`.
- **Rejected**: the Operation is `FAILED` with "rejected by `<gate>`: `<message>`". Nothing changed, so there is nothing to undo.
- **Cancel**: `POST /v1/operations/{id}:cancel` (the same role as the write) answers `200` with the Operation in `CANCELLED`.

The callback answers `204` when it is taken, `401` for a bad signature or a ref that is not the Operation's, `404` for an unknown Operation, `409` when the Operation no longer waits, and `503` with `Retry-After` when the server is busy (send it again).

