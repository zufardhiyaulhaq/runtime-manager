# Events

runtime-manager can tell other systems what happens in it. Each change writes an event in the same database transaction as the change, so no event is lost and none is sent for a change that did not commit. The leader sends the events to the sinks in the config file.

```yaml
events:
  interval: 5s                   # how often the leader sends new events (default 5s)
  sinks:
    - {name: alerts, type: webhook, url: https://hooks.example.com/rm, secret_env: RM_HOOK_SECRET, types: [operation.failed, breaker.]}
    - {name: audit-bus, type: webhook, url: https://bus.example.com/in, secret_env: RM_BUS_SECRET}   # no types: every event
```

A sink name is a DNS label and is used once; `builtin`, `inline` and `api` are reserved. `types` is a list of prefixes: `operation.` matches every operation event, and an empty list matches all of them. A `webhook` sink needs an `http` or `https` `url` and a `secret_env` that is set. A private build can add its own sink with `server.WithEventSink`; a config entry uses it by putting the sink's `Name()` in `type` (with no `url` or `secret_env`). An added sink that no entry names gets nothing.

## Event types

| Type | Subject | When |
|---|---|---|
| `operation.waiting_approval`, `.running`, `.succeeded`, `.failed`, `.superseded`, `.cancelled` | `operation`, the id | an Operation is created or changes state. A rejected change is `operation.failed` with "rejected by ..." in `message`. |
| `cluster.onboarded` | `cluster`, the name | an onboarded cluster goes from `ONBOARDING` to `READY` |
| `cluster.offboarded` | `cluster`, the name | an onboarded cluster becomes `OFFBOARDED`. It can come with no `cluster.onboarded` before it, when the onboarding did not finish. |
| `cluster.adopted` | `cluster`, the name | an [adopted](clusters.md#adopt-a-cluster-argocd-already-has) cluster goes from `ONBOARDING` to `READY` |
| `cluster.released` | `cluster`, the name | an adopted cluster becomes `OFFBOARDED` (a [release](clusters.md#release-a-cluster)). It can come with no `cluster.adopted` before it, when the adopt did not finish. |
| `cluster.inventory_missing` | `cluster`, the name | its inventory no longer lists the cluster |
| `instance.health_changed` | `instance`, `<cluster>/<instance>` | the health of an instance changes |
| `breaker.tripped`, `breaker.reset` | `argocd_instance`, the name | the delete breaker of an ArgoCD instance trips or is reset |
| `orphan.found` | `orphan`, `<argocd>/<project>/<app>` | a new orphan Application is found |
| `catalog.synced`, `catalog.sync_failed` | `catalog_source`, the name | a catalog sync changed rows, or its error changed |
| `adapter.check` | `adapter_check`, `adapter-check` | only from [`runtime-manager adapter-check`](../reference/adapter-check.md#events); drop it |

Every `cluster.` event has `origin` in `data`: `onboarded` or `adopted`. Use it to tell the 2 kinds of cluster apart, for example in a sink that has `types: [cluster.]`.

## The webhook

Each event is one `POST <url>`. The full contract is the OpenAPI file [`api/adapters/events.yaml`](../../api/adapters/events.yaml), which also names the fields of `data` for each type. To test your service, run [`adapter-check events`](../reference/adapter-check.md#events). The body is:

```json
{"id": "0b6f5d1c-...", "type": "operation.failed", "time": "2026-12-11T08:00:00Z",
 "subject": {"kind": "operation", "key": "0b6f5d1c-..."},
 "data": {"id": "...", "kind": "install", "cluster": "c1", "instance": "web", "state": "FAILED", "message": "...", "target_generation": 3, "actor": "alice", "path": "/v1/operations/..."}}
```

`data` holds ids, names, states, a message, generations and the API `path` of the object. It never holds values, operation params, tokens or other secrets. The `message` of an operation event may include ArgoCD's error text, and it is cut to 1000 characters; the Operation keeps the full message. Read the object at `path` when you need more.

The call has 4 headers:

- `X-Event-Id`: the event id. The same event can come more than once, so drop an id you already have.
- `X-Event-Type`: the event type.
- `X-Event-Timestamp`: Unix seconds when the call was signed.
- `X-Event-Signature`: `sha256=<hex>`, the HMAC-SHA256 of `"<timestamp>.<body>"` with the sink secret. It is the same scheme as the `http` approval gate.

To check a call, use the raw body as it came, before you parse it:

```go
mac := hmac.New(sha256.New, secret)
mac.Write([]byte(r.Header.Get("X-Event-Timestamp") + "."))
mac.Write(body)
want := "sha256=" + hex.EncodeToString(mac.Sum(nil))
ok := hmac.Equal([]byte(want), []byte(r.Header.Get("X-Event-Signature")))
```

Your service must follow 2 rules:

- **Refuse a call with a bad signature.** The call has no bearer token, so the signature is the only proof that it comes from runtime-manager.
- **Refuse a timestamp more than 5 minutes from your clock**, so an old call cannot be sent again. A retry is signed again, with a new timestamp.

To drop an event, answer with a `2xx`. Any other answer makes runtime-manager send it again.

## Retries

Each sink gets each event on its own, so a sink that fails never holds back another one. Any `2xx` answer means the event was taken. A `3xx` is not followed. Anything else, or no answer in 10 seconds, is a failure: the event is sent again after 10 s, then 20 s, 40 s and so on, at most 1 hour apart. 24 hours after the event, a failure ends it as `DEAD`, and it is not sent again. A sink sends at most 4 events at the same time.

A sink added to the config gets only new events, not old ones. When a sink is removed from the config, its events that were not sent yet are deleted. Events are deleted 7 days after they happen, once no sink still waits for them.

2 metrics show how the sinks keep up: `runtime_manager_event_deliveries_pending{sink}` (events a sink still has to get) and `runtime_manager_event_deliveries_dead_total{sink}` (events a sink never got).

