# Import and adopt

This page is about addons. Adopting an addon instance is not the same as [adopting a cluster](clusters.md#adopt-a-cluster-argocd-already-has):

| | What it takes over | Call |
|---|---|---|
| Adopt a cluster | A cluster that ArgoCD has already. runtime-manager then manages addons on it. It installs nothing and takes over no Application. | `POST /v1/clusters/{c}:adopt` |
| Adopt an instance | One addon that another tool installed on a cluster that runtime-manager manages | `POST /v1/clusters/{c}/instances/{n}:adopt` |

For a cluster that ArgoCD has, do both, in this order. First adopt the cluster. Then take over its charts one by one with the 2 steps below, when you choose to. Adopting the cluster does not touch the Applications that already run there.

An addon that another tool installed can move to runtime-manager in 2 steps. Nothing on the cluster is deleted or created again.

1. **Import** (admin): `POST /v1/clusters/{c}/instances/{n}:import` with `{addon, version, namespace, release_name, values}`. Describe what runs today: the version, the Helm release name the other tool used (the default is the instance name), and the same values. The row is `IMPORTED`. Import creates no Application and no Operation, and an `IMPORTED` row takes no other write until it is adopted.
2. **Adopt**: `POST /v1/clusters/{c}/instances/{n}:adopt` with `If-Match` and an optional body `{"previous_applications": ["<app>"]}`. It answers `202` with an `adopt` Operation. runtime-manager creates the Application `<cluster>-<instance>` in project `addons-<cluster>` with auto-sync off, then waits until ArgoCD compared the live objects with the chart. When every object matches, it turns auto-sync on, the row becomes `MANAGED`, and the Operation is `SUCCEEDED` with "adopted".

Before the adopt, delete the other tool's Application without cascade (`cascade=false`), so its objects stay on the cluster. This delete does not clean the objects: each one keeps the old `argocd.argoproj.io/tracking-id` annotation, for example `legacy-podinfo:apps/Deployment:legacy/legacy-podinfo`. ArgoCD then reports a `SharedResourceWarning` on the new Application, even though the old one is gone. So name the deleted Application in `previous_applications`, as the tracking-id names it: the part before the first `:`. That is `<name>` for an Application in ArgoCD's own namespace, and `<namespace>_<name>` for one in another namespace. The list holds at most 10 names, none empty, none twice, and it is kept in the Operation's `params`.

An adopt stops (`FAILED`, "adopt stopped: ...") when:

- ArgoCD reports a `SharedResourceWarning` and `previous_applications` is empty. With a list, it still stops when a live object is tracked by an Application that is neither the new one nor in the list, or has no tracking-id. It also stops when an Application in the list still exists ("Application <name> still exists; delete it first"): runtime-manager reads each one with its own token first, and only a `404` or a `403` from ArgoCD itself counts as removed. The same status from a proxy in front of ArgoCD does not count, and runtime-manager reads again. runtime-manager reads the tracking-id of each live object, never the warning text.
- An object's live state is not what the chart gives, for example `Deployment/legacy/legacy-podinfo: spec.replicas`. The message names up to 5 objects and the first path that differs in each.
- An object is missing on the cluster, or it runs but the chart does not have it.

An adopt waits, and then times out, when the project `addons-<cluster>` already has an Application `<cluster>-<instance>` without the label `runtime-manager.io/managed-by=runtime-manager`. runtime-manager did not make that Application, so it does not change it. The Operation and the instance's `last_error` say so. Delete or rename the Application, then adopt again.

ArgoCD's tracking metadata (the `argocd.argoproj.io/tracking-id` annotation and the `app.kubernetes.io/instance` label) does not count as a difference: the new Application name changes it on every object. The first auto-sync after the adopt rewrites it on the same objects; nothing is created again.

When an adopt stops, the row stays `IMPORTED` and the Application stays with auto-sync off, so nothing on the cluster changes. To fix it, import again (with `If-Match`) with the version, release name or values that match what runs, or add the missing name to `previous_applications`, then adopt again. An adopt can be gated like an install: add `adopt` to the `kinds` of a rule.

An addon that depends on an `IMPORTED` one can be installed at once. runtime-manager does not know the health of an `IMPORTED` addon, so it does not wait for it. Check that it works before you install an addon that needs it. After the adopt, the addon must be healthy like every other one.

While a row is `IMPORTED`, runtime-manager never removes the addon from the cluster. An [offboard or a release](clusters.md#offboard) deletes only the Application that an adopt made, without cascade, also with `mode=uninstall`. The objects of the addon stay. One exception: `mode=uninstall` removes a `MANAGED` addon that this one depends on, and when its CRDs go, their objects go too. Use `mode=orphan`, or adopt the addon first.
