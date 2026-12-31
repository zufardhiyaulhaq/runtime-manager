# HTTP catalog

The catalog of addons, versions and overlays can come from your own service, for example one that reads your database. The service can be in any language. It answers one `GET` call with JSON. runtime-manager reads it and writes it to the database. These changes are not gated, like API catalog changes.

Add the source [in the UI](git-catalog.md#add-a-source-in-the-ui), or in the server config:

```yaml
catalog_sources:
  - name: platform
    type: http
    url: https://catalog.example.com/api
    token_env: CATALOG_TOKEN  # optional; sent as a bearer token
    interval: 5m              # default 5m
```

A source name is a DNS label and is used once; `builtin`, `inline` and `api` are reserved. `url` is `http://` or `https://`. It may not hold a user, a password, a query or a fragment. Use `https://` when you set a token, because `http://` sends it as plain text. `branch` and `path` are only for a [git catalog](git-catalog.md). The server does not start when the URL is wrong, or when the token holds a control character, such as a newline at its end.

The full contract is the OpenAPI file [`api/adapters/catalog.yaml`](../../api/adapters/catalog.yaml). To test your service, run [`adapter-check catalog`](../reference/adapter-check.md#catalog).

## The call

```
GET <url>/catalog?since=<revision>
Authorization: Bearer <token>
```

- `since` is the last revision that runtime-manager applied. It is not there when runtime-manager wants the full catalog: at the first sync after a server starts to lead or after an admin adds or edits the source, after a sync with an error, and in each **Test** in the UI.
- The header `Authorization` is there only when the source has a token.
- The call has 1 minute, with the time to read the answer. A redirect is not followed. An answer can be at most 32 MiB.
- Any status other than `2xx` is a failure. The error names the URL and the status code, never the body.

## The answer

```json
{"revision": "r42",
 "addons": [
   {"name": "ingress", "category": "networking", "target_namespace": "ingress",
    "versions": [{"version": "4.11.0", "status": "default",
                  "artifact": {"repo_url": "https://charts.example.com", "chart": "ingress", "target_revision": "4.11.0"},
                  "default_values": {"replicas": 2}}],
    "overlays": [{"name": "prod", "selector": "env=prod", "priority": 10, "values": {"replicas": 3}}]}]}
```

An addon holds the fields of `POST /v1/addons`, plus `versions` and `overlays`. A version holds the fields of `POST /v1/addons/{a}/versions`, and an overlay the fields of `POST /v1/addons/{a}/overlays`.

`revision` names the content, for example a commit or a counter. Give a new one each time the content changes.

**Nothing changed.** When `revision` equals `since`, runtime-manager applies nothing and does not read `addons`. Then you can leave `addons` out:

```json
{"revision": "r42"}
```

You can also ignore `since` and always send the full catalog. A change with the same revision is not applied.

**Both lists are required in each addon.** Send `versions` and `overlays` every time, also when there are none. An empty list `[]` removes: with `"versions": []` all versions of the addon become `missing`, and with `"overlays": []` all its overlays are deleted. A deleted overlay changes the values of the running Applications that it matched. When your service cannot read its versions or overlays, do not send `[]`. Answer with an error status, such as `500`, and nothing changes.

## When the whole answer fails

In these cases nothing changes. The last good catalog stays, and the error shows in `error` of the source status:

- The body is not a JSON object, or `revision` is missing, empty or not a string.
- A key is set twice in one object, at any depth, also inside `default_values`, `values_schema` and `values`. Many JSON readers keep only the last one, so a second `"overlays": []` could delete overlays with no error.
- The body is not valid UTF-8, or a text has half of a surrogate pair as an escape, such as `\ud800` with no second half.
- `revision` is new, and `addons` is missing or empty. So a broken service cannot make the whole catalog `missing`.
- An addon has no `versions` or no `overlays`, or one of them is `null`.
- `addons`, `versions` or `overlays` is not a list of objects.
- 2 addons have the same name, or 2 versions or 2 overlays of one addon have the same name.
- A name is missing, is empty, holds a `/`, or is `.` or `..`. This is the `name` of an addon or an overlay, and the `version` of a version.
- A name or the revision holds a NUL character.
- The answer has more than 10,000 addons, versions and overlays in total. A git catalog has the same limit for its files.

The rules for the body and for `revision` also hold when `revision` equals `since`.

The names of the top-level fields are exact: `Addons` is not `addons`. runtime-manager ignores an unknown field at the top level.

## When one addon fails

Any other mistake breaks only its own addon. That addon keeps its last good state, its error shows in `errors` of the source status, and the other addons apply. Examples:

- An unknown field. It is an error and not ignored, because it could be a value that you meant to set. Inside `default_values`, `values_schema`, `values` and `ignore_differences` you can use any field.
- A value that the API would refuse with `422`, the status `missing`, or 2 default versions.
- A NUL character in a value or a key. The database cannot store it.
- `"values_schema": null`. Leave the field out when a version has no schema. The other optional fields can be `null`, which is the same as a field that is not there.

Numbers in values are read as 64-bit floats, so a long number can change without an error. Send a long id as a string.

runtime-manager reads each addon, version and overlay as one file of a git catalog. So an error names a file, for example `addons/ingress/versions/4.11.0.yaml` for the version `4.11.0` of `ingress`.

## How a sync applies the answer

The rules are the same as for git. See [How a sync applies the files](git-catalog.md#how-a-sync-applies-the-files): what happens to a version, an overlay or an addon that is gone, who owns an addon, and which deletes the API allows. An addon that this source owns can only change in your service. The API answers a write to it with `409`: `addon <a> is owned by catalog source <s>; change it in the source`.

## When it syncs

The leader syncs each source when it starts to lead, then every `interval`. To sync sooner, let your service call this after each change:

```
POST https://<runtime-manager>/v1/catalog-sources/<source>:sync
```

It needs no token and ignores the body: the content always comes from `GET <url>/catalog`. It answers `202`, or `404` for an unknown source. The leader starts at most one sync of a source every 10 seconds; calls in between merge into one sync at the end of the 10 seconds.

A sync needs memory for the whole catalog, many times its size: in a test, 10 MB of normal versions took about 211 MB. The default memory limit of the chart is `512Mi` (`resources.limits.memory`). Raise it for a large catalog.

`GET /v1/catalog-sources` shows the last revision that was applied, the times and the errors of each source. See [When it syncs](git-catalog.md#when-it-syncs) for each field.
