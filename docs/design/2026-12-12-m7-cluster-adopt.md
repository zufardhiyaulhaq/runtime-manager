# M7: adopt clusters that ArgoCD already has

## 1. Problem

A team that already runs ArgoCD has its clusters registered there. Onboarding refuses a cluster whose name or server is already in ArgoCD (`409`, `clusterlogin.ErrNameTaken` / `ErrServerTaken`). It will not take over a record it did not create, and that is correct. So today the team cannot use runtime-manager on any cluster it already has. Removing and recreating 200 records is not an option, because every Application on those clusters would lose its destination.

## 2. Goal and non-goals

**Goal:** runtime-manager manages addons on a cluster whose ArgoCD cluster record already exists. It does not change that record, and it does not touch the Applications that already run there.

**Non-goals:**
- Taking over existing Applications as a side effect of cluster adoption. Each one is taken over with the existing instance adopt flow (`docs/concepts/import-and-adopt.md`), one by one, when the team chooses to.
- Avoiding two owners of one chart (for example an ApplicationSet and runtime-manager). That is part of the team's own migration.
- Turning an adopted cluster into an onboarded one (replacing its login). This may come later.
- A batch endpoint. Bulk adoption is a loop over the list call and the adopt call.

## 3. Two origins

Every cluster has an `origin`: `onboarded` (runtime-manager created its ArgoCD record) or `adopted` (the record was already there). The origin is fixed from ONBOARDING until OFFBOARDED, with one exception: adopt may take a cluster whose onboarding failed and made no ArgoCD record. After OFFBOARDED the name is free, and a new onboard or adopt sets it again.

| | onboarded | adopted |
|---|---|---|
| ArgoCD cluster record | created by runtime-manager | already exists; runtime-manager never writes, changes or deletes it |
| Login (token, client cert, exec or cloud config) | made by the auth strategy | owned by whoever made the record; runtime-manager never reads or changes it |
| `:rotate-token`, `PUT .../argocd-auth`, `PATCH .../argocd-endpoint` | allowed | `409` |
| Hourly credential refresh | yes | skipped |
| Cluster labels | from the onboard request | copied once from the record, plus the adopt request's labels on top |
| Kubernetes version read from the record | yes | yes |
| AppProject `addons-<cluster>` | created | created |
| `install_selector` auto-install | yes | no |
| Who may do it | admin, no approval gate | admin, no approval gate |
| Install, upgrade, remove, adopt addon instances | yes | yes |
| `DELETE /v1/clusters/{c}` | **offboard**: deletes instances (mode), the project, the record, and the ServiceAccount it made | **release**: deletes instances (mode) and the project, if the project has runtime-manager's label; the record and its login stay. Also possible in ONBOARDING |
| Event when it becomes READY / OFFBOARDED | `cluster.onboarded` / `cluster.offboarded` | `cluster.adopted` / `cluster.released` |

runtime-manager writes nothing to an adopted record, not even a marker label. The fact that a cluster is adopted lives in runtime-manager's own database. This keeps the change to the team's ArgoCD to one AppProject per cluster.

## 4. API

**List the records runtime-manager does not manage yet:**
```
GET /v1/argocd-instances/{i}/unmanaged-clusters        (read)
→ {items: [{name, server, server_version, connection_state, adoptable, reason}], next_cursor}
```
A record is unmanaged when no runtime-manager cluster of this ArgoCD instance in state ONBOARDING, READY or OFFBOARDING has its name. An onboarding that failed and made no record does not count, here and in the checks below. A cluster that was released (OFFBOARDED) is unmanaged again. `adoptable` is false, with a `reason`, when:
- the name fails runtime-manager's cluster name rules;
- ArgoCD has more than one record with that name;
- a runtime-manager cluster of another ArgoCD instance uses the name (cluster names are unique in runtime-manager);
- the record's server is used by another runtime-manager cluster. The address `https://kubernetes.default.svc` means a different cluster in each ArgoCD instance, so it is compared only inside one instance.

