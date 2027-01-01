# Clusters

runtime-manager registers a Kubernetes cluster in ArgoCD, keeps that registration working, and removes it again. One service can use many ArgoCD instances.

## Onboard

`POST /v1/clusters` onboards a cluster in one call. The call is safe to repeat.

```json
{
  "name": "prod-eu-1",
  "argocd_instance": "main",
  "inventory": "cmdb",
  "auth": {"strategy": "serviceaccount-token"}
}
```

- **From an [inventory](inventories.md),** as above: it gives the labels, the ArgoCD endpoint and, when it has one, the kubeconfig for the first login.
- **By hand:** the request gives `labels` and `argocd_endpoint` (`server`, CA, server name, proxy URL, client certificate).

`server` is an `http` or `https` URL and may have a path. `proxy_url` is an `http`, `https` or `socks5` URL. Both need a host, and a user, a password, a query or a fragment in them is `422`: runtime-manager stores the endpoint, and every viewer can read it. So use a proxy that needs no password from ArgoCD, for example one that allows ArgoCD by its network address.

The `serviceaccount-token` login needs an admin kubeconfig of the cluster. So do a token rotation, a move of the address and the cleanup of an offboard. runtime-manager uses the first of these that is there:

1. The kubeconfig in the request: `access.kubeconfig`, as base64.
2. The `access.kubeconfig_ref` that the cluster stores, for example `k8s-secret://runtime-manager-kubeconfigs/prod-eu-1-kubeconfig/kubeconfig`. These Secrets live in a namespace of their own, not in the release namespace. See [Your first addon](../tutorials/first-addon.md#before-you-start).
3. The inventory of the cluster.

When one is there but fails, the call stops with its error and does not try the next one. A kubeconfig must hold its login inline: see [what a kubeconfig may hold](#what-a-kubeconfig-may-hold).

runtime-manager then sets up how ArgoCD logs in to the cluster, writes the ArgoCD cluster record, creates the AppProject `addons-<cluster>`, and installs the addons whose `install_selector` matches the cluster's labels. See [automatic installs](#automatic-installs).

Onboarding never takes over an ArgoCD record it did not make. ArgoCD may already have a record with the cluster's name. If no earlier try of this onboarding made that record, the call answers `409` and names `:adopt`. When a record has the same server and another name, the call answers `409` and names that other record. Nothing is stored. To use runtime-manager on a cluster that has a record, [adopt it](#adopt-a-cluster-argocd-already-has) by the name of its record.

The same holds for the AppProject. When ArgoCD already has a project `addons-<cluster>` that runtime-manager did not make, the call answers `409` and nothing is stored. Rename or delete the project, then send the call again. If runtime-manager made the project and someone removed the label, add the label again instead. runtime-manager checks the project a second time before it writes it. When someone made the project during the call, the answer is also `409`. The cluster then stays `ONBOARDING`, and the same call finishes it after the project is gone.

An onboarding that cannot be finished, for example with the wrong name or the wrong ArgoCD instance, can be [removed](#remove-an-onboarding-that-is-not-finished).

**One API server belongs to one live cluster.** Onboard, adopt and a move of the address answer `409` when another cluster uses the server: `server https://10.0.0.11:6443 is already used by cluster prod-eu-1 of ArgoCD instance main`. This also holds for clusters of 2 ArgoCD instances, because both would use the same ServiceAccount on the cluster. To move a cluster to another ArgoCD instance, [offboard](#offboard) it with `mode=orphan` first, then onboard it there. An `OFFBOARDED` cluster does not hold its server, and neither does a failed onboarding that made no ArgoCD record. If the cluster that the `409` names is `ONBOARDING`, its onboarding runs now, or it failed after it may have made a record. Wait for the call that runs, or [remove that onboarding](#remove-an-onboarding-that-is-not-finished). A `READY` cluster can also hold a server that is not its current one, after a move that was cut. The `409` says so and names the call that [frees the server](#argocd-cluster-records). Every ArgoCD uses `https://kubernetes.default.svc` for the cluster it runs in, so this address is compared only within one ArgoCD instance.

runtime-manager compares the address, not the cluster behind it. So 2 separate runtime-manager installs, or 2 URLs of one API server, can still register a cluster twice. [Rotate and offboard](#the-serviceaccount-on-the-cluster) are safe then when the 2 cluster names are different and each cluster logs in with a token Secret that has its own name in the label `runtime-manager.io/token-cluster`. A cluster from an older build gets such a Secret with its first rotation.

### What a kubeconfig may hold

A kubeconfig can name files to read and commands to run. In runtime-manager these would be the files of its own pod, so it accepts only data that is inside the kubeconfig. This is true for every source: the request, `kubeconfig_ref` and an inventory.

Only the cluster and the user of the `current-context` are checked:

| Refused | Use instead |
|---|---|
| `exec`, `auth-provider` | A user with a `token` or a client certificate |
| `tokenFile` | `token` |
| `client-certificate`, `client-key` | `client-certificate-data`, `client-key-data` |
| `certificate-authority` | `certificate-authority-data` |

`username` with `password` is accepted too. The `server` must start with `https://`: with `http://`, the login is not sent and the cluster refuses the calls. It must not hold a user, a password, a query or a fragment, and a redirect from it is not followed. A refused kubeconfig answers `422` with the name of the field, and nothing is sent to the cluster. An offboard does not stop: it keeps the ServiceAccount on the cluster, and its last message says why.

This command puts the content of the certificate files into the kubeconfig:

```console
kubectl config view --raw --flatten --minify > c1-admin.kubeconfig
```

A kubeconfig from a cloud tool often has `exec`, and the command does not change that. Make a ServiceAccount with the [permissions it needs](../setup/argocd.md#permissions-on-the-target-cluster) and a kubeconfig with its token.

### Automatic installs

When an onboarded cluster becomes `READY`, the same call installs each addon whose [`install_selector`](addon-catalog.md#addons) matches the labels of the cluster. The answer has the result of each one in `auto_installs`. An install that fails does not fail the onboarding.

- **An install failed.** For example, the Kubernetes version of the cluster is not known yet, or an addon in `depends_on` has no instance. The cluster then has the addon and the reason in `auto_install_errors`, and the page of the cluster shows them. The audit log has one `auto-install-failed` row for each addon, and the log of runtime-manager has one line. No event is sent. Nothing tries this addon again: solve the problem, then install it by hand. The entry goes away when the addon has an instance, also under another name.
- **The installs were cut short.** For example, runtime-manager stopped right after the cluster became `READY`, or the database did not answer. Send the same onboard call again, and it finishes them. Without that call, the leader does it some minutes later. Its Operations have the actor `system:auto-install`. An addon that has an instance is left out, so nothing is installed twice. An addon that still cannot be installed 1 hour after the cluster became `READY` counts as failed.
- **The cluster had the addon before an offboard.** When you onboard a cluster name again, an addon that it had before, also under another instance name, is not installed again by itself, and no error is shown. After an offboard with `mode=orphan`, the objects of the addon and their values are still on the cluster, and an install with the default values would overwrite them. The old instance is still in the list of instances, with the state `DISABLED` and its values. To install the addon again, send `PUT /v1/clusters/<c>/instances/<i>` with the `ETag` of that instance in `If-Match`, and with the values that you want. You can also use the install page.

While the automatic installs run, the call or the leader holds the lock of the cluster. An offboard, a token rotation, a move of the address and a login change answer `409` in that time. Normally it is less than a second. When the cluster does not answer, it can be about 3 minutes. Then send the call again.

An offboard ends the installs that still wait. An adopted cluster has no automatic installs.

## What belongs to runtime-manager

Other teams can use the same ArgoCD. So runtime-manager puts the label `runtime-manager.io/managed-by=runtime-manager` on every AppProject and Application it makes. It never changes or deletes one without this label.

| Without the label | What happens |
|---|---|
| The project `addons-<cluster>` of a `READY` cluster | Nothing in the project is changed. The cluster's `last_error` starts with `project:` and says why. Running Operations of its addons show the same reason and time out. Until this is fixed, the `state` and `health` of the instances are from the last check and can be old. Other clusters go on. |
| An Application `<cluster>-<instance>` in that project | It is not updated and not deleted. The instance's `last_error` and the Operation say why. After an uninstall timed out, only the Operation still says why. The other instances go on. `GET /v1/orphans` lists the Application. |

If the object is not yours, rename or delete it. If runtime-manager made it and someone removed the label, add the label again. The work then goes on by itself. Send a failed change again.

### ArgoCD cluster records

ArgoCD keeps one cluster record per server address, so 2 records can have the same name. A record has no runtime-manager label. Instead, runtime-manager stores the servers at which it made a record for each onboarded cluster. It saves a server before it asks ArgoCD to make the record there, so it still knows its record after a crash or a lost answer. It replaces or deletes a record only when the record has the cluster's name and its server is in that list.

| Someone else has a record with the cluster's name | What happens |
|---|---|
| At any server, when you onboard the cluster | `409`. See [adopt](#adopt-a-cluster-argocd-already-has). |
| At the server you move the cluster to | `409`, and nothing changes. Delete that record in ArgoCD, or use another address. |
| At any other server, when you rotate the token, change the login or move the address | The call works. The other record stays. The cluster's `last_error` starts with `cluster record:` and says where it is. |
| When you offboard the cluster | The other record stays. The last message of the Operation says where it is. |

ArgoCD can refuse Applications that use a name with 2 records. Delete or rename the other record in ArgoCD, or ask its owner to do it. runtime-manager looks for such records every hour (`reconcile.credential_refresh`) and at each change of the login or the address. The message goes away when the other record is gone. Any other error of the cluster is shown first, and the message comes back after that error is fixed. The list of [unmanaged records](#find-the-records) does not show such a record, because its name is in use.

**A move can fail with no clear answer.** The answer of ArgoCD to the new record can get lost, for example when a proxy has a timeout. runtime-manager then looks in the list of ArgoCD:

| What the list shows | What happens |
|---|---|
| The new record | The move goes on. |
| No new record | The call answers `502`, the cluster keeps its address, and runtime-manager makes no claim on the new one. If ArgoCD saves the record later, it counts as the record of someone else. runtime-manager does not delete it, and `last_error` says where it is. If nobody else uses it, delete it in ArgoCD by its server. |
| Nothing, because the list fails too | The call answers `502`, the cluster keeps its address, and the new server stays reserved for this cluster. The same happens when runtime-manager stops during a move. The Operation then ends `FAILED`. |

While a server is reserved, no other cluster can use it. An onboarding there answers `409`. It says that this is not the current server of the cluster, and it names the call that frees the server: `PATCH /v1/clusters/<c>/argocd-endpoint` with an empty `argocd_endpoint`. The `last_error` of that cluster says more, when no other error is shown there. It starts with `cluster record:` and says one of these:

- ArgoCD has a second record of the cluster at the reserved server. ArgoCD can refuse Applications of the cluster until only one record is left.
- ArgoCD shows no record there.

In both cases, one of these calls deletes the record that is not used and frees its server:

- `PATCH argocd-endpoint` with an empty `argocd_endpoint`. The cluster stays at its old address. With an approval rule, this works only after the approval.
- Rotate the token, or send the login again with `PUT argocd-auth` when the login has no rotation. The cluster stays at its old address.
- The same `PATCH argocd-endpoint` as before, when the cluster must move. The cluster then uses the new address, and its old server is free.

When the text starts with `cluster record: the list of servers`, no move was cut. An older build moved the cluster and did not store its new server. The calls above then answer `409`, and the `409` of the onboarding names the repair. Use [the repair of the list of servers](../upgrading.md#repair-the-list-of-servers).

runtime-manager looks in every pass (`reconcile.interval`) while a server is reserved. So the message comes after about one interval, and not after `reconcile.credential_refresh`.

## How ArgoCD logs in

| Strategy | What ArgoCD uses |
|---|---|
| `serviceaccount-token` | A ServiceAccount and token that runtime-manager creates on the cluster. It needs an [admin kubeconfig](#onboard) for that. |
| `provided-token` | A token you give, as a credential ref. |
| `client-cert` | A client certificate and key. |
| `exec` | An exec plugin, for example a cloud login command. |

Secrets are sent as refs (`k8s-secret://...`) or as `material`, which is used in memory and never stored. The same is true for a kubeconfig in `access.kubeconfig`. In the UI you can paste all of them: see [what you paste](ui.md#what-you-paste).

### The ServiceAccount on the cluster

`serviceaccount-token` makes a ServiceAccount (`kube-system/argocd-manager`, unless `auth.config` gives other values), a ClusterRoleBinding and a token Secret on the cluster. Other tools use the same names. `argocd cluster add` also makes an `argocd-manager`. When the ServiceAccount is there already, runtime-manager uses it, but always with a token Secret of its own.

A token Secret of runtime-manager has the name `<ServiceAccount>-token-<8 characters>` and these labels:

| Label | Value |
|---|---|
| `app.kubernetes.io/managed-by` | `runtime-manager` |
| `runtime-manager.io/token-for` | the ServiceAccount |
| `runtime-manager.io/token-cluster` | the name of the cluster in runtime-manager |

A login uses only a Secret with these labels and this cluster's name. A rotation and an offboard delete only such Secrets. A Secret with the name of another cluster is never used and never deleted, also when that cluster is `OFFBOARDED`: another runtime-manager may use it. A Secret without the first 2 labels belongs to another tool. It is never used and never deleted.

A Secret from an older build has the first 2 labels and no `token-cluster`. A login can use it. A rotation and an offboard delete it only when no other live cluster uses the same API server address.

**When 2 live clusters use the same API server address.** Only a database from an older build can have this. The other cluster may log in with the Secret that has no `token-cluster`:

- A rotation deletes the cluster's old token Secrets that have its name, and keeps the ones without a name. The cluster's `last_error` then has a note: `note: token rotated; the old token Secret <namespace>/<name> was kept, because ...`. A note is not an error, and a real error replaces it.
- An offboard deletes the token Secrets that have the cluster's name. It keeps the ones without a name, the ServiceAccount and the ClusterRoleBinding. The last message of the Operation names them and the other cluster.
- A rotation or the offboard of the last cluster with this address deletes the Secret without a name too.

**What can stay on the cluster.** An offboard deletes the ServiceAccount and the ClusterRoleBinding only when runtime-manager made them and no other token Secret uses the ServiceAccount. If not, both stay. The last message of the Operation says why, for example `kept ServiceAccount kube-system/argocd-manager: another login uses it`, with the name of the Secret. The usual reasons:

- Another tool or another cluster logs in with that Secret. Leave it.
- The Secret has the name of a cluster that is gone: its onboarding failed, or its offboard had no kubeconfig.
- The cluster runs Kubernetes before 1.24. It makes a token Secret for every ServiceAccount by itself, so the ServiceAccount always stays.
- The kubeconfig user may not list Secrets, or there was no kubeconfig. See [the permissions on the target cluster](../setup/argocd.md#permissions-on-the-target-cluster).

**Delete it by hand.** First look who uses the ServiceAccount. These commands use the default names:

```console
kubectl get secrets -n kube-system --field-selector type=kubernetes.io/service-account-token \
  -o custom-columns='NAME:.metadata.name,SERVICEACCOUNT:.metadata.annotations.kubernetes\.io/service-account\.name,CLUSTER:.metadata.labels.runtime-manager\.io/token-cluster'
```

`CLUSTER` is the cluster name in runtime-manager. Delete a Secret only when no ArgoCD logs in with it. Check every runtime-manager and every ArgoCD that has this cluster. When no Secret of the ServiceAccount is in use, delete all of it. The Secrets of the ServiceAccount go with it:

```console
kubectl delete clusterrolebinding argocd-manager
kubectl delete serviceaccount argocd-manager -n kube-system
```

### Auth config is stored

The `auth.config` of a cluster (onboarding and `PUT argocd-auth`) is stored in the database. Never put a secret in it. Send a token or key as `material` (used in memory only, never stored), or put it in a credential store and send its ref (`token_ref`, `client_cert_ref`, `ca_ref`). Each strategy accepts only its own fields: an unknown field, or a config that is not a JSON object, is refused with 422 before anything is stored.

The `exec` strategy stores `exec_provider_config` as it is, `env` included. So `env` must not hold secrets either: let the command read them from where it runs.

## Day 2

| Action | Call |
|---|---|
| Rotate the ServiceAccount token | `POST /v1/clusters/<c>:rotate-token` |
| Move the API server address, or change its certificate | `PATCH /v1/clusters/<c>/argocd-endpoint`. ArgoCD tests the new address before anything changes. An address that another cluster uses is `409`, and so is one where ArgoCD has a record of someone else. When anything changes, the URLs of the whole new endpoint are checked as in an onboarding (`422`). |
| Renew a CA or client certificate | Nothing: when they are credential refs, runtime-manager reads them again every hour and pushes a new value. |
| Change the login | `PUT /v1/clusters/<c>/argocd-auth` |
| See what runs | `GET /v1/clusters/<c>/instances`, `.../capabilities`, `.../namespaces` |

The Kubernetes version of each cluster is read from ArgoCD, and addon versions that do not support it are refused.

Rotating the token, moving the address and changing the login answer `409` on an adopted cluster, because the record and its login belong to someone else. The hourly refresh skips such a cluster.

## Adopt a cluster ArgoCD already has

A team that runs ArgoCD has its clusters in it already. runtime-manager does not onboard such a cluster, because it would have to replace the login in the record. It **adopts** the cluster instead: it uses the record as it is, and manages addons on it.

Every cluster has an `origin`. It shows in `GET /v1/clusters` and `GET /v1/clusters/<c>`, and `GET /v1/clusters?origin=adopted` filters by it.

| | `onboarded` | `adopted` |
|---|---|---|
| ArgoCD cluster record | runtime-manager creates it | was there already. runtime-manager never writes, changes or deletes it. |
| Login | made by the auth strategy | belongs to the owner of the record. runtime-manager never reads or changes it. |
| Rotate token, change login or endpoint | allowed | `409` |
| Hourly credential refresh | yes | no |
| Labels | from the onboard request or inventory | copied once from the record, with the request's labels on top |
| AppProject `addons-<cluster>` | created | created |
| Addons by `install_selector` | installed at onboarding | not installed |
| `DELETE /v1/clusters/<c>` | offboard | release |
| Events | `cluster.onboarded`, `cluster.offboarded` | `cluster.adopted`, `cluster.released` |

runtime-manager writes one thing in ArgoCD: the AppProject `addons-<cluster>`. Then it writes its own Applications there, one for each addon instance. It does not write a label or a note in the record. That a cluster is adopted is stored in runtime-manager's own database.

### Find the records

```console
curl -H "Authorization: Bearer $TOKEN" $RM/v1/argocd-instances/main/unmanaged-clusters
```

```json
{"items": [
  {"name": "prod-eu-1", "server": "https://10.0.0.11:6443", "server_version": "v1.31.2", "connection_state": "Successful", "adoptable": true},
  {"name": "Old_Cluster", "server": "https://10.0.0.12:6443", "adoptable": false, "reason": "the name \"Old_Cluster\" is not a DNS label (a-z, 0-9, -; at most 63 characters)"}
]}
```

A record is listed when no live runtime-manager cluster of this ArgoCD instance has its name. A cluster that was released is listed again. The list never shows the login or the labels of a record. It is one call to ArgoCD each time.

A record is **not adoptable** (`adoptable` is `false`, and `reason` says why) when:

- its name is not a DNS label (cluster names are, as for onboarding);
- ArgoCD has more than one record with this name;
- a cluster of another ArgoCD instance in runtime-manager has this name, because cluster names are unique in one runtime-manager;
- its server is not an `http` or `https` URL, or has a user, a password, a query or a fragment;
- another runtime-manager cluster already uses its server.

The list shows a server without its user, password, query and fragment. Correct such a record in ArgoCD, then adopt it.

### Adopt one record

`POST /v1/clusters/<c>:adopt` needs the admin role and has no approval gate. `<c>` is the name of the record. The cluster gets the same name, and its server comes from the record.

```console
curl -X POST "$RM/v1/clusters/prod-eu-1:adopt" -H "Authorization: Bearer $TOKEN" \
  -H 'Content-Type: application/json' -d '{"argocd_instance": "main", "labels": {"env": "prod", "team": "payments"}}'
```

Only `argocd_instance` is required. The labels come from the record and are copied **once**. runtime-manager does not follow later changes of the record.

- The cluster labels are the labels of the record, with the labels of the request on top. The request wins when a key is in both.
- The name and the labels follow the same rules as in onboarding.

The call answers `201` with the cluster when it made the cluster `READY`. It installs no addon, also not by `install_selector`. Install them after, one by one. The Kubernetes version is read from the record.

The audit log has the rows `adopt-start` (the cluster row is written) and `adopt` (the cluster is `READY`).

The call is safe to repeat. On a `READY` adopted cluster, a call with the same values answers `200` with the cluster and does not call ArgoCD. A call with other values answers `409`: adopt does not change an adopted cluster.

**Dry run.** `POST /v1/clusters/<c>:adopt?dry_run=true` makes every check and writes nothing. It answers `200` with the plan. On a `READY` adopted cluster with the same values, the answer is the cluster and not a plan. The plan holds: the record, the `labels` the cluster would get, the `project` name, `project_exists`, and `apps_in_project`, which are the Applications that are in the project now. Adopt does not change those Applications.

**What stops an adopt:**

| Status | When |
|---|---|
| `404` | The ArgoCD instance has no record with this name. |
| `409` | More than one record has the name. The record is not adoptable (see above). The instance is not active. The cluster is onboarded, or `OFFBOARDING`. If its last offboard or release failed, send `DELETE /v1/clusters/<c>` again. A project `addons-<cluster>` exists that runtime-manager did not make (it has no runtime-manager label). This is checked again right before the project is written. Another call for this cluster runs. |
| `422` | The name or a label is not valid, or the instance is unknown. |
| `502` | ArgoCD fails. |

**An adopt that did not finish.** When ArgoCD fails in the middle, the cluster stays `ONBOARDING`. Send the same call again to finish it. If that cannot work any more (for example, the record is gone), [release](#release-a-cluster) the cluster.

A cluster whose onboarding failed, and for which runtime-manager made no ArgoCD record, can also be adopted, from any ArgoCD instance. This is the way out when you register the cluster in ArgoCD yourself after a failed onboarding. When runtime-manager may have made a record, adopt answers `409`. Then send the onboard call again, or [remove the onboarding](#remove-an-onboarding-that-is-not-finished).

**Limits of the record.** The list shows a record as adoptable even when ArgoCD limits it to some projects or to some namespaces. Adopt does not read these limits. An install on such a cluster can then fail in ArgoCD. Check the record first.

**A ServiceAccount stays.** When adopt takes a cluster whose onboarding failed, the onboarding may have made a ServiceAccount on the cluster. Its name is `argocd-manager` in the namespace `kube-system`, unless `auth.config` gave other values. Adopt does not remove it. Do not delete it before you check who uses it: `argocd cluster add` uses the same name by default, so it can be the login of the ArgoCD record that you adopted.

### ArgoCD's `in-cluster`

The record `in-cluster` is the cluster that runs ArgoCD. It is listed and adopted like any record. It has no labels, so send the ones that you need, for example for an overlay. A runtime-manager can hold only one cluster named `in-cluster`. When you use many ArgoCD instances, only one of them can have its `in-cluster` adopted.

### Adopt many records

There is no batch call. Use a loop over the list. This script uses `curl` and `jq`. It adopts every adoptable record of one ArgoCD instance. It reads names as lines, and it quotes each name, so a name with an odd character cannot break the command. With `DRY_RUN=true`, the default, it only shows the result or the error of each record.

```bash
#!/usr/bin/env bash
set -u
: "${RM:?}" "${TOKEN:?}" "${INSTANCE:?}"
DRY_RUN=${DRY_RUN:-true}
out=$(mktemp)
trap 'rm -f "$out"' EXIT

call() {   # call <name> <body>: sets $code; the answer is in $out
  code=$(curl -sS -o "$out" -w '%{http_code}' -X POST \
    -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
    -d "$2" "$RM/v1/clusters/$1:adopt?dry_run=$DRY_RUN")
}

inst=$(jq -rn --arg v "$INSTANCE" '$v | @uri')
list=$(curl -sSf -H "Authorization: Bearer $TOKEN" \
  "$RM/v1/argocd-instances/$inst/unmanaged-clusters") || exit 1
jq -e '.items | type == "array"' <<<"$list" >/dev/null 2>&1 || { echo "the list is not JSON"; exit 1; }
names=$(jq -r '.items[] | select(.adoptable) | .name' <<<"$list")

failed=0
while IFS= read -r name; do
  [ -n "$name" ] || continue
  body=$(jq -nc --arg i "$INSTANCE" '{argocd_instance: $i}')
  call "$name" "$body" || { echo "$name: curl failed"; failed=$((failed + 1)); continue; }
  if ! jq -e 'type == "object"' "$out" >/dev/null 2>&1; then
    echo "$name: failed $code, the answer is not JSON"; failed=$((failed + 1)); continue
  fi
  case $code in
    200|201) jq -r --arg n "$name" '"\($n): ok, " + (if has("project") then "labels=\(.labels | tojson) project_exists=\(.project_exists) apps_in_project=\(.apps_in_project | length)" else "state=\(.state) origin=\(.origin)" end)' "$out" ;;
    *)       jq -r --arg n "$name" --arg c "$code" '"\($n): failed \($c), \(.detail // "no detail")"' "$out"; failed=$((failed + 1)) ;;
  esac
done <<<"$names"

echo "failed: $failed"
[ "$failed" -eq 0 ]
```

Run it in 2 steps. First the dry run, and read every line. Then the real run, with the same settings. `RM`, `TOKEN` and `INSTANCE` must be set; `RM` and `TOKEN` must be exported, because the script is a child process:

```console
export RM=http://localhost:8080 TOKEN=...   # the admin token
INSTANCE=main bash adopt-all.sh
INSTANCE=main DRY_RUN=false bash adopt-all.sh
```

The dry run shows the labels that each cluster gets. They cannot be changed by another adopt, so add a missing label to the record in ArgoCD first. An answer that is not JSON (for example an HTML page from a proxy) shows the name and the status code, and counts as failed. A cluster whose adopt did not finish is no longer in the list, so the script does not see it. Send the adopt call for it by name.

## Release a cluster

`DELETE /v1/clusters/<c>` on an adopted cluster is a **release**. It is the same call as an offboard, and it is an Operation of kind `offboard`, but it leaves the ArgoCD side as it is. The `mode` works as in [Offboard](#offboard), also when [the cluster does not exist any more](#offboard-a-cluster-that-does-not-exist-any-more): `orphan` (the default) keeps every workload running, and `uninstall` uninstalls each addon first. An `IMPORTED` addon is not uninstalled (see [what stays](#what-stays)).

A release:

- deletes the Applications of the instances, and `<cluster>-namespaces`;
- deletes the AppProject `addons-<cluster>`, but only when it has runtime-manager's label. A project without it belongs to someone else. It stays, with every Application in it that has no runtime-manager label, and the final message says so.
- waits while Applications that no instance owns are in a project with the label, as an offboard does.

What stays: the ArgoCD cluster record, its login, the namespaces, and, in `orphan` mode, everything that runs on the cluster. The release does not read the record, so it also works when the owner deleted or changed the record. The last message of the Operation says that the record and its login were left as they were. Then the cluster is `OFFBOARDED`, the record is in the list of unmanaged clusters again, and the name can be adopted again. It can be onboarded only after the owner deletes the record in ArgoCD, because onboarding never takes over a record.

An approval rule for `offboard` also holds the release of a `READY` cluster. The audit rows are `release-requested` (a gate holds it), `release-start` and `release`. An onboarded cluster has `offboard-start` and `offboard`.

A release also works while the cluster is `ONBOARDING`. Use it for an adopt that cannot finish. It needs no approval. The event `cluster.released` then comes with no `cluster.adopted` before it.

## Offboard

`DELETE /v1/clusters/<c>` offboards an onboarded cluster as an Operation:

- `mode=orphan` (the default) deletes the Applications without cascade, so everything keeps running on the cluster. There is one exception: an uninstall of an addon that runs when the offboard starts is cut. Objects that it already deleted, or marked for deletion, do not come back, and the other objects of that addon can stay.
- `mode=uninstall` uninstalls each addon with its own `uninstall_policy`, dependents first.

With many addons, `mode=uninstall` takes some minutes. The [delete breaker](#argocd-instances) limits the cascade deletes, so the offboard sends a part of them each minute. Its message is then `deleting <n> Applications, at most <max> each minute`. It does not time out while ArgoCD accepts new deletes.

Then runtime-manager deletes the AppProject and the [ArgoCD cluster records that it made](#argocd-cluster-records), and the ServiceAccount when it can still reach the cluster and [no other login uses it](#the-serviceaccount-on-the-cluster). The last message of the Operation also names each server where runtime-manager made or may have made a record, but ArgoCD showed none: `found no ArgoCD record of <cluster> at <server>`. ArgoCD leaves out of a list what the token may not read, so look in ArgoCD if the record is still there.

The name can be onboarded again later. When a project `addons-<cluster>` or a cluster record of someone else was kept, rename or delete it first.

### Offboard a cluster that does not exist any more

Use `mode=orphan`. With `mode=uninstall`, ArgoCD tries to delete the objects on the cluster. It cannot reach the cluster, so its Applications stay and the Operation waits.

If you started with `mode=uninstall`:

1. Wait until the Operation ends `FAILED`. Nothing cancels it, and a `DELETE` with the other mode answers `409` until then. It fails when ArgoCD works and begins no new delete for `reconcile.operation_timeout` (default `15m`). With many addons this takes longer, because [each minute has a limit](#argocd-instances).
2. Send `DELETE /v1/clusters/<c>?mode=orphan`. runtime-manager then sends a delete without cascade for each Application that ArgoCD is still deleting. ArgoCD starts no new delete of objects and removes the Application. Objects that the uninstall already deleted, or marked for deletion, do not come back, also when the cluster is there again.

An Application can still stay when it has another finalizer, for example from a `PostDelete` hook in its chart. The message of the Operation then names it. Remove `metadata.finalizers` from that Application by hand in the cluster of ArgoCD.

### Remove an onboarding that is not finished

`DELETE /v1/clusters/<c>` also works while an onboarded cluster is `ONBOARDING`. It needs no approval. While the onboard call runs, it answers `409`.

| What runtime-manager knows about the cluster record | What happens |
|---|---|
| It made none, or it forgot the records when the `url` of the ArgoCD instance changed | The call itself ends the Operation as `SUCCEEDED`, and the cluster is `OFFBOARDED`. It does not call ArgoCD, so this also works when the `url` of the ArgoCD instance is wrong or ArgoCD is down. The `serviceaccount-token` login may have made a [ServiceAccount](#the-serviceaccount-on-the-cluster) on the cluster. It stays, and the message names it. |
| It made one, or maybe one | A normal offboard. It deletes only the records that runtime-manager made, and the project `addons-<cluster>` only when it has runtime-manager's label. Then it cleans up the cluster, when it can. |

After that, the name and the server are free. You can onboard the cluster on another ArgoCD instance, and you can delete the ArgoCD instance. The event `cluster.offboarded` comes with no `cluster.onboarded` before it.

**After a change of the `url`.** runtime-manager does not know if the new `url` is another ArgoCD or a new address of the same one. So it [forgets the records](../setup/argocd.md#move-an-argocd-to-a-new-url) of an onboarding that is not finished, and it does not delete them. The message of the Operation then says so. Look for a record `<cluster>` and a project `addons-<cluster>` in the old and in the new ArgoCD, and delete the ones that this onboarding made.

**When ArgoCD is down.** The normal offboard needs ArgoCD, so it waits until ArgoCD works again. If that ArgoCD never comes back, set a `url` and a token of an ArgoCD that answers on the instance: `PATCH /v1/argocd-instances/<i>`, then `PUT /v1/argocd-instances/<i>/credentials`. The offboard then ends there, and its message says that the records were forgotten. If the instance also has clusters that were `READY`, the token is accepted only when the new ArgoCD has the record of one of them.

**When a call answers that the cluster is not the one of this call any more.** This is rare. The call lost its database connection, and a `DELETE` or another onboard call ran at the same time. It can be an onboard or an adopt call, a move or a new login. The answer names the record and the project that the call may have left, and the ArgoCD instance. runtime-manager does not delete them. Read the cluster again, and delete in that ArgoCD what it does not use.

### What stays

What stays after an offboard or a release, in both modes:

- The namespaces.
- The objects of every `IMPORTED` addon. Another tool still owns them. runtime-manager deletes only its own Application for the addon, without cascade. Adopt the addon first if you want `mode=uninstall` to remove it. `mode=uninstall` still removes a `MANAGED` addon that the `IMPORTED` one depends on. If that addon brings CRDs, every object of these CRDs goes too, also the objects of the `IMPORTED` addon. Use `mode=orphan`, or adopt the addon first.
- A project `addons-<cluster>` without runtime-manager's label, and every Application in it without the label. The final message says that the project was kept.
- An ArgoCD cluster record with the cluster's name that runtime-manager did not make. The final message of an offboard says where it is.

An Application that no instance owns, or that has no runtime-manager label, is never deleted. When it is in a project with the label, the Operation waits and names it. If it has the name of an instance, `mode=uninstall` also keeps the addons that this instance depends on until the Application is gone or has the label. Delete it or move it to another project. If runtime-manager made it and someone removed the label, add the label again.

runtime-manager counts an object as deleted only when ArgoCD itself says so. When a proxy or an ingress in front of ArgoCD answers `404` or a web page, the Operation shows the error and waits. After ArgoCD is back, the offboard goes on. The time of the outage does not count for [the timeout](../reference/configuration.md#reconcile).

## ArgoCD instances

Register each ArgoCD instance once, with a token that has the [permissions it needs](../setup/argocd.md). Its `url` is an `http` or `https` URL with no user, password, query or fragment (`422`). A `draining` instance takes no new clusters and keeps the ones it has.

A change of the `url` removes the stored token, and you must set the token again. Until then nothing runs on the clusters of the instance. runtime-manager accepts the token only when that ArgoCD has the record of one of these clusters. The `namespace` cannot change while the instance has a cluster that is not `OFFBOARDED` (`409`). See [Move an ArgoCD to a new URL](../setup/argocd.md#move-an-argocd-to-a-new-url).

A failure stops as little as it can:

| What fails | What you see |
|---|---|
| ArgoCD does not answer, a proxy answers instead of it, or it refuses the token | Every instance on its `READY` clusters is `UNKNOWN`. runtime-manager waits before the next try, at most `reconcile.max_backoff`. Operations wait too, and this time does not count for their timeout. |
| ArgoCD answers that it failed (`5xx` or `429`) for one cluster (its project, its list of Applications or its cluster record) | Only the instances of that cluster are `UNKNOWN`, and their Operations wait. An offboard shows the error, and it can time out. The other clusters go on. When this is true for every cluster, it counts as the first row. |
| ArgoCD answers `403` on the project of one cluster, for example because the token may not read it | On a `READY` cluster, only the log of runtime-manager shows the error. No addon of this cluster is changed. Its instances keep the state that they had, and its Operations wait without a time limit. An offboard shows the error, and it can time out. The other clusters go on. |
| ArgoCD answers with its own error for one Application, for example because it cannot reach the cluster | The `last_error` of that instance shows ArgoCD's text, and its Operation fails after `reconcile.operation_timeout`. Everything else goes on. |
| ArgoCD does not answer in time about one Application, but it answers other calls | The same, with the text `ArgoCD did not answer in time; the cluster may not be reachable from ArgoCD`. |

ArgoCD can wait a long time for a cluster that drops packets. So after the first such wait, or an error of ArgoCD that took more than 10 seconds, runtime-manager sends no more creates or updates to that cluster until the next check. The other instances of the cluster that need one show the same error. The next check starts with the instance after the one that waited.

An `IMPORTED` instance is different. An adopt shows the error only on its Operation, and not in `last_error`. When runtime-manager turns auto-sync off for an instance that no adopt works on, the error is only in the log, and the next check tries again.

While ArgoCD waits for such a cluster, a change of its address, a token rotation, a change of its login or an offboard can wait too, up to about 45 seconds. A move to a new server can wait more than once, up to about 90 seconds. The call then goes on and does not fail because of the wait. This is on purpose: no Application is written after an offboard or a move started. When a proxy or a load balancer is in front of runtime-manager, give it a longer read timeout, for example 240 seconds. If the proxy ends the call too early, read the cluster and its Operations before you send the call again: the change of an address or a login goes on without the caller.

An instance leaves `UNKNOWN` by itself when ArgoCD works again.

Each instance has a **delete breaker**. It allows a number of cascade deletes in one minute (`reconcile.max_cascade_deletes_per_minute`, default 10). When one more is due, the breaker trips: runtime-manager stops sending cascade deletes until an admin resets the breaker. This keeps one bad change from removing addons from many clusters at once.

An offboard with `mode=uninstall` removes one cluster on purpose, so it does not trip the breaker alone. It sends at most one delete less than the limit in one minute (9 with the default), but at least 1, and the rest in the next minutes. The free place is for one uninstall on another cluster. With a limit of 1 there is no free place, so use 2 or more. The breaker still trips when other deletes fill the limit together with the offboard. Examples are 2 uninstalls on another cluster in the same minute, or an offboard of a second cluster with `mode=uninstall`. So offboard clusters with many addons one after the other.
