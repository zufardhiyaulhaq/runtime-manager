# Onboard from a kubeconfig (UI gaps, part 1) Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:executing-plans or superpowers:subagent-driven-development to implement this plan task by task. Steps use checkbox (`- [ ]`) syntax.

**Goal:** an admin onboards a cluster from a pasted kubeconfig, and changes cluster addresses, cluster logins, ArgoCD instances and catalog syncs, all in the UI.

**Architecture:** one pure module reads a kubeconfig in the browser and makes a one-context copy of it. One field component uses that module, and 3 dialogs use the field. Every other change is a dialog over an endpoint that exists.

**Tech Stack:** React 19, TanStack Query 5, openapi-fetch, `yaml` 2, vitest, msw.

**Spec:** `docs/design/2026-12-31-ui-gaps.md`, sections 4, 6 and 7. Part 2 (section 5) is not in this plan.

## Global Constraints

- No change in `internal/`, `pkg/`, `api/openapi.yaml` or a migration.
- **Secrets never reach a cache.** Login material is read from component state inside `mutationFn`. It is never an argument of `mutate()`, because TanStack Query keeps `variables` for 5 minutes. It is never in a query key, `sessionStorage`, a URL or the console.
- **No parser text on screen.** An error of the `yaml` package can quote the input, so the UI shows its own fixed text.
- After a good answer and on close, the material is gone. After an error it stays in the form.
- Admin actions are hidden from viewers and operators. Cluster address and login actions are also hidden for an adopted cluster and for a cluster that is not `READY`.
- A `412` shows through `MutationError`. Other errors show the server's `detail`.
- UI text: short sentences, no em dash. The first page load stays under 300 KB (`npm run size`).

## Review Focus

1. A kubeconfig with many clusters: only the chosen context is sent. (Task 1)
2. The user edits the server, then pastes another kubeconfig: the edit stays. (Task 2)
3. The onboarding fails after the paste: the text stays, and a second try works. (Task 2)
4. The new ArgoCD URL is saved and the token is refused: the dialog says which half worked, and only asks for a token. (Task 4)
5. A CA that was a ref is replaced by a pasted CA: `ca_ref` is cleared in the same request. (Task 3)

---

### Task 1: Read a kubeconfig in the browser

**Files:**
- Create: `web/src/lib/kubeconfig.ts`, `web/src/lib/kubeconfig.test.ts`
- Create: `web/src/components/kubeconfig-field.tsx`, `web/src/components/kubeconfig-field.test.tsx`

**Produces:**

```ts
export type KubeContext = {
  name: string
  server: string
  user: string // the name of the user entry, never its content
  caPem: string // decoded certificate-authority-data, '' when there is none
  serverName: string // tls-server-name
  proxyUrl: string // proxy-url
  errors: string[]
  warnings: string[]
  payload: string // base64 of a kubeconfig with only this context, '' when errors is not empty
}
export type Kubeconfig = { error: string; current: string; contexts: KubeContext[] }
export function readKubeconfig(text: string): Kubeconfig
export function toBase64(text: string): string // UTF-8
export function fromBase64(b64: string): string // '' when it is not base64

export type KubeconfigValue = { text: string; context: string }
export const EMPTY_KUBECONFIG: KubeconfigValue
export function pickedContext(v: KubeconfigValue): KubeContext | null
export function KubeconfigField(p: {
  value: KubeconfigValue
  onChange: (v: KubeconfigValue) => void
  hint?: ReactNode
  disabled?: boolean
}): ReactNode
```

- [ ] **Step 1: failing tests for `readKubeconfig`.** Each is one `it`:
  - not YAML, or YAML that is not a map: `error` is `This is not a kubeconfig.`, and holds no part of the input
  - no contexts: `It has no context.`
  - a context whose cluster or user is missing: an error on that context only
  - each of `user.exec`, `user.auth-provider`, `user.tokenFile`, `user.client-certificate`, `user.client-key`, `cluster.certificate-authority`: the error names the field, with the hint of `inlineOnly` in `pkg/adapter/kubeconfig/kubeconfig.go`
  - `http://` server: `cluster.server must start with https://.`
  - `localhost`, `127.0.0.1`, `127.1.2.3`, `[::1]` and `0.0.0.0`: a warning, no error
  - no CA, and `insecure-skip-tls-verify: true`: a warning
  - 2 contexts: the decoded `payload` of one parses to exactly 1 cluster, 1 user, 1 context and the right `current-context`, and does not contain the token of the other
- [ ] **Step 2:** `npx vitest run src/lib/kubeconfig.test.ts` fails, the module is missing.
- [ ] **Step 3:** implement, then the same command passes.
- [ ] **Step 4: failing tests for the field:** paste shows `server`, `CA included` and the user name; a file upload fills the text; a file over 1 MiB is refused; 2 contexts show a select that starts at `current-context`; errors have `role="alert"`; the textarea has `spellcheck="false"` and `autocomplete="off"`.
- [ ] **Step 5:** implement, run both files, commit `feat(ui): read a kubeconfig in the browser`.

### Task 2: Onboard from a kubeconfig

**Files:**
- Modify: `web/src/pages/onboard.tsx`; Test: `web/src/pages/clusters.test.tsx` (`Onboard dialog`)

**Consumes:** `KubeconfigField`, `pickedContext`, `toBase64`.

