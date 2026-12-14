# UI

The service has a web UI at `/` when it is built with it (`make build`; a plain `go build` gives a page that says "UI not built: run make web"). The UI uses the same API and the same roles. It runs in the browser with the session cookie only: it never asks for a token, a kubeconfig, a key or a password.

| Page | What it does |
|---|---|
| Overview (`/`) | Counts of clusters, instances and operations, the last operations and the last audit rows. |
| Clusters (`/clusters`) | The list of clusters, with an **Origin** filter (all, onboarded, adopted) and an `adopted` badge on adopted clusters. Admins onboard a cluster here, from an inventory or by hand with credential refs, and a link leads to the Adopt page. |
| Adopt clusters (`/admin/adopt`) | Pick an ArgoCD instance to see its cluster records that runtime-manager does not manage. The list reads ArgoCD again every 60 seconds. A record that cannot be adopted shows the reason. An admin presses **Adopt** on a row, fills in env, provider and labels (all optional, they default to the record), and presses **Preview**. The preview shows the result of a dry run: the env, provider, labels, the project and the Applications already in it. **Adopt** is on only after a preview that matches the form. The ArgoCD page has a link to this page for each instance. Other roles see the list and no button. |
| Cluster (`/clusters/<c>`) | Tabs: Instances, Namespaces (read only), Capabilities, Operations, Activity, Orphans. Operators install and uninstall here. When an [automatic install](clusters.md#automatic-installs) failed, the page shows the addon and the reason, and operators get a link to its install page. Admins rotate the token and offboard. An adopted cluster has the `adopted` badge. Its page has no Rotate token, endpoint or login action, and the delete button is named **Release**. While an onboarding or an adopt is not finished, the page says so, and the delete button works. |
| Install (`/clusters/<c>/install`, `/clusters/<c>/instances/<n>`) | A form made from the version's values schema. Preview shows the merged values, the ArgoCD Application and the Secrets it needs. The same page upgrades an instance and changes its values. |
| Operations (`/operations`, `/operations/<id>`) | The operations, with filters. One operation shows its state, gate and message. A waiting one can be cancelled. |
| Admin: Catalog, ArgoCD, Sources (`/admin/...`) | Admins change the addons that came from the API (git addons are read only), add an ArgoCD instance, reset its delete breaker, and see the catalog sources and inventories. |

Roles come from `auth.roles`, as for the API:

- **viewer** sees every page, with no write button.
- **operator** also installs, upgrades, changes values, uninstalls and cancels operations.
- **admin** gets everything, and the Admin section.

The server checks every call; the UI only hides what would fail.

Login: the UI needs browser login, so set `auth.oidc` and `external_url` (see [Login](../setup/login.md)). `external_url` must be the address people open in the browser. Without `auth.oidc`, the UI says "Browser login is not configured on this server".

These stay API only: login material pasted in the browser (the UI sends refs only), onboarding with `client-cert` or `exec` auth, ArgoCD credentials, a change of the url of an ArgoCD instance, its delete and its drain, endpoint change, `argocd-auth` changes, import and adopt of addon instances, and namespace edits.

