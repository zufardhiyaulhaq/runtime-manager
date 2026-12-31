import { parseDocument } from 'yaml'

// KubeContext is one context of a kubeconfig, with its cluster and user.
export type KubeContext = {
  name: string
  server: string
  // The name of the user entry, never its content.
  user: string
  // The decoded certificate-authority-data. Empty when there is none.
  caPem: string
  serverName: string
  proxyUrl: string
  // Why the cluster cannot be used.
  errors: string[]
  // Why the user cannot log in. They do not matter when only the server and
  // the CA are used.
  loginErrors: string[]
  warnings: string[]
  // Base64 of a kubeconfig that holds only this context. Empty with an error
  // of either kind.
  payload: string
}

export type Kubeconfig = { error: string; current: string; contexts: KubeContext[] }

type Dict = Record<string, unknown>

const isDict = (v: unknown): v is Dict => typeof v === 'object' && v !== null && !Array.isArray(v)
const str = (v: unknown) => (typeof v === 'string' ? v : '')

export function toBase64(text: string): string {
  let bin = ''
  for (const b of new TextEncoder().encode(text)) bin += String.fromCharCode(b)
  return btoa(bin)
}

// fromBase64 gives an empty text when b64 is not base64.
export function fromBase64(b64: string): string {
  try {
    return new TextDecoder().decode(Uint8Array.from(atob(b64), (c) => c.charCodeAt(0)))
  } catch {
    return ''
  }
}

// The server refuses these fields: they name a file or run a command in its
// own pod. Keep the texts as in pkg/adapter/kubeconfig/kubeconfig.go.
const INLINE = 'use a kubeconfig with a token or with client-certificate-data'
const USER_FIELDS: [string, string][] = [
  ['exec', INLINE],
  ['auth-provider', INLINE],
  ['tokenFile', 'put the token in user.token'],
  ['client-certificate', 'put the content in user.client-certificate-data'],
  ['client-key', 'put the content in user.client-key-data'],
]
const CA_FILE = 'certificate-authority'

function isHttps(server: string): boolean {
  try {
    return new URL(server).protocol === 'https:'
  } catch {
    return false
  }
}

function isLoopback(server: string): boolean {
  const host = new URL(server).hostname
  return (
    host === 'localhost' ||
    host === '[::1]' ||
    host === '0.0.0.0' ||
    /^127\.\d+\.\d+\.\d+$/.test(host)
  )
}

// find returns the entry with this name in a list of {name, ...}.
function find(list: unknown, name: string): Dict | undefined {
  return (Array.isArray(list) ? list : []).filter(isDict).find((e) => e.name === name)
}

function readContext(file: Dict, entry: Dict): KubeContext {
  const name = str(entry.name)
  const ctx = isDict(entry.context) ? entry.context : {}
  const clusterEntry = find(file.clusters, str(ctx.cluster))
  const userEntry = find(file.users, str(ctx.user))
  const cluster = isDict(clusterEntry?.cluster) ? clusterEntry.cluster : {}
  const user = isDict(userEntry?.user) ? userEntry.user : {}
  const server = str(cluster.server)
  const caData = str(cluster['certificate-authority-data'])
  const caPem = fromBase64(caData)
  const errors: string[] = []
  const loginErrors: string[] = []
  const warnings: string[] = []

  if (!clusterEntry) errors.push('The cluster of this context is not in the kubeconfig.')
  if (!userEntry) loginErrors.push('The user of this context is not in the kubeconfig.')
  for (const [field, hint] of USER_FIELDS) {
    if (user[field]) loginErrors.push(`user.${field} is not allowed: ${hint}`)
  }
  if (cluster[CA_FILE]) {
    errors.push(
      `cluster.${CA_FILE} is not allowed: put the content in cluster.certificate-authority-data`,
    )
  }
  if (caData !== '' && caPem === '') {
    errors.push('cluster.certificate-authority-data is not base64.')
  }
  if (clusterEntry && !isHttps(server)) errors.push('cluster.server must start with https://.')

  if (errors.length === 0) {
    if (isLoopback(server)) {
      warnings.push(
        'ArgoCD and runtime-manager cannot reach this address from their pods. Change server in the kubeconfig.',
      )
    }
    if (cluster['insecure-skip-tls-verify'] === true) {
      warnings.push(
        'It turns off the check of the certificate (insecure-skip-tls-verify). ArgoCD still checks it.',
      )
    }
  }

  return {
    name,
    server,
    user: str(ctx.user),
    caPem,
    serverName: str(cluster['tls-server-name']),
    proxyUrl: str(cluster['proxy-url']),
    errors,
    loginErrors,
    warnings,
    payload:
      errors.length + loginErrors.length > 0
        ? ''
        : toBase64(
            // JSON is YAML too, so the server reads it as a kubeconfig.
            JSON.stringify({
              apiVersion: 'v1',
              kind: 'Config',
              'current-context': name,
              contexts: [entry],
              clusters: [clusterEntry],
              users: [userEntry],
            }),
          ),
  }
}

// readKubeconfig reads a kubeconfig in the browser. The server checks it again.
// An error never holds text of the input: it can hold a login.
export function readKubeconfig(text: string): Kubeconfig {
  let file: unknown
  try {
    // parseDocument keeps its errors in a list. With this level it does not
    // log warnings, which can hold text of the input.
    const doc = parseDocument(text, { logLevel: 'error' })
    file = doc.errors.length === 0 ? doc.toJS() : undefined
  } catch {
    file = undefined
  }
  if (!isDict(file)) return { error: 'This is not a kubeconfig.', current: '', contexts: [] }
  const root = file
  const contexts = (Array.isArray(root.contexts) ? root.contexts : [])
    .filter(isDict)
    .filter((c) => str(c.name) !== '')
    .map((c) => readContext(root, c))
  if (contexts.length === 0) return { error: 'It has no context.', current: '', contexts: [] }
  const wanted = str(root['current-context'])
  const current = contexts.some((c) => c.name === wanted) ? wanted : contexts[0]!.name
  return { error: '', current, contexts }
}