ArgoCD's own `in-cluster` record (`https://kubernetes.default.svc`) is listed and can be adopted like any other record. This is how the cluster that runs ArgoCD gets addons.

**Adopt one record:**
```
POST /v1/clusters/{c}:adopt?dry_run=true|false         (admin)
{argocd_instance, env, provider, labels}
```
`{c}` is the record's name, with no rename or mapping. The server comes from the record. `env`, `provider` and `labels` are optional. The flow:
1. The ArgoCD instance must be active.
2. Find exactly one record named `{c}` in that instance. None is `404`. More than one is `409`.
3. Build the cluster labels: start from the record's own labels, then add the request's labels on top (the request wins on a clash). `env` defaults to the record label `env`, and `provider` to the record label `provider`. Then validate the name, env and labels with the same rules as onboard. The labels are copied once, at adopt. runtime-manager does not keep them in step with the record later.
4. With `dry_run=true`, stop after these checks (and the project check of step 6) and return what would happen: the record, the resulting cluster (name, env, provider, labels), the project name, whether the project exists, and any Applications already in that project.
5. Write the cluster row with `origin=adopted`, `auth_strategy=external`, empty `auth_config` and `access_config`, state ONBOARDING.
6. Upsert the AppProject `addons-<c>`. If a project with that name exists and does not have runtime-manager's managed-by label, someone else made it: adopt returns `409` before step 5 and changes nothing. The check runs again right before the upsert. When it fails there, the cluster stays ONBOARDING and the same call finishes it later.
7. Set state READY. The trigger emits `cluster.adopted`.

The call is idempotent. On a READY adopted cluster, a call whose given fields (instance, `env`, `provider`, each label) all match the stored cluster returns that cluster, without reading the record again. Any other value returns `409`, as with onboard. A call that failed half-way leaves ONBOARDING, and the same call again finishes it. When that cannot work any more, for example because the record is gone, `DELETE /v1/clusters/{c}` releases the cluster (section 6). `POST /v1/clusters` (onboard) for a name that is adopted returns `409`, and so does adopt for a name that is onboarded, in every state but OFFBOARDED.

Adopt has one way into an onboarding that is not finished. When the cluster is ONBOARDING and runtime-manager made no ArgoCD record for it (`record_servers` is empty, section 5), adopt takes the cluster, from any ArgoCD instance, and the origin becomes `adopted`. This is the way out when an onboard fails and the owner then registers the cluster in ArgoCD. When runtime-manager may have made a record, adopt returns `409` and says to send the onboard call again, or to remove the onboarding with `DELETE`.

Onboard also returns `409`, and names `:adopt`, when ArgoCD has a record with the same name and the same server that no earlier attempt of this onboard made. The check runs before the cluster row is written, so a refused call leaves nothing behind. Before M7 it replaced the login in that record. The check runs again right before the push, for a record made in between.

Onboard knows its own records from `record_servers`:
- The server is added right before ArgoCD is asked to create the record. A lost answer or a crash then does not lose the record.
- A server that this call added is removed when ArgoCD itself refused to create a new record there, or when a new list shows no record of this name there. After any other failure it stays. A refused create also removes a server that was in the list before, but not when ArgoCD refused because of the token (`401`, `403`): our record there was gone, so a record that is there now belongs to someone else. A refused change of our own record removes nothing.
- A retry may use the same server or another one. It replaces the record at its own server and deletes the other records in the list.
- The list does not say in which ArgoCD the records are. So a change of the `url` of the ArgoCD instance empties it for each onboarding that is not finished, also one that is being offboarded, and an onboarding that runs at that time cannot write it again. After a plain rename, the next onboard call answers `409` and names `:adopt`.
- A refused check also removes the servers where ArgoCD has no record of ours any more, so its advice to adopt is correct.

`GET /v1/clusters` and `GET /v1/clusters/{c}` return `origin`. A list filter `?origin=` is added.

## 5. Store

