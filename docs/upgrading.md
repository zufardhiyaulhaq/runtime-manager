# Upgrading

## Policy

- Versions follow SemVer. The chart version and the image tag move together: chart `X.Y.Z` runs image `vX.Y.Z`.
- Before 1.0, a minor version (`0.Y.0`) may change the config or the API. This page says so.
- A published chart version is never changed. A fix is a new version.
- Database migrations run at start, once, even with many replicas. They only move forward.
- **Back up PostgreSQL before every upgrade, and keep `RUNTIME_MANAGER_DB_KEY`.** After a migration, the backup is the only way back to the older version, unless the entry of the version says something else. See [Roll back](#roll-back).

## How to upgrade

1. Read the entry for your target version below.
2. Back up the database. Check that you can restore the backup.
3. Run:

   ```console
   helm repo update
   helm upgrade runtime-manager runtime-manager/runtime-manager \
     --version X.Y.Z -n runtime-manager -f values.yaml
   ```

4. [Verify the image](setup/install.md#verify-the-image) if you want to check the release.

When the new version has a migration, the first new pod runs it at start. The old pods then work on the new schema until they stop. A build from before 0.1.0 can be not Ready from that moment: see [its notes](#during-the-rollout).

## Roll back

When no migration ran since the older version, `helm rollback` is enough. The entry of each version names its migrations.

After a migration, `helm rollback` alone is not enough, unless the entry of the version says that it is. The older version starts on the newer schema, but it was not made for it, and no migration goes back. You need the backup from before the upgrade:

1. Stop all replicas. For the chart: `kubectl scale deployment runtime-manager -n runtime-manager --replicas=0`. Wait until no pod is left.
2. Restore the backup into an empty database. A restore over the newer schema can leave its tables and migration rows there, and `/readyz` does not show that mistake.
3. Compare the restored data with what changed since the backup, before you start anything. The reconciler starts with the first pod and makes ArgoCD match the database. So an addon that was upgraded after the backup goes back to its older version, and one that was uninstalled comes back. Clusters and addons that were added after the backup are not in the database, but they can still be in ArgoCD.
4. Find the revision of the older version and start it. Without a revision, `helm rollback` takes the previous one, and after a second try of the upgrade that is the new version again.

   ```console
   helm history runtime-manager -n runtime-manager
   helm rollback runtime-manager <revision> -n runtime-manager
   ```

5. Check that the pods run the older image and are Ready.

## Unreleased

**Approval is gone (breaking).** Every change starts when you send it. **Event webhooks are in the UI:** add, test, edit and delete one in **Admin > Events**, with no restart. See [Events](concepts/events.md).

Before you upgrade:

1. Decide or cancel each change that waits for an approval. The upgrade ends the ones that are left as `FAILED`, with the message `approval is removed; send the change again`.
2. Remove `approval` from the config, in the same change as the new version. The server does not start with it.
3. Remove `operation.waiting_approval` and `operation.cancelled` from `events.sinks[].types`. An entry that matches no event type now stops the start.

Wait until all pods are new, before you send a change.

What else changed:

- **API.** `POST /v1/operations/{id}:cancel` and `:approval-callback` are gone. So are the states `WAITING_APPROVAL` and `CANCELLED`, `waiting_approval` in the summary, and the fields `approval_ref`, `gate` and `gate_ref`. A write never answers that it waits: an install answers `200` or `201`, a new endpoint `200`, and a delete of a namespace `204`. New: `/v1/event-sinks`.
- **Events.** The contract `events.yaml` is now 3.0.0. `operation.waiting_approval` and `operation.cancelled` are gone. The test event `adapter.check` can now also come from the UI, so your service must answer it with a `2xx`.
- **Adapters.** `ApprovalGate`, `server.WithApprovalGate`, `conformance.ApprovalGate`, the contract `approval.yaml` and `adapter-check approval` are gone.

**Migration.** One new table, `event_sinks`. The changes that wait or were cancelled become `FAILED`, and no event is sent for them. The migration also removes the table `login_states` and the columns `sessions.groups` and `addons.allow_freeform_values`, which 0.8.0 does not use.

`helm rollback` to 0.8.0 works with no backup. 0.8.0 does not know the webhooks of the UI: it sends them nothing and deletes the events that wait for them. The webhooks are there again after the next upgrade. When 0.8.0 still has approval rules, decide or cancel each waiting change before you upgrade again, and let each running offboard end: the migration does not run a second time.

## 0.8.0

**One admin login, no roles (breaking).** The roles, the groups, the static tokens and SSO are gone. One admin token can do everything, and without it nothing is readable. See [Login](setup/login.md).

Before you upgrade:

1. Check that the Secret in `existingSecret` has the key `RM_ADMIN_TOKEN` with at least 32 characters. When your token is in another env var, set `config.admin_token_env` to its name. This command prints only the length:

   ```console
   kubectl -n runtime-manager get secret runtime-manager-env -o jsonpath='{.data.RM_ADMIN_TOKEN}' | base64 -d | tr -d '\n' | wc -c
   ```

2. Remove `auth` from the config. The chart and the server refuse a config that still has it.
3. Remove `allow_freeform_values` from your catalog files from your [HTTP catalog](concepts/http-catalog.md) and from scripts that create or change addons. An addon of a catalog that still has it gets an error and keeps its last good state. The API answers `400`.
4. Give the admin token to each script that used another token or a JWT. A person who had read-only access has no access now.

Wait until all pods are new, before you log in or change something. An old pod answers `403` to a session that a new pod made, and it can refuse free-form values that wait for an approval.

After the upgrade, log in again when you used SSO.

What else changed:

- **Audit log.** The actor of every new change is `admin`. Old rows keep their names.
- **Free-form values.** Every addon takes values that its schema does not know. The setting `allow_freeform_values` is gone.
- **API.** `GET /v1/me` has only `csrf_token`. `GET /auth/login` and `GET /auth/callback` are gone. `403` is now only for the [CSRF rule](setup/login.md#csrf-rule).
- **Go adapters.** `Authenticator` and `Authorizer` are gone, with `server.WithAuthenticator` and `server.WithAuthorizer`.
- **Metrics.** `runtime_manager_oidc_ready` is gone.

**Migration:** none, so `helm rollback` to 0.7.0 is enough. It brings back the old config with `auth`. Two things to know then:

- Log out and log in again. A session from the new version has no role in 0.7.0.
- A change that waits for an approval and has free-form values fails when it is approved in 0.7.0, unless the addon allowed them there. Send the change again.

## 0.7.0

This version breaks the API, the config and the adapters, and it has a migration that removes columns. **Back up the database first.** `helm rollback` alone does not work: 0.6.0 cannot use the new schema. See [Roll back](#roll-back).

New:

- **Add, test, edit and delete an inventory in the UI,** in **Admin > Sources**. See [Inventories](concepts/inventories.md).
- **Onboard a cluster from an inventory in the UI.** Pick it from the list. When the inventory has its kubeconfig, you paste nothing.
- **Offboard removes the ServiceAccount** of a cluster whose inventory has the kubeconfig. **Rotate token** and **Change address** then need no kubeconfig either.

Changed:

- **One adapter for clusters.** An inventory can now also give the kubeconfig, with the new call `GET /clusters/{name}/kubeconfig`. Access providers are removed: the config key `access_providers`, the request field `access.provider`, the contract `access.yaml`, `server.WithAccessProvider` and `adapter-check access`.
- **A cluster has labels only.** `env` and `provider` are removed from the API, from the answers of an inventory and from the events. An adopt needs no `env` any more.
- **Approval rules** have no `env`. Use `cluster_selector: {env: prod}`.
- **Value templates** have no `.Cluster.Env` and `.Cluster.Provider`. Use `.Cluster.Labels.env` and `.Cluster.Labels.provider`.

**Migration.** One new table, `inventories`. The columns `env`, `provider` and `access_provider` of `clusters` are removed. Before that, `env` and `provider` of each cluster become the labels `env` and `provider`, unless the cluster has that label already. So an overlay, a selector or an approval rule that uses these labels can match more clusters than before. For a cluster of an inventory, the next re-read writes the labels of the inventory again. Add `env` and `provider` to the labels in your inventory before the upgrade when you need them.

Steps:

1. Build the kubeconfig call into your inventory service, when you used an access provider. Remove `access_providers` from the config.
2. In approval rules, replace `env: [prod]` with `cluster_selector: {env: prod}`. A rule for 2 envs becomes 2 rules. The server does not start with one of the removed keys.
3. Check `env` and `provider` of your clusters. Each must be a valid [label value](https://kubernetes.io/docs/concepts/overview/working-with-objects/labels/#syntax-and-character-set). The old version accepted any text, and the migration does not change it. With a value such as `Prod EU`, a repeated onboard call with these labels answers `422`.
4. Back up the database. Then upgrade. Old pods show errors from the migration until they stop.
5. In the default values, overlays and instance values, replace `.Cluster.Env` with `.Cluster.Labels.env` and `.Cluster.Provider` with `.Cluster.Labels.provider`. An instance that still has the old name keeps what runs, and its `last_error` says why.

## 0.6.0

Admins can add, test, edit and delete a git or HTTP catalog source in **Admin > Sources**. See [Add a source in the UI](concepts/git-catalog.md#add-a-source-in-the-ui). Sources of the server config work as before.

- **Migration.** One new table, `catalog_sources`, with its sequence. No other table changes.
- **During the rollout.** Add a source after every replica runs the new version. An older replica does not know the sources of the UI.
- **Rollback to 0.5.0.** `helm rollback` is enough, because 0.5.0 does not use the new table. The sources of the UI then stop. Their addons keep running, and 0.5.0 treats them as addons of a source that is gone: a source of the config that has the same addon takes it over, and an addon that you edit belongs to the API. After the next upgrade, the sources of the UI sync again, but they skip these addons (`owned by <owner>`).
- **API.** `GET /v1/catalog-sources` has new fields: `managed_in`, `url`, `branch`, `path`, `interval_seconds`, `has_token` and `hidden`. So every role can now see the URL of a source of the server config. It can list 2 sources with the same name: one with `managed_in: config`, and a hidden one with `managed_in: api`.

## 0.5.0

No migration, so `helm rollback` to 0.4.0 works. The config and the API do not change.

New in the UI, for admins:

- **Onboard a cluster from a kubeconfig.** Paste it or choose the file. The server and the CA come from it. The refs are under **Advanced**. See [Onboard a cluster](concepts/ui.md#onboard-a-cluster).
- **Rotate token** takes a pasted kubeconfig. A cluster that was onboarded with a pasted one needs it.
- **Change address** and **Change login** on the page of a cluster.
- **Edit** and **Delete** an ArgoCD instance, and stop new clusters on it.
- **Sync now** on a catalog source.

runtime-manager never stores a pasted kubeconfig. So the offboard of such a cluster leaves its ServiceAccount and token on it. See [What you paste](concepts/ui.md#what-you-paste).

## 0.4.0

No migration, so `helm rollback` to 0.3.0 works. The config needs no change, unless you used a private Helm repository for the namespaces chart.

0.3.0 still needs the catalog addon `system-namespaces` for namespaces. If you may roll back, keep that addon until you are sure that you stay on this version. This version refuses a new addon with that name, so you cannot add it again before the rollback. If you deleted it already, add it again, with its default version, right after `helm rollback`. Until then, 0.3.0 cannot update the namespaces Application, and a namespace `PUT` answers `422`. A `GET` of a namespace and the list of namespaces still work. The namespaces stay on the cluster.

New:

- **Manage namespaces in the UI.** The Namespaces tab of a cluster is not read only any more. Operators create a namespace, edit its labels and annotations, stop managing it, and manage it again. See [Namespaces](concepts/namespaces.md#in-the-ui).

Changed:

- **The namespaces chart is built in.** The server makes the Application `<cluster>-namespaces` from the chart `system-namespaces` of this release. By default ArgoCD reads it from the public Helm repository of runtime-manager. The new config block `namespaces.chart` sets another repository. See [Configuration](reference/configuration.md#namespaces).
- **The addon name `system-namespaces` is reserved.** The API refuses an addon with this name with `422`. A git or HTTP catalog skips such an entry and lists the reason in the `errors` of the source.
- **The old catalog addon `system-namespaces` is not used any more.** The server does not delete it, and logs one warning at start while it exists. Its catalog overlays, its default values and its ArgoCD options (sync options, sync wave) no longer apply to the namespaces Application.
- **A new namespace cannot take a protected name:** `kube-system`, `kube-public`, `kube-node-lease`, `default` or the namespace of the cluster's ArgoCD. A namespace with such a name that is managed already stays. See [Namespaces](concepts/namespaces.md#protected-names).

Steps:

1. Before the upgrade: if the old addon `system-namespaces` reads the chart from a private Helm repository, set `config.namespaces.chart.repo_url` to that repository. The server does not copy it from the addon. Without it, the namespaces Application of every cluster moves to the public repository.
2. After the upgrade, when you are sure that you do not roll back: delete the addon `system-namespaces` with the API. With a git or HTTP catalog, remove its folder or entry first. The sync keeps the addon row and marks its versions `missing`, so the warning at start stays. When its versions show `missing`, delete the addon with the API. You can delete it, but you cannot change it: a `PATCH` of it answers `422`.

## 0.3.0

No migration and no API change, so `helm rollback` to 0.2.0 is enough. The config needs no change.

New:

- **Set the ArgoCD token in the UI.** The dialog that creates an ArgoCD instance has a token field, and each instance has a **Set token** or **Change token** button. Before, the token went in only through the API. See [Install](setup/install.md#6-add-your-argocd-instance).

## 0.2.0

No migration, so `helm rollback` to 0.1.0 is enough. The config needs no change.

New:

- **Log in to the UI with a static token.** With `auth.static_tokens` and no `auth.oidc`, the UI now has a login page that asks for a token. Before, it said that browser login is not configured. See [Login](setup/login.md).

Check this:

- **Every static token can now log in with a browser, also one that you made for a script.** It gives the same rights as before in the API. Anybody who can open runtime-manager can also see the login page.

## 0.1.0 (first release)

The first release. There is no older release to upgrade from: start with the [install guide](setup/install.md). If you run a build from `main`, read [the changes on `main` before 0.1.0](#changes-on-main-before-010).

Known limits:

- Roles are global (`viewer`, `operator`, `admin`). There is no scope per team or per cluster.
- Traces are the only OpenTelemetry signal.

### Adapters in 0.1.0

These parts need no migration, so the number of the last migration does not show if your build has them. Run `runtime-manager -h` with the image of your build. When the help names `adapter-check`, the build has them. Do not run `adapter-check` itself for this test: an older build ignores the word and starts the server.

A private build that calls `server.Run` in its own program does not have the command, also when it has the other parts. It has them when the folder `api/adapters` is in the runtime-manager module that it uses.

New:

- **5 contract files.** [`api/adapters`](../api/adapters) has one OpenAPI file for each service that you can build: `inventory.yaml`, `access.yaml`, `approval.yaml`, `events.yaml` and `catalog.yaml`. The calls of the first 4 did not change, so a service that follows the docs needs no change. See [Write an adapter service](concepts/adapters.md#write-an-adapter-service).
- **The command `runtime-manager adapter-check`.** It tests such a service against its contract. See [adapter-check](reference/adapter-check.md).
- **The catalog type `http`.** The catalog can come from your own service. In each addon, both lists `versions` and `overlays` are required. An empty list removes what was there. See [HTTP catalog](concepts/http-catalog.md).
- **The event type `adapter.check`.** Only `adapter-check` sends it. Drop it, and answer with a `2xx`.

Check these:

- **Your event receivers must refuse a bad signature and a timestamp more than 5 minutes from their clock.** This is a rule of the contract now. runtime-manager still sends events to a receiver that does not, but anybody who finds its URL can send it events, and `adapter-check events` fails. See [the webhook](concepts/events.md#the-webhook).
- **Add a catalog source with `type: http` after the rollout.** An older build does not know this type and stops at start, with an error such as `url, branch, path and token_env are only for type git`. So change the config when every replica runs the new build. Before a rollback, remove the source from the config again.
- **The name `http` is reserved for a catalog source.** A private build that adds its own source with this name does not start. Give the source another name.
- **The `priority` of an overlay must be from -2147483648 to 2147483647.** The API answers `422` for another number. In a catalog source it breaks only its own addon, which keeps its last good state. Before, it also stopped the sync of the addons after it.
- **The text of one error is different.** A write to an addon that a source owns still answers `409`, but the text now ends with `change it in the source`. Before, it was `change it in git`.
- **2 extensions of `api/openapi.yaml` are replaced.** `x-inventory-http-protocol` and `x-access-http-protocol` had the calls of an inventory and an access provider. Now each has only `contract`, the path of the contract file. A tool that reads them must read that file.

## Changes on main before 0.1.0

This section has the changes on `main` after 2026-12-12. 0.1.0 is the first release that has them. Read it when you run an older build from `main`. First look [which build you have](#which-build-you-have). Then do the steps in this order: [before the upgrade](#before-the-upgrade), the upgrade [to the release](#how-to-upgrade) or [from a clone](setup/install.md#upgrade-from-a-clone) with [what happens during the rollout](#during-the-rollout), and [after the upgrade](#after-the-upgrade). Every build also needs the list "Check these" in [Adapters in 0.1.0](#adapters-in-010): read it before the upgrade. [What works in another way](#what-works-in-another-way) has the other changes.

### Which build you have

The database knows the last migration that ran. Look at it before the upgrade:

```sql
SELECT max(version) FROM schema_migrations;
```

Run it before the first try of the upgrade. The first new pod migrates the database, also when the upgrade fails after that, and then the query shows the new number while the older build still runs. After a failed try, use the number in the backup from before that try, or look at the image of the pods.

| Result | Your build | What to do |
|---|---|---|
| `5` or less | `main` from before 2026-12-13. It cannot adopt clusters: the API has no `POST /v1/clusters/{c}:adopt`. | Every step, and [Adapters in 0.1.0](#adapters-in-010). |
| `6` | `main` of 2026-12-13. It is the first build that can adopt clusters. | Every step, and [Adapters in 0.1.0](#adapters-in-010). |
| `9` | `main` of 2026-12-14. It has a part of the changes already. | Before the upgrade, only steps 1, 3, 5, 6 and 9. Read also [Adapters in 0.1.0](#adapters-in-010). |
| `11` | It has all migrations of this section. | No step, if the build is from `main`. Read [Adapters in 0.1.0](#adapters-in-010). |
| Another number | A build from a branch. | Every step, and [Adapters in 0.1.0](#adapters-in-010). |

The text below calls a build by this number, for example "a build with migration `9`".

### Before the upgrade

1. **Back up the database, and check your copy of the DB key.** This upgrade has migrations, so a rollback needs the backup. An earlier install guide told you to copy the key from a file, and that key could be a wrong one. Compare your copy with [the key in the Secret](setup/install.md#2-create-the-secret).
2. **Check `max_connections` of your PostgreSQL.** The reconciler works on 10 clusters of one ArgoCD at the same time (`reconcile.cluster_concurrency`). So a replica now opens up to 29 connections. Before, it was about 13 on a machine with 4 CPUs. See [Database connections](setup/install.md#database-connections).
3. **Check `DATABASE_URL`.** A special character in the password, such as `/`, `#` or `?`, must be percent-encoded. The [install commands](setup/install.md#2-create-the-secret) do this now. runtime-manager does not start with a URL that looks as if the password cut it. A URL that works today is refused only when its database name has an `@`, and only in 2 cases. Write the `@` as `%40` there:
   - After the `@` comes a name with a `.` or a `:`, and then a `/`, as in `postgres://rm:pw@db.example.com/x@team.a/y`.
   - The URL has a port but no user, because the user comes from `PGUSER`, as in `postgres://db.example.com:5432/db@x`.

   The error does not show the URL any more, because it could show a part of the password. If a pod log of an older build shows `cannot parse` or `failed to connect` with a part of your password, change the password.
4. **Check the `kinds` of your approval rules** against the list of kinds. An unknown kind now stops the start. Before, such a rule matched nothing, and the change ran with no approval.
5. **Check your approval service.** The same `operation_id` can come more than once, and the answer must have the same `ref` each time. This was already possible before, but the docs did not say it. A private gate that uses `conformance.ApprovalGate` in its tests is now checked for it.
6. **Check the `url` of each ArgoCD instance.** A redirect in front of ArgoCD is now an error, except a `307` or a `308` to the same host name that keeps the query. Before, a create or a delete arrived as a read after a `301` or a `302`, and runtime-manager could take the answer for a success. With another redirect, every instance on its clusters becomes `UNKNOWN` after the upgrade. This command must show `200`, or a `307` or a `308` to the same host name:

   ```console
   curl -s -o /dev/null -w '%{http_code} %{redirect_url}\n' <url>/api/version
   ```

   If not, correct it, if you can before the upgrade:

   1. Have the API token of this ArgoCD ready. runtime-manager never shows the stored one. You can also [make a new one](setup/argocd.md).
   2. Set the address that answers with `PATCH /v1/argocd-instances/<i>`.
   3. Set the token again with `PUT /v1/argocd-instances/<i>/credentials`. See [the calls](setup/argocd.md#the-same-argocd-with-a-new-address).

   Step 3 is right for every build. A build with migration `9` or later removes the token when the `url` changes, and nothing runs on the clusters of this ArgoCD until you set it. A build with migration `6` or less keeps the token. `GET /v1/argocd-instances/<i>` shows if a token is there: without one, `has_credentials` is `false`. See [Redirects](setup/argocd.md#redirects).
7. **Replace kubeconfigs that do not hold their login inline.** One with `exec`, `auth-provider`, `tokenFile`, `client-certificate`, `client-key` or `certificate-authority` in its current context is now refused with `422`. So is one with a user, a password, a query or a fragment in `server`. This is also true for a kubeconfig that a cluster reads from a ref or an access provider: the cluster goes on working, but its next rotation or move answers `422`, and an offboard keeps the ServiceAccount. See [what a kubeconfig may hold](concepts/clusters.md#what-a-kubeconfig-may-hold).
8. **Let every endpoint change end.** If an earlier move could not delete the old ArgoCD record, send `PATCH /v1/clusters/<c>/argocd-endpoint` with an empty `argocd_endpoint`. After the upgrade, runtime-manager does not know that it made the old record. It then leaves that record and reports it, and you delete it in ArgoCD.
9. **Check what reads the API and the events:**
   - Every `cluster.` event now has `origin` in `data` (`onboarded` or `adopted`). A sink that reads `data` with a strict schema must allow the new field. There are 2 new types, `cluster.adopted` and `cluster.released`. See [Events](concepts/events.md).
   - A script that onboards a cluster which ArgoCD already has, changes the `url` of an ArgoCD instance, reads the counts of `GET /v1/summary`, or reads the text of an error about values must change. See [what works in another way](#what-works-in-another-way).
10. **If you do not use the chart,** set `terminationGracePeriodSeconds` to at least 90 in your own Deployment. A replica that stops now gives running calls up to 75 seconds. The chart sets 90, so a rollout can take longer.

### During the rollout

The first new pod runs these migrations. They only move forward:

| Migration | What it does |
|---|---|
| `0006_cluster_origin.sql` | Adds `origin` to every cluster (`onboarded` for the ones you have) and a list of servers for onboardings that are not finished. Replaces the function that writes the cluster events. |
| `0007_record_servers.sql` | For each onboarded cluster that is `READY` or `OFFBOARDING`, stores the current server as the one where runtime-manager made the record. Changes no other column and no adopted cluster. |
| `0008_record_servers_notify.sql` | Replaces the trigger that wakes the reconciler, so a change of this list does not wake it. |
| `0009_operation_active_time.sql` | Adds 2 columns for the new timeout of Operations. Operations that run during the upgrade start at 0. |
| `0010_unfinished.sql` | Adds 3 columns for the removal of an onboarding that is not finished. |
| `0011_auto_installs.sql` | Adds 2 columns and a trigger for automatic installs that fail. Nothing is installed on the clusters that you have. |

**The API can have a gap when your build has migration `6` or less.** Such a build starts on the new schema, but its `/readyz` answers `503` and never gets better, so it gets no traffic. This has 2 results:

- The old replicas are not Ready as soon as the first new pod has migrated. The API does not answer until that pod is Ready. If that pod fails, no replica serves the API. Then correct the cause, or [roll back](#roll-back) with the backup.
- `helm rollback` without a restore gives pods that are never Ready.

A build with migration `9` or later stays Ready on the schema of a later version, so its upgrades do not have this gap. A rollback still needs the backup: Ready does not mean that the older build works right on the newer schema.

**Onboard, move and adopt nothing until every replica runs the new build.** An old replica can still be the leader for a while, also when it is not Ready, and it does not know the new data:

| Your build | What an old replica does wrong |
|---|---|
| Migration `5` or less | It does not know adopted clusters. When it runs the release of one, it deletes the ArgoCD record. |
| Migration `6` or less | It does not update the list of servers when it moves a cluster, and it empties the list when an onboarding ends. It also deletes every ArgoCD record with the cluster's name. It counts the timeout of an Operation from the start, as before. |
| Migration `9` or less | Failed or lost automatic installs of a cluster that it onboards are not shown and not finished. |

Never run a build that cannot adopt clusters (migration `5` or less) against a database that has adopted clusters. Roll back only with the backup from before the upgrade. Clusters that you adopted after the backup are not in it. Their ArgoCD records and addons stay as they are, and you can adopt the clusters again after the next upgrade.

### After the upgrade

Look at the `last_error` of every cluster, and at the clusters that are `ONBOARDING`. Then do what applies to you:

- **`last_error` starts with `project:`.** runtime-manager now changes or deletes an AppProject or an Application only when it has the label `runtime-manager.io/managed-by=runtime-manager`. Before, onboarding replaced the spec of a project `addons-<cluster>` that was there already, and ArgoCD did not add the label. Nothing on such a cluster is changed now. If the project is only for runtime-manager, add the label to it. See [What belongs to runtime-manager](concepts/clusters.md#what-belongs-to-runtime-manager).
- **`last_error` starts with `cluster record:`.** ArgoCD has a second record of the cluster, or a server is reserved after a move that was cut, also one from before the upgrade. The text says what ends it. See [ArgoCD cluster records](concepts/clusters.md#argocd-cluster-records).
- **`last_error` starts with `cluster record: the list of servers`, or an older build onboarded or moved a cluster during the rollout.** Do the [repair of the list of servers](#repair-the-list-of-servers).
- **A cluster was `ONBOARDING` before the upgrade.** It is not in the list of unmanaged clusters. Send its onboard call once more. The call finishes the onboarding, or it finds that the record in ArgoCD is not from runtime-manager, and then the list shows that record. You can also [remove the onboarding](concepts/clusters.md#remove-an-onboarding-that-is-not-finished).
- **2 clusters share one API server.** They go on working. They can have the same token Secret from before the upgrade, so a rotation or an offboard of one of them keeps that Secret and says so. Rotate the token of both before you move one of them to another address: each one then has a Secret with its own name. Without this, the 2 addresses are different after the move, and a rotation or an offboard deletes the Secret that the other cluster still uses. The same is true for 2 clusters that have 2 URLs of one API server: rotate both, one right after the other. ArgoCD cannot log in to the second one between the 2 rotations. See [the ServiceAccount on the cluster](concepts/clusters.md#the-serviceaccount-on-the-cluster).
- **A stored URL holds a password, or is not valid.** The `server` and `proxy_url` of a cluster and the `url` of an ArgoCD instance need a scheme and a host, and must not hold a user, a password, a query or a fragment. A new one that breaks this answers `422`. Clusters and instances that have one already go on working, also when you rotate, refresh or offboard. But the next change of such an endpoint answers `422` until the same call also corrects the old value. This is also true for a stored `server` without a scheme, such as `10.0.0.10:6443`. An onboarding that is not finished needs a correct endpoint in its next call. Find these URLs with:

  ```sql
  SELECT 'cluster' AS kind, name FROM clusters
  WHERE argocd_endpoint->>'server' ~ '[@?#]' OR argocd_endpoint->>'server' !~* '^https?://'
    OR argocd_endpoint->>'proxy_url' ~ '[@?#]' OR argocd_endpoint->>'proxy_url' !~* '^((https?|socks5)://|$)'
  UNION ALL
  SELECT 'argocd instance', name FROM argocd_instances WHERE url ~ '[@?#]' OR url !~* '^https?://';
  ```

  Every viewer can read a password in such a URL. Remove it in this order:
  1. Make sure that ArgoCD can use the proxy or the server without it.
  2. If the endpoint comes from an inventory, correct the inventory too. Until then, it reports this cluster as an error and does not update its env and labels.
  3. Send `PATCH /v1/clusters/<c>/argocd-endpoint` with the new `proxy_url` or `server`. An empty `proxy_url` removes the proxy. For an ArgoCD instance, send `PATCH /v1/argocd-instances/<i>` with the new `url`, and then [set its token again](setup/argocd.md#move-an-argocd-to-a-new-url). The endpoint of an adopted cluster cannot change: release it, correct its record in ArgoCD, and adopt it again.
  4. Change the password itself, at the proxy, the API server or ArgoCD. The old value stays readable in the audit log, which is never deleted, and in the params of old Operations. The entries of step 3 have it too. It can also be in the `inventory_note` of a cluster until the inventory is corrected, and in an old `last_error`.

### Repair the list of servers

runtime-manager stores at which servers it made the ArgoCD records of a cluster (`record_servers`). Migration `0007` fills this list, and it does not run a second time on the same database. A build without `0007` does not update the list. So the list is wrong when such a build onboards or moves a cluster after the migration, for example during the rollout. The `last_error` of the cluster can then start with `cluster record: the list of servers`, but it can also be empty.

- Wait until all replicas run the new build.
- Check in ArgoCD that runtime-manager made the records at the servers of these clusters.
- Then run this statement in the database:

  ```sql
  UPDATE clusters SET record_servers = ARRAY[rtrim(argocd_endpoint->>'server', '/')]
  WHERE origin = 'onboarded' AND state IN ('READY', 'OFFBOARDING')
    AND rtrim(argocd_endpoint->>'server', '/') <> ''
    AND NOT rtrim(argocd_endpoint->>'server', '/') = ANY (record_servers);
  ```

The text goes away in the next pass after the statement. If ArgoCD still has a record of the cluster at the other server, `last_error` then names it as a record that runtime-manager cannot prove it made. Delete it in ArgoCD by its server when nobody else uses it.

Without the statement, runtime-manager takes the record of such a cluster for one of someone else. A rotation, a login change and a move that keeps the server answer `409`, and an offboard leaves the record and says so. Nothing is deleted by mistake. When the list of a `READY` cluster has another server in place of the current one, no other cluster can use that other server.

### What works in another way

"Before" means an older build here. A build with migration `6` or `9` has some of these changes already.

Clusters and ArgoCD:

- **Onboarding never takes over a record it did not make.** Before, an onboard call replaced the login in an ArgoCD record with the same name and server. Now it answers `409` and names `:adopt`, and nothing is stored. To use runtime-manager on such a cluster, [adopt it](concepts/clusters.md#adopt-a-cluster-argocd-already-has). It also answers `409` when a project `addons-<cluster>` without the label exists.
- **One API server belongs to one live cluster.** Onboarding and a move of the address answer `409` when another cluster uses the server, also one of another ArgoCD instance.
- **Only ArgoCD cluster records that runtime-manager made are changed.** Before, a rotation, a login change, a move and an offboard deleted every ArgoCD record with the cluster's name, also one that someone else made. Now the other record stays, and the cluster's `last_error` says so.
- **Token Secrets have a new label.** It is `runtime-manager.io/token-cluster`, with the cluster name. A Secret named `<ServiceAccount>-token` that has no runtime-manager label is not used any more and is never deleted. See [the ServiceAccount on the cluster](concepts/clusters.md#the-serviceaccount-on-the-cluster).
- **A new `url` of an ArgoCD instance needs the token again.** Before, a `PATCH` of the `url` kept the stored token and sent it to the new address. Now it removes the token, and nothing runs on the clusters of the instance until `PUT /v1/argocd-instances/<i>/credentials`. That call answers `409` when the ArgoCD has no record of the clusters of the instance, also when you only replace a token. A cluster whose onboarding is not finished loses the proof of its record, so its next onboard call can answer `409` and name `:adopt`. The `namespace` cannot change while a cluster uses the instance. See [Move an ArgoCD to a new URL](setup/argocd.md#move-an-argocd-to-a-new-url).
- **A move whose answer from ArgoCD got lost does not stay silent.** It goes on when ArgoCD has the new record. When runtime-manager cannot see that, the new server stays reserved for the cluster, and its `last_error` says so and names the calls that end it.
- **A failed onboarding can be removed.** `DELETE /v1/clusters/<c>` now works on an onboarded cluster that is `ONBOARDING`. Before, it answered `409`. It needs no approval. When runtime-manager made no ArgoCD record, the answer is an Operation that is `SUCCEEDED` already. When the `url` of the ArgoCD instance changed before, its message says where to look for a record. See [Remove an onboarding](concepts/clusters.md#remove-an-onboarding-that-is-not-finished).
- **`mode=orphan` ends an offboard that hangs.** When an uninstall cannot end because the cluster is gone, a `DELETE` with `mode=orphan` now sends a delete without cascade also for Applications that ArgoCD is still deleting. Objects that the uninstall already deleted do not come back. See [Offboard a cluster that does not exist any more](concepts/clusters.md#offboard-a-cluster-that-does-not-exist-any-more).
- **A large offboard with `mode=uninstall` does not trip the delete breaker.** It sends its cascade deletes over some minutes. See [ArgoCD instances](concepts/clusters.md#argocd-instances).
- `GET /v1/clusters` has an `origin` filter, and a cluster has an `origin` field.

Addons and Operations:

- **An automatic install that fails is shown.** The cluster has it in `auto_install_errors`, and the audit log has an `auto-install-failed` row. When runtime-manager stops before the installs of a new cluster are done, the leader finishes them. See [Automatic installs](concepts/clusters.md#automatic-installs).
- **An addon can depend on an `IMPORTED` one.** Before, its install waited until it timed out. Now it runs at once.
- **An error about values does not have the value.** The answer of an install, an update or a preview names the field and what the schema wants, for example `at '/port': must be at least 1024`. Before, it also had the value.
- **The timeout of an Operation counts only the time in which runtime-manager works on it.** Before, it counted from the start, so every Operation that waited in an outage of ArgoCD failed right after it.
- **The counts of `GET /v1/summary` are different.** An instance in state `UNKNOWN` now counts as `unknown`. Before, it counted with its last health, so the Overview page could show `Healthy` while ArgoCD was down. The ArgoCD health `Unknown` counts there too. An instance whose uninstall ended does not count any more. The `health` of the instance itself does not change.

The service:

- **Slow connections are closed.** A client has 30 seconds to send a whole request, and a connection with no request is closed after 2 minutes. Long calls such as an onboarding are not cut.
- **A replica that stops lets running calls end.** Before, it waited 30 seconds and then ended calls that still worked, also one that had already changed ArgoCD. Now the reconciler stops first, and calls have up to 75 seconds.

## Releasing (for maintainers)

The release PR sets the version in these files:

- `charts/runtime-manager`: `version` and `appVersion` in `Chart.yaml`, and `image.tag` in `values.yaml`
- `api/openapi.yaml`: `info.version`
- the commands in `docs/setup/install.md` and `docs/tutorials/first-addon.md`

Then it runs `make generate`, `make readme` and `make helm.create.releases`. The last one adds chart `X.Y.Z` to `charts/releases`. After the merge to `main`, GitHub Pages serves it. Then a `vX.Y.Z` tag starts the release workflow. Its `image` job builds and signs the image. Its `acceptance` job installs the published chart with that image in kind. The workflow does not make the GitHub Release. Make it by hand after both jobs pass.

Once chart `X.Y.Z` is in the Helm index on GitHub Pages, it never changes. If a release run fails:

- A bug in the chart needs a new version, `X.Y.(Z+1)`, with its own release PR and tag.
- Only a cause outside the chart (the image build, the workflow, a test outside the chart) may reuse `X.Y.Z`. Then:
  1. Delete that image version from the GHCR package `runtime-manager`, if it was pushed.
  2. Fix the cause on `main`.
  3. Delete the git tag and create it again on the fixed commit:

     ```console
     git push origin :refs/tags/vX.Y.Z
     git tag -d vX.Y.Z
     git tag vX.Y.Z <fixed-commit>
     git push origin vX.Y.Z
     ```

Do not re-tag with the image still in GHCR: the signature of the first push would stay with the old digest.

The GHCR package `runtime-manager` is public. A new image version of it is public too.

`make tools-cosign` installs cosign into `bin/tools`. It downloads Go 1.27 to build cosign.
