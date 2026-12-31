# Git catalog

The catalog of addons, versions and overlays can live in git instead of in API calls. runtime-manager reads it and writes it to the database. Git changes are not gated, like API catalog changes. To fill the catalog from your own service, see the [HTTP catalog](http-catalog.md).

There are 2 places to add a source: [the UI](#add-a-source-in-the-ui), or the server config:

```yaml
catalog_sources:
  - name: platform
    type: git
    url: https://git.example.com/platform/catalog.git
    branch: main            # default main
    path: catalog           # the folder in the repository; default "" (the root)
    token_env: CATALOG_TOKEN  # optional; sent as the basic-auth password
    interval: 5m            # default 5m
```

A source name is a DNS label and is used once; `builtin`, `inline` and `api` are reserved. `url` is `https://` or `file://`. `file://` is for tests and local use: it runs the `git` binary, so git must be installed (the container image has no git). A private build can add its own source with `server.WithCatalogSource`; a config entry uses it by putting the source's `Name()` in `type`.

## Add a source in the UI

An admin opens **Admin > Sources** and clicks **Add source**. The source syncs a few seconds later, with no restart. It works the same for an [HTTP catalog](http-catalog.md).

- **Test** reads the source and shows its addons and their errors. It saves nothing. One test runs at a time on each replica.
- The URL of a git source must be `https://`. `file://` works only in the server config, so that nobody can use the UI to read the disk of the server.
- The token is stored encrypted in the database, and nobody can read it back. It goes only to the URL that it was saved for: a new URL removes it.
- **Read every** is 1 minute to 1 day.
- The name cannot change. To rename a source, delete it and add it again with the new name: the new one takes its addons over.

**Edit.** After a new URL, branch or folder, the addons that are not in the new place keep running, but nobody can install them: all their versions become `missing`. **Test** in the dialog lists them before you save.

**Delete.** The addons stay in the catalog and keep running. Then you can edit them in the UI.

A source of the server config is read only in the UI. When the config has a source with the same name as one of the UI, only the one of the config is used. The page says so, and the server logs a warning at start.

The same calls are in the API: `POST /v1/catalog-sources`, `GET`, `PATCH` and `DELETE /v1/catalog-sources/{s}`, and `POST /v1/catalog-sources:test`.

## Layout

```
<path>/addons/<addon>/addon.yaml
<path>/addons/<addon>/versions/<version>.yaml
<path>/addons/<addon>/overlays/<overlay>.yaml
```

Each file is the body of the matching API call in YAML: `POST /v1/addons`, `POST /v1/addons/{a}/versions` and `POST /v1/addons/{a}/overlays`. The name comes from the path. A `name` (or `version`) field may be left out; when it is there, it must match the path.

```yaml
# addons/ingress/addon.yaml
target_namespace: ingress
category: networking
---
# addons/ingress/versions/4.11.0.yaml
artifact: {repo_url: https://charts.example.com, chart: ingress, target_revision: 4.11.0}
status: default
default_values: {replicas: 2}
---
# addons/ingress/overlays/prod.yaml
selector: env=prod
priority: 10
values: {replicas: 3}
```

(The `---` lines only split the example; each file holds one document.)

A version may use status `available`, `default`, `deprecated` or `blocked`. `missing` is set only by runtime-manager. Files outside `addons/<addon>/` are ignored.

## How a sync applies the files

An [HTTP catalog](http-catalog.md) uses the same rules: there, "gone from git" means "not in the answer". Each addon is applied on its own, all or nothing:

- **A broken addon folder** keeps its last good state, and its error shows in `errors` of the source status. A broken folder has any of: bad YAML, a YAML anchor or alias (`&x`, `*x`), an unknown field, an unknown file (for example `notes.txt` or `x.yml`), a name that does not match the path, status `missing`, 2 default versions, no `addon.yaml`, or a value the API would refuse with `422`. The other addons still apply.
- **An addon that the API or another source owns** is skipped, and its error says `owned by <owner>`.
- **An addon of a source that is gone** (you deleted it in the UI, or removed or renamed it in the config) is taken over: its source, and the source of its overlays, become this source. The audit row of the sync names it under `taken_over`, with the old owner. So renaming a source in the config moves its addons to the new name on the first sync.
- **Present files** are written when they differ from the database. A file that did not change is not written again, so its ETag stays.
- **A version that is gone from git** becomes `missing`. Its row stays, so running instances keep working and render as before. A `missing` version takes no new installs. When the file comes back, the version gets its status from the file again.
- **An overlay that is gone from git** is deleted.
- **An addon folder that is gone from git** keeps its addon row and its overlays; all its versions become `missing`.

A sync never changes an instance row and never uninstalls anything. But an overlay is part of the values of every running Application it matches: changing or removing an overlay file changes the values of those Applications at their next render. A removed addon folder keeps its overlays, so its running Applications keep their values. Each sync that changed rows writes one audit row (actor `catalog:<source>`, action `sync`, object `catalog_source/<source>`, with the revision and the changed addons) and one `catalog.synced` event.

An addon that a source owns can only change in its source. The API answers `PATCH` or `DELETE` on the addon, and any write to its versions or overlays, with `409`: `addon <a> is owned by catalog source <s>; change it in the source`. 2 deletes are allowed, to clean up what git removed:

- `DELETE` of a version whose status is `missing`.
- `DELETE` of the addon when all its versions are `missing` (for example, its folder is gone from git) or it has no versions. Its versions and overlays go with it.

Both still answer `409` while an instance uses what they would delete.

An addon of a source that is gone is released: the API may change it. The first API write to it (to the addon, a version or an overlay) makes `api` its source, and the source of its overlays, in the same transaction. From then on it is an API addon, and a source that later holds the same addon folder skips it.

## When it syncs

The leader syncs each source when it starts to lead, then every `interval`. A source of the UI also syncs in full when you add or edit it. The first sync after it starts to lead reads the whole source, so a change of the source config (a new `path`, or a `url` of a mirror with the same commits) or of the file rules after an upgrade is applied at once, without a new commit. Rows that did not change are not written. Later syncs ask only for what changed since the last revision. To sync sooner, point a git webhook at:

```
POST https://<runtime-manager>/v1/catalog-sources/<source>:sync
```

It needs no token and ignores the body: the content always comes from git. It answers `202`, or `404` for an unknown source. The leader runs at most one sync of a source every 10 seconds; calls in between merge into one sync at the end of the 10 seconds.

A sync needs memory for the whole catalog, many times its size: in a test, 10 MB of normal versions took about 211 MB. The default memory limit of the chart is `512Mi` (`resources.limits.memory`). Raise it for a large catalog.

A failed fetch changes no catalog row. An empty or missing catalog folder (or branch) is a failed fetch too, and so is a folder that has files but no `addons/<addon>/` folder (error `no addons/<addon>/ folder under the source path`). So a wrong `path`, or a commit that moves the folder, cannot mark the whole catalog `missing` or delete its overlays: the last good state stays. `GET /v1/catalog-sources` shows each source with `type`, `revision` (the last one applied), `last_attempt_at`, `last_success_at`, `error` (empty after a good sync) and `errors` (per addon). A failed fetch keeps `errors` from the last good sync. A `catalog.sync_failed` event is written when the error or the addon errors change and something fails, not on every attempt.

