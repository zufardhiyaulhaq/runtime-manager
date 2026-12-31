import { parse } from 'yaml'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { fromBase64, readKubeconfig, toBase64 } from './kubeconfig'

const PEM = '-----BEGIN CERTIFICATE-----\nabc\n-----END CERTIFICATE-----\n'

type Entry = Record<string, unknown>

function config(cluster: Entry = {}, user: Entry = { token: 'tok-one' }) {
  return JSON.stringify({
    apiVersion: 'v1',
    kind: 'Config',
    'current-context': 'one',
    contexts: [{ name: 'one', context: { cluster: 'c-one', user: 'u-one' } }],
    clusters: [
      {
        name: 'c-one',
        cluster: {
          server: 'https://10.0.0.5:6443',
          'certificate-authority-data': toBase64(PEM),
          ...cluster,
        },
      },
    ],
    users: [{ name: 'u-one', user }],
  })
}

const only = (text: string) => {
  const k = readKubeconfig(text)
  expect(k.error).toBe('')
  expect(k.contexts).toHaveLength(1)
  return k.contexts[0]!
}

describe('readKubeconfig', () => {
  it('reads the server, the CA and the user of a context', () => {
    const c = only(config({ 'tls-server-name': 'k8s.example.com', 'proxy-url': 'http://p:3128' }))
    expect(c).toMatchObject({
      name: 'one',
      server: 'https://10.0.0.5:6443',
      user: 'u-one',
      caPem: PEM,
      serverName: 'k8s.example.com',
      proxyUrl: 'http://p:3128',
      errors: [],
      warnings: [],
    })
  })

  it.each([
    ['bad YAML', 'a: [SECRET-MARK\nb: }'],
    ['a string', 'SECRET-MARK'],
    ['a list', '- SECRET-MARK'],
  ])('refuses %s and does not quote it', (_n, text) => {
    const k = readKubeconfig(text)
    expect(k.error).toBe('This is not a kubeconfig.')
    expect(k.contexts).toEqual([])
  })

  it('refuses a kubeconfig with no context', () => {
    expect(readKubeconfig('apiVersion: v1\nkind: Config\n').error).toBe('It has no context.')
  })

  it('gives an error only to the context that is broken', () => {
    const k = parse(config()) as { contexts: Entry[] }
    k.contexts.push({ name: 'two', context: { cluster: 'gone', user: 'u-one' } })
    k.contexts.push({ name: 'three', context: { cluster: 'c-one', user: 'gone' } })
    const out = readKubeconfig(JSON.stringify(k))
    expect(out.contexts.map((c) => [c.errors, c.loginErrors])).toEqual([
      [[], []],
      [['The cluster of this context is not in the kubeconfig.'], []],
      [[], ['The user of this context is not in the kubeconfig.']],
    ])
    expect(out.contexts[1]!.payload).toBe('')
  })

  const token = 'use a kubeconfig with a token or with client-certificate-data'
  it.each([
    ['exec', { command: 'x' }, `user.exec is not allowed: ${token}`],
    ['auth-provider', { name: 'x' }, `user.auth-provider is not allowed: ${token}`],
    ['tokenFile', '/t', 'user.tokenFile is not allowed: put the token in user.token'],
    [
      'client-certificate',
      '/c',
      'user.client-certificate is not allowed: put the content in user.client-certificate-data',
    ],
    ['client-key', '/k', 'user.client-key is not allowed: put the content in user.client-key-data'],
  ])('refuses user.%s', (field, value, message) => {
    const c = only(config({}, { [field]: value }))
    expect(c.errors).toEqual([])
    expect(c.loginErrors).toEqual([message])
    expect(c.server).toBe('https://10.0.0.5:6443')
    expect(c.caPem).toBe(PEM)
    expect(c.payload).toBe('')
  })

  it('refuses a CA file', () => {
    expect(only(config({ 'certificate-authority': '/ca' })).errors).toEqual([
      'cluster.certificate-authority is not allowed: put the content in cluster.certificate-authority-data',
    ])
  })

  it.each(['http://10.0.0.5:6443', '', 'k8s:6443'])('refuses the server %j', (server) => {
    expect(only(config({ server })).errors).toEqual(['cluster.server must start with https://.'])
  })

  it.each(['localhost', '127.0.0.1', '127.1.2.3', '[::1]', '0.0.0.0'])(
    'warns about the server %s',
    (host) => {
      const c = only(config({ server: `https://${host}:6443` }))
      expect(c.errors).toEqual([])
      expect(c.warnings).toHaveLength(1)
      expect(c.warnings[0]).toMatch(/cannot reach this address/)
    },
  )

  it('does not warn about a host that only looks like a loopback', () => {
    expect(only(config({ server: 'https://127.example.com' })).warnings).toEqual([])
  })

  it.each([
    ['with a CA', {}],
    ['without a CA', { 'certificate-authority-data': undefined }],
  ])('warns about insecure-skip-tls-verify %s', (_n, cluster) => {
    const c = only(config({ ...cluster, 'insecure-skip-tls-verify': true }))
    expect(c.errors).toEqual([])
    expect(c.warnings).toEqual([
      'It turns off the check of the certificate (insecure-skip-tls-verify). ArgoCD still checks it.',
    ])
  })

  it('refuses a CA that is not base64', () => {
    const c = only(config({ 'certificate-authority-data': '-----BEGIN' }))
    expect(c.errors).toEqual(['cluster.certificate-authority-data is not base64.'])
    expect(c.payload).toBe('')
  })

  it('makes a payload with the chosen context only', () => {
    const k = parse(config()) as { contexts: Entry[]; clusters: Entry[]; users: Entry[] }
    k.contexts.push({ name: 'two', context: { cluster: 'c-two', user: 'u-two', namespace: 'n' } })
    k.clusters.push({ name: 'c-two', cluster: { server: 'https://two.example.com' } })
    k.users.push({ name: 'u-two', user: { token: 'tok-two' } })
    const out = readKubeconfig(JSON.stringify(k))
    expect(out.current).toBe('one')
    const text = fromBase64(out.contexts[1]!.payload)
    const sent = parse(text) as Record<string, unknown[]>
    expect(sent['current-context']).toBe('two')
    expect([sent.contexts, sent.clusters, sent.users].map((l) => l?.length)).toEqual([1, 1, 1])
    expect(text).toContain('tok-two')
    expect(text).not.toContain('tok-one')
  })

  it('falls back to the first context when current-context is missing or unknown', () => {
    expect(readKubeconfig(config().replace('"current-context":"one"', '"x":"y"')).current).toBe(
      'one',
    )
    expect(readKubeconfig(config().replace(':"one","contexts"', ':"no","contexts"')).current).toBe(
      'one',
    )
  })
})

describe('base64', () => {
  it('keeps text that is not ASCII', () => {
    expect(fromBase64(toBase64('käse 日本'))).toBe('käse 日本')
  })
  it('gives an empty text for bad base64', () => {
    expect(fromBase64('***')).toBe('')
  })
})

describe('the console', () => {
  afterEach(() => vi.restoreAllMocks())

  it('gets no text of the kubeconfig', () => {
    const calls: unknown[][] = []
    for (const m of ['log', 'info', 'warn', 'error', 'debug'] as const) {
      vi.spyOn(console, m).mockImplementation((...a: unknown[]) => void calls.push(a))
    }
    // The parser warns through this in Node, and through the console in a browser.
    const { process } = globalThis as unknown as { process: { emitWarning: () => void } }
    vi.spyOn(process, 'emitWarning').mockImplementation((...a: unknown[]) => void calls.push(a))
    readKubeconfig('users:\n- name: a\n  user:\n    token: {{ MARK-TOKEN }}\n')
    readKubeconfig('users: [MARK-TOKEN')
    expect(calls).toEqual([])
  })
})