The order of the form: Kubeconfig, Name, Inventory (only when one is configured), ArgoCD instance, `ClusterFields`, then an **Advanced** button with `aria-expanded`. In Advanced: Login (`ServiceAccount (recommended)`, `Token`), Server for ArgoCD, CA certificate (PEM), CA ref, Server name, Proxy URL, Kubeconfig ref or Token and Token ref, and the 3 ServiceAccount fields. "Client cert ref" goes away.

- [ ] **Step 1: failing tests**, each on the exact request body:
  - paste, name, instance: `access: {kubeconfig: <payload>}`, `auth: {strategy: 'serviceaccount-token'}`, `argocd_endpoint: {server, ca_data}`
  - `tls-server-name` and `proxy-url` go to `server_name` and `proxy_url`
  - an edited server is sent, and a second paste does not replace it
  - Token login: `auth: {strategy: 'provided-token', material: {token}}`, the kubeconfig fills the server and CA, and no `access` is sent
  - refs alone still work, with today's body
  - pasted text and a ref for one thing: the text `Use the pasted text or the ref, not both.`, and the button is disabled
  - with an inventory: `access.kubeconfig` and no endpoint, env, provider or labels
  - a `422`, then a good answer on a second click with the same text
  - after a submit, a marker token is not in `JSON.stringify` of the mutation cache state, `sessionStorage` or `location`
- [ ] **Step 2:** they fail. The old test `offers only ref fields and the provided-token strategy` is replaced, because the spec reverses it.
- [ ] **Step 3:** implement. The mutation takes no variables. `gcTime: 0` on it. A field that the user edited is in a set and is not filled again.
- [ ] **Step 4:** the file passes, commit `feat(ui): onboard a cluster from a pasted kubeconfig`.

### Task 3: Rotate, address, login and the offboard warning

**Files:**
- Create: `web/src/pages/cluster-login.tsx` (`AddressDialog`, `LoginDialog`)
- Modify: `web/src/pages/cluster-actions.tsx`, `web/src/pages/cluster.tsx`; Test: `web/src/pages/cluster.test.tsx`

**Consumes:** Task 1.

- [ ] **Step 1: failing tests:**
  - Rotate with no paste sends no body, as today. With a paste it sends `{access: {kubeconfig}}`.
  - Change address: `PATCH argocd-endpoint` with only the changed fields, and `If-Match`. It opens `/operations/<operation.id>`. A new CA on a cluster with `ca_ref` sends `{ca_data, ca_ref: ''}`. A pasted kubeconfig fills the fields and is sent in `access`. Nothing changed: the button is disabled. A `422` shows the detail and `Use refs when an approval rule holds this change.`
  - Change login: the 4 rows of the table in spec 4.5, each on method, path and body. It is hidden for `serviceaccount-token` and `exec`.
  - Neither action shows for an operator, an adopted cluster or an `ONBOARDING` cluster.
  - Offboard of a `serviceaccount-token` cluster shows the warning with a link to `docs/concepts/clusters.md#the-serviceaccount-on-the-cluster` in the public repo. A release of an adopted cluster does not.
- [ ] **Step 2:** they fail. **Step 3:** implement. **Step 4:** the file passes, commit `feat(ui): change the address and the login of a cluster`.

### Task 4: ArgoCD instances and Sync now

**Files:**
- Modify: `web/src/pages/admin/argocd.tsx`, `web/src/pages/admin/sources.tsx`; Test: their test files

- [ ] **Step 1: failing tests:**
  - Edit reads `GET /v1/argocd-instances/{i}` for the ETag, and sends only the changed fields of `url`, `namespace`, `status`.
  - A new URL shows a token field. `PATCH`, then `PUT credentials`. When the `PUT` is refused: `The new URL is saved, but its token is not stored. Nothing runs on its clusters until it has one.`, and the next click sends only the `PUT`.
  - A `409` on the namespace shows the detail.
  - Delete waits for the typed name, sends `If-Match`, and shows the `409`.
  - Sync now: admins only, on catalog sources only, `POST :sync`, then `Sync asked`. The list is read every 5 s until `last_attempt_at` changes, at most 60 s.
- [ ] **Step 2:** they fail. **Step 3:** implement. **Step 4:** both files pass, commit `feat(ui): edit and delete ArgoCD instances, and sync a catalog now`.

### Task 5: Docs and the end-to-end body

**Files:**
- Modify: `docs/concepts/ui.md`, `docs/concepts/clusters.md`, `docs/tutorials/first-addon.md`, `docs/upgrading.md` (`## Unreleased`), `README.md` if it says otherwise, `test/e2e/e2e_test.go`

- [ ] **Step 1:** `ui.md`: the API-only list becomes `exec`, onboarding with `client-cert`, and import and adopt of addon instances. It says where a pasted kubeconfig goes and that nothing keeps it.
- [ ] **Step 2:** the tutorial onboards from the UI first. The curl way stays below it.
- [ ] **Step 3:** e2e: one onboarding sends `access.kubeconfig` and `argocd_endpoint.ca_data`. `go vet -tags e2e ./test/e2e/` passes. CI runs it.
- [ ] **Step 4:** full gates: `npm run lint`, `npm test`, `npm run build`, `npm run size`, `go build ./...`, `go vet ./...`, and the prose check on each changed doc. Commit `docs: onboard from the UI`.
