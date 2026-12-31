# Add a catalog source in the UI

Status: approved 2026-12-31. Target release: 0.6.0. Import and adopt (part 2 of [the UI gaps design](2026-12-31-ui-gaps.md)) then moves to 0.7.0.

## 1. Problem

A git or HTTP catalog can only be set in the server config, under `catalog_sources`. To add one, a user edits the Helm values, makes a Secret for the token and restarts the server. **Admin > Sources** only shows the result.

The server reads the list once, when it starts. The leader makes one sync loop for each source at the same moment. So a new source needs more than a form.

## 2. Goal and non-goals

**Goal:** an admin adds, tests, edits and deletes a git or HTTP catalog source in the UI. It works with no restart, and with more than one replica.

**Non-goals:**
- Inventories in the UI. They have the same limit, and can follow the same way later.
- Sources of a private build (`WithCatalogSource`). They stay in the config.
- SSH, `file://`, or a private CA for git. A `https://` repository with a public certificate works, as today.
- A change of how a sync applies files. The rules in [git-catalog.md](../concepts/git-catalog.md) stay.

## 3. Approaches

| | What | Trade-off |
|---|---|---|
| A. A database table next to the config (chosen) | UI sources live in the database. Config sources still work, and are read only in the UI. | Two places can hold a source, so a name clash needs a rule. |
| B. Database only | The config block goes away. | One place, but it breaks every install that uses the config, and GitOps users lose it. |
| C. The UI writes the config | The server edits its own ConfigMap and restarts. | It needs write access to the cluster, and GitOps tools revert it. |

## 4. What the user sees

**Admin > Sources > Catalog sources** gets an **Add source** button, for admins:

```
Add catalog source
  Name        [ platform ]
  Type        ( Git ) ( HTTP )
  URL         [ https://github.com/you/catalog.git ]
  Branch      [ main ]        Git only
  Folder      [ catalog ]     Git only, empty is the root
  Token       [ ******** ]    only for a private source
  Read every  [ 5 minutes ]
  [ Test ]    12 addons found, 1 with an error
              ingress    3 versions
              vault      owned by api
                                    [ Cancel ] [ Add ]
```

- **Test** is optional. **Add** works without it, because the list shows the sync error a few seconds later.
- The table gets the column **Managed in** (`UI` or `Server config`). The URL is under the name, so that the buttons fit on a screen of 1280 pixels.
- A UI source has **Sync now**, **Edit** and **Delete**. A config source has **Sync now** only.
- An `http://` URL with a token shows a warning: the token is sent as plain text.

**Edit** changes everything except the name and the type. After a change of the URL, the branch or the folder, the dialog warns: addons that are not in the new place get the status `missing`. They keep running, but nobody can install them. **Test** lists these addons by name.

**Delete** says what stays: "The addons stay in the catalog and keep running. You can then edit them in the UI." This is the rule of today for a source that is removed from the config.

## 5. API

All calls are for admins, except the list, which every role reads.

| Call | What |
|---|---|
| `GET /v1/catalog-sources` | Adds `managed_in` (`config` or `api`), `url`, `branch`, `path`, `interval_seconds`, `has_token` |
| `POST /v1/catalog-sources` | Creates a source |
| `GET /v1/catalog-sources/{s}` | One source, with an `ETag` when it is a UI source |
| `PATCH /v1/catalog-sources/{s}` | Changes a source. Needs `If-Match` |
| `DELETE /v1/catalog-sources/{s}` | Deletes a source. Needs `If-Match` |
| `POST /v1/catalog-sources:test` | Reads a source and saves nothing |

- `PATCH` and `DELETE` on a config source answer `409`: `source <s> is set in the server config; change it there`.
- `interval_seconds` is 60 to 86400. The default is 300.
- The checks of the URL, the branch and the path are the ones of the config, moved to one shared function. `file://` is refused here with `422`, so a user cannot make the server read its own disk.
- `builtin`, `inline`, `api` and every name in the config are refused.