Migration `0006_cluster_origin.sql`:
- `clusters.origin text NOT NULL DEFAULT 'onboarded' CHECK (origin IN ('onboarded','adopted'))`
- `clusters.record_servers text[] NOT NULL DEFAULT '{}'`: the servers at which runtime-manager made, or may have made, an ArgoCD record for the cluster. It stays filled after READY, so a rotation, a login change, a move, the refresh and an offboard also touch only records at these servers. It is always empty for an adopted cluster, and a new life of an OFFBOARDED cluster starts with an empty list. It is the only proof that a record belongs to runtime-manager; `argocd_endpoint` only shows the last attempt. It is internal: not in the API, the events or the audit log. The migration fills it with the server of each cluster that is ONBOARDING at that time. Migration `0007_record_servers.sql` does the same for each onboarded cluster that is READY or OFFBOARDING.
- `cluster_event()` is replaced: the type depends on `origin`, and the data gains `origin`.

## 6. Reconciler and offboard

- `refresh` skips clusters with `origin=adopted`.
- One check on the origin guards the login and the record. `:rotate-token`, `PUT .../argocd-auth` and `PATCH .../argocd-endpoint` make it first, so a refused call leaves no Operation and no approval request. An approved or running endpoint change makes it again before it starts and ends FAILED. The code that builds a login and the code that writes or deletes a record make it once more.
- `cluster()`, instance reconcile and the orphan scan are the same for both origins. They work only through the AppProject and Applications. When the AppProject has no managed-by label they change nothing on that cluster, and they never change or delete an Application without the label.
- `offboard` for `origin=adopted` is a release. It skips `deleteRecords` and `cleanup`, and it does not read the cluster records, so it works when the owner deleted, renamed or copied the record. The steps for the instances are the same, including the stray-Application check and `?mode=orphan|uninstall`.
- A release and an offboard delete the AppProject only when the project has runtime-manager's managed-by label. A project without it belongs to someone else. It stays, with every Application in it that does not have the label, and the stray check does not count those Applications. In a project with the label, an Application without it is a stray, also when it has the name of an instance. Then `?mode=uninstall` also keeps the addons that the instance depends on.
- With `?mode=uninstall`, the Application of an IMPORTED instance is deleted without cascade. Another tool still owns its objects.
- A release also works in state ONBOARDING, for an adopt that cannot be finished. It moves the cluster to OFFBOARDING and takes the same steps. The approval gate is for READY clusters only, so it does not apply here. `cluster.released` can then come without a `cluster.adopted` before it. `DELETE` on an ONBOARDING cluster with `origin=onboarded` removes the onboarding, also without approval. See section 9 of the main design.
- The Operation kind is `offboard` for both origins. For an adopted cluster the messages, the errors, the approval text and the audit actions (`release-requested`, `release-start`, `release`) say release. The last message says that the ArgoCD record and its login were left as they were.

## 7. UI

- The cluster list and detail pages show an `adopted` badge.
- On an adopted cluster, the detail page hides Rotate token and the endpoint and auth actions, and names the delete action **Release**.
- A new page, **Adopt clusters**, lists the unmanaged records of an ArgoCD instance. Each adoptable row has an Adopt form (env, provider, labels) with a dry-run preview first.

## 8. Risks

| Risk | Answer |
|---|---|
| Release deletes something the team owns | It never deletes the record. The AppProject `addons-<c>` is runtime-manager's. Instance Applications are deleted only by the chosen mode, and an IMPORTED one never with cascade. |
| An Application the team made in `addons-<c>` | The dry run lists it. The orphan scan reports it. Release refuses while it is there (the existing stray check). The exception is section 6: when the project has no runtime-manager label, the project is the team's, and release leaves it and every Application in it that has no label, and does not count them. |
| The team edits or deletes the record later | ArgoCD stops reaching the cluster, and instances show it, as with any cluster. runtime-manager does not repair a record it does not own. |
| Two runtime-manager clusters on one server | Adopt refuses a record whose server another cluster uses. Onboard and an endpoint move follow the same rule. |
