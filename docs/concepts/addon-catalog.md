# Addon catalog

The catalog is the list of addons that teams may install, and the versions of each one that you approve. It works like the add-on list of a managed Kubernetes service: users pick an addon and a version, change a few values, and runtime-manager does the rest on every cluster.

Every addon is a Helm chart. ArgoCD renders and syncs it; runtime-manager writes the ArgoCD Application.

## Addons

| Field | What it does |
|---|---|
| `name`, `category` | The addon, for example `ingress` in category `networking`. Capabilities (`GET /v1/clusters/<c>/capabilities`) answer "which categories are healthy on this cluster". |
| `target_namespace` | The default namespace of an instance. |
| `depends_on` | Addons that must have a healthy instance first. Install waits for them. An [`IMPORTED`](import-and-adopt.md) instance counts as healthy, because another tool runs it and runtime-manager does not check it. Uninstall is refused while another addon depends on this one. |
| `install_selector` | A label selector. At onboarding, a cluster whose labels match gets this addon installed. A later change of the selector or the labels installs nothing. See [automatic installs](clusters.md#automatic-installs), also for an install that fails. |
| `uninstall_policy` | `cascade` deletes the objects; `orphan` keeps them (for CRDs that hold user data). |
| `allow_freeform_values` | Lets users set values that the schema does not know. Admins can always do this. |

## Versions

Each version holds the chart (`artifact`), its `default_values`, a JSON Schema of the final values (`values_schema`), the Kubernetes range it supports (`k8s_min`, `k8s_max`), ArgoCD sync options, and the Secrets it needs (`requires_secrets`, a checklist for people; runtime-manager never creates them).

When a version has `default_values`, they must pass its `values_schema`. A version with no `default_values` (or an empty map) can have a schema with a required key. Then an overlay or the user must give that key, and an install without it is refused.

A version has a status:

| Status | New install | Change an instance |
|---|---|---|
| `default` | yes, and chosen when the request names no version | yes |
| `available` | yes | yes |
| `deprecated` | no | no: move the instance to another version |
| `blocked` | no | no |
| `missing` | no | no (it is gone from its catalog source) |

Upgrade and rollback are the same call: `PUT` the instance with the version you want.

## Values

Final values are built in this order, later wins:

1. the version's `default_values`
2. matching overlays, lowest `priority` first
3. the instance's own `values`

An **overlay** adds values to every instance of an addon on clusters whose labels match its `selector`, for example `env=prod` or `provider=aws`. Change a cluster's labels and its overlays change with them; a label change never installs or removes an addon.

**A new or changed overlay changes running addons.** runtime-manager builds the values of every instance on a matching cluster again, normally within about a minute (`reconcile.interval`), and ArgoCD syncs them. There is no Operation, no approval and no preview. Objects that the new values do not turn on any more are deleted, also when the addon has `uninstall_policy: orphan`. An empty `selector` matches every cluster. When the new values do not pass the `values_schema`, the instance stays on its old ones and its `last_error` says why. An [`IMPORTED`](import-and-adopt.md) instance does not change.

The API refuses the `DELETE` of an overlay with `409` while it matches a cluster that has an instance of the addon. To take an overlay away from running addons, first change its `selector` so that it matches none of these clusters. Their values then change as above. An overlay that is removed from a [git catalog](git-catalog.md) or an [HTTP catalog](http-catalog.md) is not refused, and the values change in the same way.

The merge follows Helm: maps merge deeply, a list replaces the whole list, and `null` removes a key. Every layer may use Go-template variables: `.Cluster.Name`, `.Cluster.Env`, `.Cluster.Provider`, `.Cluster.Labels.<key>`, `.Instance` and `.Namespace`.

The final values must pass the version's `values_schema`. `POST .../instances/<n>:preview` shows the merged values, the Application and the Secrets it needs, and writes nothing.

A preview of values that do not match the schema is `422`, as the install is. With `?allow_invalid=true` the answer is `200` with the merged values, and `values_error` says what is wrong. The UI uses this to open the form of a version with a required key that has no default. Every other rule still gives a `4xx`. For example, a template that names a cluster label that is not set is `422`, because there are no merged values to show. The parameter is only for the preview: an install always checks the schema.

## Where the catalog comes from

- **The API:** admins create addons, versions and overlays with `POST /v1/addons` and the routes under it, or in the UI.
- **Git:** a [git catalog source](git-catalog.md) syncs a folder of YAML files. Those addons are read-only in the API.
- **HTTP:** an [HTTP catalog source](http-catalog.md) reads the addons from your own service. They are read-only in the API too.

## Instances

An instance is one addon on one cluster. `PUT /v1/clusters/<c>/instances/<n>` installs or changes it, `DELETE` uninstalls it. Each write returns an Operation that you can follow (`GET /v1/operations/<id>`). runtime-manager keeps the version, the health and the last error of every instance, and puts the Application back when it changes or disappears.