**The token** is written in `POST` and `PATCH`, and never read back. In a `PATCH`, no `token` field means "no change" while the URL is the same, and an empty one removes it. With a new URL and no `token` field, the stored token is removed (section 8). The token is in the same call as the URL, so no sync can run with the new URL and the old token.

**Test** answers with the revision, the addons (`name`, `versions`, `overlays`, `error`) and `gone`, the addons of this source that are not there any more. It uses the same parser and owner rules as a sync. A source that cannot be read is `422` with the reason. For an existing source with the same URL and no new token, it uses the stored token.

## 6. Data

Migration `0012` adds one table and changes no other:

```sql
CREATE TABLE catalog_sources (
    name             text PRIMARY KEY,
    type             text NOT NULL CHECK (type IN ('git', 'http')),
    url              text NOT NULL,
    branch           text NOT NULL DEFAULT '',
    path             text NOT NULL DEFAULT '',
    interval_seconds integer NOT NULL DEFAULT 300,
    token_ref        text NOT NULL DEFAULT '',
    rv               bigint NOT NULL DEFAULT nextval('catalog_sources_rv'),
    created_at       timestamptz NOT NULL DEFAULT now(),
    updated_at       timestamptz NOT NULL DEFAULT now()
);
```

The token goes to the encrypted `credentials` table under a new ref for each save, like the ArgoCD token. A trigger sends a notification on each change of a row. `DELETE` also removes the `sync_status` row and the token.

## 7. Server

**One place knows the sources.** The syncer gets a lookup in place of its fixed map: the config first, then the table. The API, the anonymous `:sync` call and the leader all use it, so every replica sees a new source at once.

**A failed lookup is an error, never "no such source".** Today an addon whose source is not configured can be taken over by another source or edited through the API. If a database error looked the same, a sync could take addons that are not its own. So each call reads the names first, and stops when that fails.

**The leader follows the table.** On a notification, and once a minute in case one was lost, it compares its loops with the sources. A new source starts a loop. A changed one stops its loop, waits for its end, and starts again with a full read. A deleted one stops.

**No late write.** A sync that runs during an edit or a delete checks the row and its `rv` in the same transaction that writes the addons. When the row changed, it writes nothing. `rv` comes from a sequence and never comes back, so a source that is deleted and made again does not accept the ETag of the old one.

**Same name in both places.** The API refuses it. It can still happen when the config gets the name later. Then the config wins, the server logs a warning at start, and the list shows the UI source with the text "hidden by the server config". It can only be deleted.

**Move a config source to the UI:** remove it from the config, restart, then add it with the same name. Its addons are kept.

## 8. Security

- **A new URL removes the stored token**, unless the same call sends one. If not, an admin could send a token that they cannot read to a server of their own. The ArgoCD token has this rule already.
- **The server calls the URL that an admin gives.** An admin can do this today with an ArgoCD URL. Redirects are not followed for HTTP. For git, a redirect to another host must not get the token. No test proves this today, so this work adds one. An error shows the URL and the status code, never the body.
- The token is never in an answer, a log, an audit row, an event or an error. Tests check each of them.
- Create, edit and delete each write an audit row. A test writes none.
- **One test at a time in each replica.** A second one gets `429`. A catalog of 10 MB needs about 211 MB of memory to read, and the default limit of the pod is 512 MiB.

## 9. Upgrade and rollback

There is nothing to do for an upgrade. Config sources work as before.

After a rollback to 0.5.0 the table stays and is not used. UI sources stop syncing. Their addons keep running and can be edited through the API. An addon that is edited there belongs to `api` afterwards, so a later upgrade to 0.6.0 does not sync it again. The upgrade note says this.

## 10. Tests

- **Store and API:** each call, each role, `If-Match`, the config name clash, `file://`, the token rules of sections 5 and 8.
- **Leader:** add, edit and delete with no restart; a lost notification; a delete during a sync writes nothing; a database error takes over no addon.
- **UI:** the dialog, the test result, the warnings, and that the token is not kept after the dialog closes.
- **e2e:** add an HTTP source through the API, see its addon, delete the source, and see that the addon is still there.

## 11. Left to the builder

- The exact wording of messages and hints.
- Where the shared URL checks live.
- How the leader names and stores its loops.
