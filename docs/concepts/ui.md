# UI

The service has a web UI at `/` when it is built with it (`make build`; a plain `go build` gives a page that says "UI not built: run make web"). The UI uses the same API. It runs in the browser with the session cookie only. Some forms ask for a login: the admin token to log in, the token of an ArgoCD, or a kubeconfig, token or certificate of a cluster. See [what you paste](#what-you-paste).

| Page | What it does |
|---|---|
| Overview (`/`) | Counts of clusters, instances and operations, the last operations and the last audit rows. Instances are counted by health. When runtime-manager cannot read the state of an instance, for example because its ArgoCD is down, it counts as **Unknown**. Uninstalled instances are not counted. |
| Clusters (`/clusters`) | The list of clusters, with an **Origin** filter (all, onboarded, adopted) and an `adopted` badge on adopted clusters. You [onboard a cluster](#onboard-a-cluster) here from a kubeconfig, and a link leads to the Adopt page. |
| Adopt clusters (`/admin/adopt`) | Pick an ArgoCD instance to see its cluster records that runtime-manager does not manage. The list reads ArgoCD again every 60 seconds. A record that cannot be adopted shows the reason. Press **Adopt** on a row, fill in the labels (optional, they default to the record), and press **Preview**. The preview shows the result of a dry run: the labels, the project and the Applications already in it. **Adopt** is on only after a preview that matches the form. The ArgoCD page has a link to this page for each instance. |
| Cluster (`/clusters/<c>`) | Tabs: Instances, Namespaces, Capabilities, Operations, Activity, Orphans. You install and uninstall here. On the Namespaces tab, you **Create** a namespace, **Edit** its labels and annotations, **Stop managing** it, and **Manage again** a namespace that is not managed any more. See [Namespaces](namespaces.md#in-the-ui). When an [automatic install](clusters.md#automatic-installs) failed, the page shows the addon and the reason, with a link to its install page. You can offboard, use **Rotate token** and **Change address**, and **Change login** when the cluster logs in with a given token or a client certificate. An adopted cluster has the `adopted` badge. Its page has none of these 3 buttons, and the delete button is named **Release**. While an onboarding or an adopt is not finished, the page says so, and the delete button works. |
| Install (`/clusters/<c>/install`, `/clusters/<c>/instances/<n>`) | A form made from the version's values schema. Preview shows the merged values, the ArgoCD Application and the Secrets it needs. The same page upgrades an instance and changes its values. See [the install page](#the-install-page). |
| Operations (`/operations`, `/operations/<id>`) | The operations, with filters. One operation shows its state and its message. |
| Admin: Catalog, ArgoCD, Sources (`/admin/...`) | Change the addons that came from the API (addons of a catalog source are read only), add an ArgoCD instance with its token, set or change the token of an instance, **Edit** its URL and namespace, stop new clusters on it, **Delete** it, and reset its delete breaker. You can also [add an inventory](inventories.md#add-an-inventory-in-the-ui) or a [git or HTTP catalog source](git-catalog.md#add-a-source-in-the-ui), test it, edit it and delete it. **Sync now** reads a catalog source at once. The dialogs to add and edit an overlay say that it [changes running addons](addon-catalog.md#values). The delete of an overlay needs its typed name, and the server refuses it while the overlay is in use. |
| Admin: Events (`/admin/events`) | The webhooks that get events: what each one gets, when the last event was sent, how many wait, and the last error. You can [add a webhook](events.md#add-a-webhook-in-the-ui), test it, edit it and delete it. One of the server config is read only. |

When the state of an instance is **Unknown**, its health shows as **Unknown** too. The API still has the last health that ArgoCD gave, and that can be old.

## The install page

- **Versions** are in semver order, the newest first. Versions that are not semver come last. A new install starts on the default version, or on the newest release when there is no default.
- **An instance stays on its version.** When its version takes no changes any more (deprecated, blocked or missing), the page starts on the default version. Without a default version nothing is picked, and you pick one. Until then the page shows the values of the instance. What you typed before comes back when you pick a version, and the page says so. The button names every move, for example **Update to v1.15.0** or **Downgrade to v1.13.0**, and a note shows both versions.
- **The state, the health, the last error and the warnings** of an instance are read again every 10 seconds. The form is not touched. When somebody else changes the instance, a note says so and **Update** is off until you press **Reload**. What you typed stays. Only when the name has another addon now, the form starts again, and the note says this before you press.
- **After a reload** the page lists what changed on the server: the values by name, and the version. When your changes do not touch the same values, they are on top of the new ones, and you can go on. In these cases you must choose first, with **Keep my changes** or **Discard draft**:
  - You and somebody else changed the same value. A list counts as one value. The page shows both values, but not for a password field.
  - You picked a version, and somebody else moved the instance to another one.
  - Somebody uninstalled the instance. The button is then **Install again**.
  - You typed text in the YAML box. The text stays as it is, and **Update** sends exactly the values in it.

  A draft that the page restores later works in the same way.
- **A version with a required value that has no default** opens with the missing field marked. **Install** and **Update** are off until a **Preview** of the same values is valid.

## Onboard a cluster

Go to **Clusters** and press **Onboard cluster**. Paste the kubeconfig of the cluster or choose the file, give a name, and pick the ArgoCD instance. The server and the CA come from the kubeconfig.

- When the file has many contexts, choose one. Only that context leaves the browser.
- A kubeconfig that runs a command (`exec`) or points to files on your computer cannot log in. The form says why. See [what a kubeconfig may hold](clusters.md#what-a-kubeconfig-may-hold). When only its login is the problem, open **Advanced**, choose **Login: Token** and give a token. The form then takes only the server and the CA from the kubeconfig.
- A server such as `127.0.0.1` gives a warning, because the pods of runtime-manager and ArgoCD cannot reach it. Change `server` in the text that you pasted.
- When only ArgoCD needs another address, open **Advanced** and change **Server for ArgoCD**.
- **Advanced** also has the login with a token, the CA, a proxy, the names of the ServiceAccount, and refs in place of pasted text.

With an [inventory](inventories.md), the form starts with **From**. Choose the inventory and pick the cluster from its list. You can search by name, label and server. The name, the address and the labels come from the inventory.

- When the inventory has the kubeconfig of the cluster, you paste nothing. **Paste another one** uses your own in its place.
- When it has none, the form asks for one.
- A cluster that runtime-manager has already, or that has an error, is in the list, but you cannot pick it.
- **Paste a kubeconfig** in **From** gives the form without an inventory.

## What you paste

A pasted kubeconfig, token or key of a cluster goes to the server in one request. The server uses it in memory and never stores it. The browser keeps it only while the dialog is open: not in its storage, not in the address and not in a draft.

So runtime-manager cannot use it again later:

- **Rotate token** and **Change address** need the kubeconfig again.
- **Offboard** cannot log in to the cluster. The ServiceAccount and its token stay there, and the dialog says so. [Delete them by hand](clusters.md#the-serviceaccount-on-the-cluster).

When runtime-manager must log in again by itself, use an [inventory](inventories.md#the-kubeconfig) that has the kubeconfig, or a ref (`k8s-secret://...`) in place of pasted text.

The token of an ArgoCD is different: it is stored encrypted, because runtime-manager uses it all the time.

## Login and limits

Log in with the admin token. See [Login](../setup/login.md).

**Drafts.** The install page keeps what you typed in the storage of the browser tab (`sessionStorage`), so it is still there when your session expired and you log in again. A draft also has copies of the values of the instance, and these can have a password. A saved change and **Discard draft** remove the draft of that page. **Log out** removes all drafts of the tab, so first save what you want to keep. Another tab keeps its drafts until you close it or log out there. So on a shared computer, log out and close the other tabs.

These stay API only: the `exec` login, onboarding with `client-cert`, and import and adopt of addon instances.

