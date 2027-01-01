# Remove approval, and add event webhooks in the UI

Status: approved 2027-01-01. Target release: 0.9.0 (breaking).

## 1. Problem

1. **Approval has no use with one admin.** Since 0.8.0 there is one login, and it can do everything. A gate then asks an outside system to approve a change of the only admin. Nobody uses it, and it is in every write path: a second way to run each change, 2 shapes of many answers, and one more state of an Operation.
2. **Events need the server config and a restart.** The UI cannot add a webhook, and does not show the ones that are set. The result of a send is only in the metrics.

## 2. Goal and non-goals

**Goal:** a change starts as soon as the admin confirms it. The admin adds, tests, edits and deletes an event webhook in the UI, with no restart, and sees if its sends fail.

**Non-goals:**
- Another kind of hold in place of approval, such as a maintenance window.
- Ready-made messages for a chat tool. The body of an event does not change.
- A list of all events in the UI. The audit log and the Operations page show what happened.
- Sending an old or a dead event again by hand.
- Sinks of a private build (`WithEventSink`) in the UI. They stay in the config.

## 3. Approaches

**Approval**

| | What | Trade-off |
|---|---|---|
| A. Remove it (chosen) | The config, the contract, the adapter, the state and the second run path go. | Less to read and test. A company that wants a gate has to build it again from the git history. |
| B. Keep it, off by default | Nothing changes. It is off today when the config has no gate. | No work. Each new write still needs its gated version and the tests for it. |

**Events**

| | What | Trade-off |
|---|---|---|
| A. A table and a dialog, as for an inventory (chosen) | Webhooks of the UI are rows. The ones of the config stay, read only. | The pattern is there, with its rules for secrets and edits. |
| B. Only show the config sinks in the UI | A read-only list. | Small, but adding one still needs the config and a restart. |
| C. Remove events too | The outbox, the triggers and the adapter go. | The smallest product. Then nothing outside can learn about a failed change without asking the API. |

The owner picked A for both.

## 4. Without approval

**Removed:**

| Where | What |
|---|---|
| Config | `approval`. A config that still has it stops the start as an unknown field |
| API | `POST /v1/operations/{id}:cancel` and `:approval-callback`, the field `approval_ref` of an instance write and of an Operation, and `waiting_approval` in the summary |
| Operation states | `WAITING_APPROVAL` and `CANCELLED` |
| Events | `operation.waiting_approval` and `operation.cancelled`. The events contract becomes 3.0.0 |
| Adapters | `ApprovalGate`, `WithApprovalGate`, its conformance suite, `api/adapters/approval.yaml` and `adapter-check approval` |
| UI | The **Cancel operation** button, the waiting state, the count on the Overview, and the texts about a rule that holds a change |

`:cancel` goes because it works only on a waiting change. To undo a running change, set the older version, as today.

**Each write has one answer:**

| Write | Today | New |
|---|---|---|
| Install or change an addon | `200`, `201`, or `202` when it waits | `200` or `201` |
| Delete an addon | `202` with 2 shapes of the body | `202` with the Operation |
| Adopt an addon, offboard a cluster | `202` | `202`, with the body of today |
| Change the ArgoCD endpoint | `200`, or `202` when it waits | `200` |
| Delete a namespace | `204`, or `202` when it waits | `204` |

**What still protects a change:** Preview before an install or an update, `If-Match` on a write, the protected namespace names, and the delete breaker of ArgoCD.

An endpoint change that was running when the server stopped still ends `FAILED`, with the text that says to send it again. That path stays. Only its approved version goes.

## 5. Event webhooks in the UI

A new page, **Admin > Events**. It is not in Sources, because a webhook gives nothing to runtime-manager.

```
Events                                                [ Add webhook ]

  Name     URL                           Sends        Last sent   Waiting
  alerts   https://hooks.example.com/rm  2 types      10:42       0
  audit    https://bus.example.com/in    every event  09:10       14  failing
           POST https://bus.example.com/in: 503       in the config
```

```
Add webhook
  Name      [ alerts ]
  URL       [ https://hooks.example.com/rm ]
  Secret    [ ******** ]  [ Make one ]
  Send      ( ) Every event
            (o) Only these
                [x] A change failed           operation.failed
                [ ] Every change              operation.
                [ ] Clusters                  cluster.
                [ ] Health of an addon        instance.
                [x] Delete breaker            breaker.
                [ ] Orphans                   orphan.
                [ ] Catalog                   catalog.
  [ Send a test event ]   The service answered 204
                                         [ Cancel ] [ Add ]
```

- **Secret.** It signs each call, and the receiver needs the same one. **Make one** makes 32 random bytes in the browser and shows them once, with a copy button. After that, no page and no answer shows the secret.
- **Send a test event** sends one signed event of the type `adapter.check` and saves nothing. The result is the status code or the error, never the body of the answer. A receiver must answer `2xx` to this type already, and can drop it. The contract says today that this type comes only from `adapter-check`, so that text changes.
- **Edit** and **Delete** are there for a webhook of the UI. One of the config is read only and says so.
- An `http://` URL shows a warning: the events are sent as plain text.

