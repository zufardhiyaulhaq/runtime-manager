# Events

runtime-manager can tell other systems what happens in it. Each change writes an event in the same database transaction as the change, so no event is lost and none is sent for a change that did not commit. The leader sends the events to your webhooks.

A webhook is an HTTP service that you build or run. A chat tool usually cannot read the events directly, so you need a small service in between.

## Add a webhook in the UI

Go to **Admin > Events** and press **Add webhook**.

1. Give a name and the URL of your service.
2. Type a secret of at least 16 characters, or press **Make one**. It signs each event. Copy it into your service now, because it is never shown again.
3. Choose **Every event**, or only some of them.
4. Press **Send a test event**. It sends one event of the type `adapter.check` and shows the status code of your service. It saves nothing.
5. Press **Add**. It needs no restart.

The webhook gets the events that come after you added it. For each webhook the page shows:

- **Last sent:** the time of the newest event that your service took.
- **Waiting:** the events that it still has to get.
- **Status:** the last error when sends fail, and how many events were given up. These numbers look back at most 7 days.

**Edit** keeps the secret when you leave the field empty, also with a new URL: the secret is never sent, only a signature made with it. An event that waits goes to the new URL. New types count only for new events.

**Delete** also deletes the events that wait for this webhook.

The API has the same calls under `/v1/event-sinks`. There, `types` can hold any [event type](#event-types) or the start of one.

## Webhooks in the config file

```yaml
events:
  interval: 5s                   # how often the leader sends new events (default 5s)
  sinks:
    - {name: alerts, type: webhook, url: https://hooks.example.com/rm, secret_env: RM_HOOK_SECRET, types: [operation.failed, breaker.]}
    - {name: audit-bus, type: webhook, url: https://bus.example.com/in, secret_env: RM_BUS_SECRET}   # no types: every event
```

The UI shows these too, and they are read only there. When the config and the UI have the same name, the one of the config is used and the other gets nothing. They never get each other's events, also when you remove one of them.

A sink name is a DNS label and is used once; `builtin`, `inline` and `api` are reserved. `types` is a list of prefixes: `operation.` matches every operation event, and an empty list matches all of them. A prefix that matches no event type stops the start. A `webhook` sink needs an `http` or `https` `url` and a `secret_env` that is set. A private build can add its own sink with `server.WithEventSink`; a config entry uses it by putting the sink's `Name()` in `type` (with no `url` or `secret_env`). An added sink that no entry names gets nothing.

## Event types

| Type | Subject | When |
|---|---|---|
| `operation.running`, `.succeeded`, `.failed`, `.superseded` | `operation`, the id | an Operation is created or changes state. |
| `cluster.onboarded` | `cluster`, the name | an onboarded cluster goes from `ONBOARDING` to `READY` |
| `cluster.offboarded` | `cluster`, the name | an onboarded cluster becomes `OFFBOARDED`. It can come with no `cluster.onboarded` before it, when the onboarding did not finish. |
| `cluster.adopted` | `cluster`, the name | an [adopted](clusters.md#adopt-a-cluster-argocd-already-has) cluster goes from `ONBOARDING` to `READY` |
| `cluster.released` | `cluster`, the name | an adopted cluster becomes `OFFBOARDED` (a [release](clusters.md#release-a-cluster)). It can come with no `cluster.adopted` before it, when the adopt did not finish. |
| `cluster.inventory_missing` | `cluster`, the name | its inventory no longer lists the cluster |
| `instance.health_changed` | `instance`, `<cluster>/<instance>` | the health of an instance changes |
| `breaker.tripped`, `breaker.reset` | `argocd_instance`, the name | the delete breaker of an ArgoCD instance trips or is reset |
| `orphan.found` | `orphan`, `<argocd>/<project>/<app>` | a new orphan Application is found |
| `catalog.synced`, `catalog.sync_failed` | `catalog_source`, the name | a catalog sync changed rows, or its error changed |
| `adapter.check` | `adapter_check`, the name of the webhook or `adapter-check` | only a test: from **Send a test event** or from [`runtime-manager adapter-check`](../reference/adapter-check.md#events). Drop it, and answer with a `2xx`. |

Every `cluster.` event has `origin` in `data`: `onboarded` or `adopted`. Use it to tell the 2 kinds of cluster apart, for example in a sink that has `types: [cluster.]`.

## The webhook

Each event is one `POST <url>`. The full contract is the OpenAPI file [`api/adapters/events.yaml`](../../api/adapters/events.yaml), which also names the fields of `data` for each type. To test your service, run [`adapter-check events`](../reference/adapter-check.md#events). The body is:

```json
{"id": "0b6f5d1c-...", "type": "operation.failed", "time": "2026-12-11T08:00:00Z",
 "subject": {"kind": "operation", "key": "0b6f5d1c-..."},
 "data": {"id": "...", "kind": "install", "cluster": "c1", "instance": "web", "state": "FAILED", "message": "...", "target_generation": 3, "actor": "admin", "path": "/v1/operations/..."}}
```

`data` holds ids, names, states, a message, generations and the API `path` of the object. It never holds values, operation params, tokens or other secrets. The `message` of an operation event may include ArgoCD's error text, and it is cut to 1000 characters; the Operation keeps the full message. Read the object at `path` when you need more.

The call has 4 headers:

- `X-Event-Id`: the event id. The same event can come more than once, so drop an id you already have.
- `X-Event-Type`: the event type.
- `X-Event-Timestamp`: Unix seconds when the call was signed.
- `X-Event-Signature`: `sha256=<hex>`, the HMAC-SHA256 of `"<timestamp>.<body>"` with the sink secret.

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

When the secret of a webhook cannot be read from the database, its events wait and count as failed. The other webhooks go on.

A sink added to the config gets only new events, not old ones. When a sink is removed from the config, its events that were not sent yet are deleted. Events are deleted 7 days after they happen, once no sink still waits for them.

2 metrics show how the sinks keep up: `runtime_manager_event_deliveries_pending{sink}` (events a sink still has to get) and `runtime_manager_event_deliveries_dead_total{sink}` (events a sink never got).

