# Upgrading

## Policy

- Versions follow SemVer. The chart version and the image tag move together: chart `X.Y.Z` runs image `vX.Y.Z`.
- Before 1.0, a minor version (`0.Y.0`) may change the config or the API. This page says so.
- A published chart version is never changed. A fix is a new version.
- Database migrations run at start, once, even with many replicas. They only move forward.
- **Back up PostgreSQL before every upgrade, and keep `RUNTIME_MANAGER_DB_KEY`.** After a migration, the backup is the only way back to the older version. See [Roll back](#roll-back).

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

When the new version has a migration, the first new pod runs it at start. The old pods then work on the new schema until they stop. A build from before 0.1.0 can be not Ready from that moment: see [its notes](#changes-of-milestone-m7-adopt-clusters).

## Roll back

When no migration ran since the older version, `helm rollback` is enough. The entry of each version names its migrations.

After a migration, `helm rollback` alone is not enough. The older version starts on the newer schema, but it was not made for it, and no migration goes back. You need the backup from before the upgrade:

1. Stop all replicas. For the chart: `kubectl scale deployment runtime-manager -n runtime-manager --replicas=0`. Wait until no pod is left.
2. Restore the backup into an empty database. A restore over the newer schema can leave its tables and migration rows there, and `/readyz` does not show that mistake.
3. Compare the restored data with what changed since the backup, before you start anything. The reconciler starts with the first pod and makes ArgoCD match the database. So an addon that was upgraded after the backup goes back to its older version, and one that was uninstalled comes back. Clusters and addons that were added after the backup are not in the database, but they can still be in ArgoCD.
4. Find the revision of the older version and start it. Without a revision, `helm rollback` takes the previous one, and after a second try of the upgrade that is the new version again.

   ```console
   helm history runtime-manager -n runtime-manager
   helm rollback runtime-manager <revision> -n runtime-manager
   ```

5. Check that the pods run the older image and are Ready.

## 0.1.0 (first release)

The first release. Nothing to upgrade from. Start with the [install guide](setup/install.md).

Known limits:

- Roles are global (`viewer`, `operator`, `admin`). There is no scope per team or per cluster.
- Traces are the only OpenTelemetry signal.

## Changes of milestone M7 (adopt clusters)

No version has this yet. Read it if you run a build from `main` before 0.1.0.

- **This upgrade has migrations `0006` to `0011`, so a rollback needs the backup.** An older build starts on the new schema, but its `/readyz` answers `503` and never gets better, so it gets no traffic. This has 2 results:
  - During the rollout, the old replicas are not Ready as soon as the first new pod has migrated. The API does not answer until that pod is Ready. If that pod fails, no replica serves the API. Then correct the cause, or [roll back](#roll-back) with the backup.
  - `helm rollback` without a restore gives pods that are never Ready.

  From this build on, a replica stays Ready on the schema of a later version. So the next upgrades do not have this gap.
- **Migration `0006_cluster_origin.sql`** runs at start. It adds `origin` to every cluster (`onboarded` for the ones you have) and a list of servers for onboardings that are not finished. It also replaces the function that writes the cluster events. It only moves forward.
- **Onboarding never takes over a record it did not make.** Before, an onboard call replaced the login in an ArgoCD record with the same name and server. Now it answers `409` and names `:adopt`, and nothing is stored. To use runtime-manager on such a cluster, [adopt it](concepts/clusters.md#adopt-a-cluster-argocd-already-has). A script that relied on the old behavior must change.
- **Only labelled objects are changed.** runtime-manager changes or deletes an AppProject or an Application only when it has the label `runtime-manager.io/managed-by=runtime-manager`. Onboarding answers `409` when a project `addons-<cluster>` without the label exists. Before, onboarding replaced the spec of such a project, and ArgoCD did not add the label. After the upgrade, the cluster of such a project shows a `last_error` that starts with `project:`, and nothing on it is changed. If the project is only for runtime-manager, add the label to it. See [What belongs to runtime-manager](concepts/clusters.md#what-belongs-to-runtime-manager).
- **One API server belongs to one live cluster.** Onboarding and a move of the address answer `409` when another cluster uses the server, also one of another ArgoCD instance. 2 clusters that share a server already go on working. They can have the same token Secret from before the upgrade, so a rotation or an offboard of one of them keeps that Secret and says so. Rotate the token of both before you move one of them to another address: each one then has a Secret with its own name. Without this, the 2 addresses are different after the move, and a rotation or an offboard deletes the Secret that the other cluster still uses. The same is true for 2 clusters that have 2 URLs of one API server: rotate both, one right after the other. ArgoCD cannot log in to the second one between the 2 rotations. See [the ServiceAccount on the cluster](concepts/clusters.md#the-serviceaccount-on-the-cluster).
- **Only ArgoCD cluster records that runtime-manager made are changed.** Before, a rotation, a login change, a move and an offboard deleted every ArgoCD record with the cluster's name, also one that someone else made. Now the other record stays, and the cluster's `last_error` starts with `cluster record:`. See [ArgoCD cluster records](concepts/clusters.md#argocd-cluster-records).
  - Migration `0007_record_servers.sql` runs at start. For each onboarded cluster that is `READY` or `OFFBOARDING`, it stores the current server as the one where runtime-manager made the record. It changes no other column and no adopted cluster. Migration `0008_record_servers_notify.sql` replaces the trigger that wakes the reconciler, so a change of this list does not wake it.
  - Let every endpoint change end before the upgrade. If an earlier move could not delete the old record, send `PATCH argocd-endpoint` with an empty `argocd_endpoint` before the upgrade. After it, runtime-manager does not know that it made the old record. It then keeps that record and reports it, and you delete it in ArgoCD.
- **Token Secrets have a new label.** It is `runtime-manager.io/token-cluster`, with the cluster name. A Secret named `<ServiceAccount>-token` that has no runtime-manager label is not used any more and is never deleted. See [the ServiceAccount on the cluster](concepts/clusters.md#the-serviceaccount-on-the-cluster).
- **A kubeconfig must hold its login inline.** One with `exec`, `auth-provider`, `tokenFile`, `client-certificate`, `client-key` or `certificate-authority` in its current context is refused with `422`. So is one with a user, a password, a query or a fragment in `server`. This is also true for a kubeconfig that a cluster reads from a ref or an access provider: the cluster goes on working, but its next rotation or move answers `422`, and an offboard keeps the ServiceAccount. Replace such kubeconfigs before that. See [what a kubeconfig may hold](concepts/access-providers.md#what-a-kubeconfig-may-hold).
- **More database connections.** The reconciler works on 10 clusters of one ArgoCD at the same time (`reconcile.cluster_concurrency`). So a replica now opens up to 29 connections, before it was about 13 on a machine with 4 CPUs. Check `max_connections` of your PostgreSQL. See [Database connections](setup/install.md#database-connections).
- **An approval rule with an unknown kind stops the start.** Before, such a rule matched nothing, and the change ran with no approval. Check the `kinds` of your rules against [the list](concepts/approval.md#the-kinds-of-change) before the upgrade.
- **An approval service must know a repeated request.** The same `operation_id` can come more than once, and the answer must have the same `ref` each time. This was already possible before, but the docs did not say it. Check your approval service. See [What your approval service must do](concepts/approval.md#what-your-approval-service-must-do). A private gate that uses `conformance.ApprovalGate` in its tests is now checked for it.
- **A database URL that is cut in the wrong place stops the start.** A special character in the password, such as `/`, `#` or `?`, must be percent-encoded in `DATABASE_URL`. The error does not show the URL any more, because it could show a part of the password. runtime-manager also refuses a URL that looks as if the password cut it. A URL that works today is refused only when its database name has an `@`, and only in 2 cases. Write the `@` as `%40` there:
  - After the `@` comes a name with a `.` or a `:`, and then a `/`, as in `postgres://rm:pw@db.example.com/x@team.a/y`.
  - The URL has a port but no user, because the user comes from `PGUSER`, as in `postgres://db.example.com:5432/db@x`.

  The [install commands](setup/install.md#2-create-the-secret) now encode the password. If a pod log of an older build shows `cannot parse` or `failed to connect` with a part of your password, change the password.
- **URLs are checked.** The `server` and `proxy_url` of a cluster and the `url` of an ArgoCD instance need a scheme and a host, and must not hold a user, a password, a query or a fragment. A new or changed one that breaks this is `422`. Clusters and instances that have one already go on working, also when you rotate, refresh or offboard. The next change of such an endpoint answers `422` until the same call also corrects the old value. This is also true for a stored `server` without a scheme, such as `10.0.0.10:6443`. An onboarding that is not finished needs a correct endpoint in its next call. Find these URLs with:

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
  3. Send `PATCH /v1/clusters/<c>/argocd-endpoint` with the new `proxy_url` or `server`. An empty `proxy_url` removes the proxy. For an ArgoCD instance, send `PATCH /v1/argocd-instances/<i>` with the new `url`. The endpoint of an adopted cluster cannot change: release it, correct its record in ArgoCD, and adopt it again.
  4. Change the password itself, at the proxy, the API server or ArgoCD. The old value stays readable in the audit log, which is never deleted, and in the params of old Operations. The entries of step 3 have it too. It can also be in the `inventory_note` of a cluster until the inventory is corrected, and in an old `last_error`.
- **A new `url` of an ArgoCD instance needs the token again.** Before, a `PATCH` of the `url` kept the stored token and sent it to the new address. Now it removes the token, and nothing runs on the clusters of the instance until `PUT /v1/argocd-instances/<i>/credentials`. That call answers `409` when the ArgoCD has no record of the clusters of the instance, also when you only replace a token. A cluster whose onboarding is not finished loses the proof of its record, so its next onboard call can answer `409` and name `:adopt`. The `namespace` cannot change while a cluster uses the instance. A script that changes the `url` must set the token after it. See [Move an ArgoCD to a new URL](setup/argocd.md#move-an-argocd-to-a-new-url).
- **A redirect in front of ArgoCD is an error.** Before, runtime-manager followed every redirect. After a `301` or a `302`, a create or a delete arrived as a read, and runtime-manager could take the answer for a success. Now it follows only a `307` or a `308` to the same host name. If your ArgoCD `url` answers with another redirect, every instance on its clusters becomes `UNKNOWN` after the upgrade. Check each `url` before the upgrade: `curl -s -o /dev/null -w '%{http_code} %{redirect_url}\n' <url>/api/version` must show `200`, or a `307` or a `308` to the same host name. If not, set the address that answers, and then the token. See [Redirects](setup/argocd.md#redirects).
- **A move whose answer from ArgoCD got lost does not stay silent.** It goes on when ArgoCD has the new record. When runtime-manager cannot see that, the new server stays reserved for the cluster, and its `last_error` says so and names the calls that end it. After the upgrade, this text can also show a server that an earlier move left. See [ArgoCD cluster records](concepts/clusters.md#argocd-cluster-records).
- **A failed onboarding can be removed.** `DELETE /v1/clusters/<c>` now works on an onboarded cluster that is `ONBOARDING`. Before, it answered `409`. It needs no approval. When runtime-manager made no ArgoCD record, the answer is an Operation that is `SUCCEEDED` already. When the `url` of the ArgoCD instance changed before, its message says where to look for a record. Migration `0010_unfinished.sql` adds 3 columns for this. See [Remove an onboarding](concepts/clusters.md#remove-an-onboarding-that-is-not-finished).
- **An automatic install that fails is shown.** The cluster has it in `auto_install_errors`, and the audit log has an `auto-install-failed` row. When runtime-manager stops before the installs of a new cluster are done, the leader finishes them. See [Automatic installs](concepts/clusters.md#automatic-installs). Migration `0011_auto_installs.sql` adds 2 columns and a trigger for this. Nothing is installed on the clusters that you have. An older build that onboards a cluster during the rollout works as before: its failed or lost installs are not shown and not finished.
- **An error about values does not have the value.** The answer of an install, an update or a preview names the field and what the schema wants, for example `at '/port': must be at least 1024`. Before, it also had the value. A script that reads this text must change.
- **The counts of `GET /v1/summary` are different.** An instance in state `UNKNOWN` now counts as `unknown`. Before, it counted with its last health, so the Overview page could show `Healthy` while ArgoCD was down. The ArgoCD health `Unknown` counts there too. An instance whose uninstall ended does not count any more. The `health` of the instance itself does not change. A script that reads these counts can see other numbers.
- **`mode=orphan` ends an offboard that hangs.** When an uninstall cannot end because the cluster is gone, a `DELETE` with `mode=orphan` now sends a delete without cascade also for Applications that ArgoCD is still deleting. Objects that the uninstall already deleted do not come back. See [Offboard a cluster that does not exist any more](concepts/clusters.md#offboard-a-cluster-that-does-not-exist-any-more).
- **Slow connections are closed.** A client has 30 seconds to send a whole request, and a connection with no request is closed after 2 minutes. Long calls such as an onboarding are not cut.
- **A replica that stops lets running calls end.** Before, it waited 30 seconds and then ended calls that still worked, also one that had already changed ArgoCD. Now the reconciler stops first, and calls have up to 75 seconds. The chart sets `terminationGracePeriodSeconds: 90`, so a rollout can take longer. If you do not use the chart, set at least 90 seconds in your own Deployment.
- **The timeout of an Operation counts only the time in which runtime-manager works on it.** Before, it counted from the start, so every Operation that waited in an outage of ArgoCD failed right after it. Migration `0009_operation_active_time.sql` adds 2 columns for this. Operations that run during the upgrade start at 0. An older build can still be the leader during the rollout. It does not use the columns, and it counts from the start as before.
- **A large offboard with `mode=uninstall` does not trip the delete breaker.** It sends its cascade deletes over some minutes. See [ArgoCD instances](concepts/clusters.md#argocd-instances).
- **An addon can depend on an `IMPORTED` one.** Before, its install waited until it timed out. Now it runs at once.
- **Event data has `origin`.** Every `cluster.` event now has `origin` in `data` (`onboarded` or `adopted`). A sink that reads `data` with a strict schema must allow the new field. Two new types are added: `cluster.adopted` and `cluster.released` (see [Events](concepts/events.md)).
- **Older builds can delete an ArgoCD record.** A build from before M7 does not know adopted clusters. When it runs the release of an adopted cluster, it deletes the ArgoCD record. During a rolling upgrade an old replica can be the leader for a while, also when it is not Ready. So:
  - Adopt nothing until every replica runs the new build.
  - Do not run an older build against a database that has adopted clusters.
  - Roll back only with the backup from before the upgrade. It has no adopted clusters. Their ArgoCD records and addons stay as they are, and you can adopt the clusters again after the next upgrade.
- **An older build does not keep the list of servers.** This is also true for a build of M7 from before migration `0007`. It deletes every ArgoCD record with the cluster's name. When an onboarding ends, it empties the list, and it does not update the list when it moves a cluster. Migration `0007` does not run a second time on the same database. So while old and new replicas run together, onboard and move nothing. If it happened, run this statement after all replicas run the new build. First check in ArgoCD that runtime-manager made the records at these servers:

  ```sql
  UPDATE clusters SET record_servers = ARRAY[rtrim(argocd_endpoint->>'server', '/')]
  WHERE origin = 'onboarded' AND state IN ('READY', 'OFFBOARDING')
    AND rtrim(argocd_endpoint->>'server', '/') <> ''
    AND NOT rtrim(argocd_endpoint->>'server', '/') = ANY (record_servers);
  ```

  Without it, runtime-manager takes the record of such a cluster for one of someone else. A rotation, a login change and a move that keeps the server answer `409`, and an offboard keeps the record and says so. Nothing is deleted by mistake. When the list of a `READY` cluster has another server in place of the current one, the cluster's `last_error` starts with `cluster record: the list of servers`, and no other cluster can use that other server. The text goes away in the next pass after the statement. If ArgoCD still has a record of the cluster at the other server, `last_error` then names it as a record that runtime-manager cannot prove it made. Delete it in ArgoCD by its server when nobody else uses it.
- A cluster that was stuck in `ONBOARDING` before the upgrade is not in the unmanaged list. Send its onboard call once more. The call finishes the onboarding, or it finds that the record in ArgoCD is not from runtime-manager, and then the list shows that record.
- `GET /v1/clusters` has an `origin` filter, and a cluster has an `origin` field.

## Releasing (for maintainers)

The release PR adds chart `X.Y.Z` to `charts/releases` on `main`, and GitHub Pages serves it. Then a `vX.Y.Z` tag starts the release workflow. Its `image` job builds and signs the image. Its `acceptance` job installs the published chart with that image in kind. The workflow does not make the GitHub Release. Make it by hand after both jobs pass.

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

A new GHCR package is private. The owner must make it public once, in the package settings, before anyone can pull it.

`make tools-cosign` installs cosign into `bin/tools`. It downloads Go 1.27 to build cosign.