## 6. API

| Call | What |
|---|---|
| `GET /v1/event-sinks` | The sinks of the config and of the API |
| `POST /v1/event-sinks` | Creates one: `name`, `url`, `secret`, `types` |
| `GET`, `PATCH`, `DELETE /v1/event-sinks/{s}` | One sink. `PATCH` and `DELETE` need `If-Match` |
| `POST /v1/event-sinks:test` | Sends one test event and saves nothing |

- A sink has `name`, `type`, `managed_in`, `hidden`, `url`, `types`, `pending`, `dead`, `failing`, `last_error` and `last_delivered`. There is no `has_secret`, because a webhook always has one.
- **`secret`** has at least 16 characters. It is write-only. `PATCH` without it keeps the stored one.
- **A new URL keeps the secret.** This differs from a catalog source and an inventory. Their token is sent to the URL. This secret is never sent, only a signature made with it.
- **`types`** is a list of prefixes, and an empty list means every event. Each entry must match a known type, or the answer is `422`. The config gets the same check, so a config that still names `operation.cancelled` stops the start and does not quietly send nothing.
- The rules for the name and for the `409` of a config entry are the ones of an inventory. The URL rule is the one of a sink in the config.
- The test uses the stored secret when the request has a name and no secret.
- Tests run a few at a time, as for an inventory. The next one gets `429`.

## 7. Data and server

Migration `0014`:

1. Adds the table `event_sinks`: `name`, `url`, `types`, `secret_ref`, `rv` and 2 times. `rv` comes from its own sequence. The secret goes to the encrypted `credentials` table.
2. Ends each Operation that waits as `FAILED`, with "approval is removed; send the change again". A `CANCELLED` one becomes `FAILED` with "cancelled before it started". These 2 updates write no event.
3. Removes what 0.8.0 left: the table `login_states`, `sessions.groups` and `addons.allow_freeform_values`. Version 0.8.0 does not read them.

The column `operations.approval_ref`, the 2 old states in the check and their index stay, because 0.8.0 uses them. The next version with a migration removes them.

**The leader reads the sinks at the start of each pass** (every 5 seconds), so a change needs no restart and no signal. Three rules keep events safe:

- **When the sinks cannot be read, the pass stops before it gives out new events.** They stay in the outbox for the next pass. So a short database error never skips a webhook.
- **The list of sinks and the new delivery rows are in one transaction,** and the sink rows are locked in it. So a deleted webhook gets no new rows.
- **Delete** removes the webhook and its unsent events in one transaction, and then its secret. Today the leader drops the events of unknown sinks once, at its start. It now keeps the ones of both lists.

Each delivery row also says if it is of a webhook of the UI or of a config sink, because both can have the same name. When the config changes, the leader drops the rows of the one that gets no events any more.

When the secret of one webhook cannot be read, its events wait and count as a failed send. The other webhooks go on.

A webhook gets only events that come after it was added, as today. After an edit, an event that waits goes to the new URL. A new list of types counts only for new events.

**Status.** `pending`, `dead`, `last_error` and `last_delivered` come from the rows of `event_deliveries`. `last_delivered` is the time of the newest event that was sent. Events are deleted after 7 days, so the counts look back at most that long.

## 8. Security

- The secret is never in an answer, a log, an audit row, an event, a trace or an error. Tests look for a marker secret in each of them.
- The audit log has an entry for each create, update and delete. It shows the URL and the types, and says when the secret is new.
- The server calls the URL that the admin gives and follows no redirect. This is the rule of today for ArgoCD, a catalog source and an inventory.
- An event never holds values, Operation params or secrets. This does not change.
- One open call fewer: `:approval-callback` needed no login. After this, only the login and the sync of a catalog source are open.

## 9. Upgrade and rollback

1. Decide or cancel each change that waits for an approval. The upgrade ends the ones that are left as `FAILED`.
2. Remove `approval` from the config, in the same change as the new chart version.
3. Remove `operation.waiting_approval` and `operation.cancelled` from `events.sinks[].types`.
4. Send no change until all pods are new.

`helm rollback` to 0.8.0 works with no backup. Version 0.8.0 does not know the webhooks of the UI: it sends them nothing and deletes their unsent events. They are still there after the next upgrade.

## 10. Tests

- **Approval:** no route, field, state or config key is left. Each write of section 4 has its one answer.
- **Migration:** a waiting and a cancelled Operation, no event for them, and 0.8.0 starts on the new schema.
- **Sinks:** create, edit and delete through the API, `If-Match`, a name of the config, and each rule of `types`.
- **Leader:** a new webhook gets the next event with no restart. A failed read of the sinks loses no event. A delete during a pass leaves no row. A secret that cannot be read stops only its own webhook.
- **Secrets:** the marker secret of section 8.
- **UI:** each dialog, the made secret, a failing webhook, and a config one.
- **End to end:** add a webhook through the API on a real server, install an addon, and check the signature of the event that arrives.
