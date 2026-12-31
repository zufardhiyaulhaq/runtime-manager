import { screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { http, HttpResponse } from 'msw'
import { Route, Routes } from 'react-router'
import { describe, expect, it, vi } from 'vitest'
import { server } from '../test/msw'
import { renderWithProviders, useUser, type Role } from '../test/utils'
import Clusters from './clusters'

vi.mock('../api/redirect', () => ({ redirectToLogin: vi.fn() }))

const clusters = [
  {
    name: 'c1',
    state: 'READY',
    env: 'prod',
    provider: 'cloud-a',
    labels: { tier: 'one', team: 'x' },
    inventory: 'main',
  },
  {
    name: 'c2',
    state: 'ONBOARDING',
    env: 'dev',
    provider: 'cloud-b',
    labels: {},
    inventory: 'main',
    inventory_missing: true,
    inventory_note: 'endpoint differs',
  },
  {
    name: 'c3',
    state: 'READY',
    env: 'dev',
    provider: 'cloud-b',
    labels: {},
    inventory: 'builtin',
    origin: 'adopted',
  },
]

type Opts = {
  clusters?: unknown[]
  next?: string
  argocd?: unknown[]
  inventories?: unknown[]
}

function mock(o: Opts = {}) {
  server.use(
    http.get('/v1/clusters', ({ request }) => {
      const query = new URL(request.url).searchParams
      const origin = query.get('origin')
      if (origin) {
        const all = (o.clusters ?? clusters) as { origin?: string }[]
        return HttpResponse.json({ items: all.filter((c) => (c.origin ?? 'onboarded') === origin) })
      }
      const cursor = query.get('cursor')
      if (cursor === 'p2') {
        return HttpResponse.json({ items: [{ name: 'c-late', state: 'READY' }], next_cursor: '' })
      }
      return HttpResponse.json({ items: o.clusters ?? clusters, next_cursor: o.next ?? '' })
    }),
    http.get('/v1/argocd-instances', () =>
      HttpResponse.json({ items: o.argocd ?? [{ name: 'main', url: 'https://argo.example.com' }] }),
    ),
    http.get('/v1/inventories', () =>
      HttpResponse.json({
        items: o.inventories ?? [
          { name: 'main', type: 'http', errors: {}, error: '', revision: '' },
        ],
      }),
    ),
  )
}

// useUser is a test helper, not a hook.
const loginAs = useUser

function show(roles: Role[], opts: Opts = {}) {
  loginAs(roles)
  mock(opts)
  return renderWithProviders(
    <Routes>
      <Route path="/clusters" element={<Clusters />} />
      <Route path="/clusters/:c" element={<p>detail page</p>} />
    </Routes>,
    '/clusters',
  )
}

async function openForm(user: ReturnType<typeof userEvent.setup>) {
  await user.click(await screen.findByRole('button', { name: 'Onboard cluster' }))
  return screen.findByRole('dialog')
}

describe('Clusters list', () => {
  it('shows the columns, flags and note', async () => {
    show(['viewer'])
    const table = await screen.findByRole('table', { name: 'Clusters' })
    const row = within(table).getByRole('link', { name: 'c1' }).closest('tr') as HTMLElement
    expect(within(row).getByRole('link', { name: 'c1' })).toHaveAttribute('href', '/clusters/c1')
    expect(within(row).getByText('Ready')).toBeInTheDocument()
    expect(within(row).getByText('prod')).toBeInTheDocument()
    expect(within(row).getByText('cloud-a')).toBeInTheDocument()
    expect(within(row).getByText('tier=one')).toBeInTheDocument()
    expect(within(row).getByText('team=x')).toBeInTheDocument()
    expect(within(row).getByText('main')).toBeInTheDocument()
    const row2 = within(table).getByRole('link', { name: 'c2' }).closest('tr') as HTMLElement
    expect(within(row2).getByText('Missing from inventory')).toBeInTheDocument()
    expect(within(row2).getByText('endpoint differs')).toBeInTheDocument()
    const row3 = within(table).getByRole('link', { name: 'c3' }).closest('tr') as HTMLElement
    expect(within(row3).getByText('builtin')).toBeInTheDocument()
  })

  it('filters loaded rows and says so', async () => {
    show(['viewer'])
    const user = userEvent.setup()
    await screen.findByRole('link', { name: 'c1' })
    expect(screen.getByText(/rows loaded so far/)).toBeInTheDocument()
    await user.type(screen.getByRole('searchbox'), 'cloud-b')
    expect(screen.queryByRole('link', { name: 'c1' })).not.toBeInTheDocument()
    expect(screen.getByRole('link', { name: 'c2' })).toBeInTheDocument()
  })

  it('marks adopted clusters only', async () => {
    show(['viewer'])
    const c1 = (await screen.findByRole('link', { name: 'c1' })).closest('tr') as HTMLElement
    const c3 = screen.getByRole('link', { name: 'c3' }).closest('tr') as HTMLElement
    expect(within(c3).getByText('Adopted')).toBeInTheDocument()
    expect(within(c1).queryByText('Adopted')).not.toBeInTheDocument()
  })

  it('asks the server for one origin', async () => {
    show(['viewer'])
    const user = userEvent.setup()
    await screen.findByRole('link', { name: 'c1' })
    await user.selectOptions(screen.getByLabelText('Origin'), 'Adopted')
    expect(await screen.findByRole('link', { name: 'c3' })).toBeInTheDocument()
    expect(screen.queryByRole('link', { name: 'c1' })).not.toBeInTheDocument()
    await user.selectOptions(screen.getByLabelText('Origin'), 'All origins')
    expect(await screen.findByRole('link', { name: 'c1' })).toBeInTheDocument()
  })

  it('does not say there are no clusters when no cluster has the origin', async () => {
    show(['viewer'], { clusters: [clusters[0]] })
    const user = userEvent.setup()
    await screen.findByRole('link', { name: 'c1' })
    await user.selectOptions(screen.getByLabelText('Origin'), 'Adopted')
    expect(await screen.findByText('No clusters match')).toBeInTheDocument()
  })

  it('links admins to the adopt page', async () => {
    show(['admin'])
    expect(await screen.findByRole('link', { name: 'Adopt clusters' })).toHaveAttribute(
      'href',
      '/admin/adopt',
    )
  })

  it('hides the adopt link from operators', async () => {
    show(['operator'])
    await screen.findByRole('link', { name: 'c1' })
    expect(screen.queryByRole('link', { name: 'Adopt clusters' })).not.toBeInTheDocument()
  })

  it('loads more with the cursor', async () => {
    show(['viewer'], { next: 'p2' })
    const user = userEvent.setup()
    await screen.findByRole('link', { name: 'c1' })
    await user.click(screen.getByRole('button', { name: 'Load more' }))
    expect(await screen.findByRole('link', { name: 'c-late' })).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Load more' })).not.toBeInTheDocument()
  })

  it('renders hostile text as text', async () => {
    const { container } = show(['viewer'], {
      clusters: [
        {
          name: 'c1',
          state: 'READY',
          env: '<script>alert(1)</script>',
          labels: { '"><b>k</b>': '<i>v</i>' },
          inventory: 'main',
          inventory_note: '<b>note</b>',
        },
      ],
    })
    expect(await screen.findByText('<script>alert(1)</script>')).toBeInTheDocument()
    expect(screen.getByText('<b>note</b>')).toBeInTheDocument()
    expect(container.querySelector('script, b, i')).toBeNull()
  })

  it('shows an empty state for a viewer when there is no ArgoCD instance', async () => {
    show(['viewer'], { argocd: [], clusters: [] })
    expect(await screen.findByText('Add an ArgoCD instance first')).toBeInTheDocument()
    expect(screen.queryByRole('link', { name: /ArgoCD/ })).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Onboard cluster' })).not.toBeInTheDocument()
  })

  it('links admins to the ArgoCD page from the empty state', async () => {
    show(['admin'], { argocd: [], clusters: [] })
    expect(await screen.findByText('Add an ArgoCD instance first')).toBeInTheDocument()
    expect(screen.getByRole('link', { name: 'Add an ArgoCD instance' })).toHaveAttribute(
      'href',
      '/admin/argocd',
    )
  })

  it('hides the Onboard button from viewers', async () => {
    show(['viewer'])
    await screen.findByRole('link', { name: 'c1' })
    expect(screen.queryByRole('button', { name: 'Onboard cluster' })).not.toBeInTheDocument()
  })

  it('hides the Onboard button from operators', async () => {
    show(['operator'])
    await screen.findByRole('link', { name: 'c1' })
    expect(screen.queryByRole('button', { name: 'Onboard cluster' })).not.toBeInTheDocument()
  })
})

describe('Onboard dialog', () => {
  it('onboards from an inventory with name and inventory only', async () => {
    show(['admin'])
    let body: Record<string, unknown> | undefined
    server.use(
      http.post('/v1/clusters', async ({ request }) => {
        body = (await request.json()) as Record<string, unknown>
        return HttpResponse.json(
          { name: 'new-c', state: 'ONBOARDING', auto_installs: [] },
          { status: 201 },
        )
      }),
    )
    const user = userEvent.setup()
    const dialog = await openForm(user)
    await user.type(within(dialog).getByLabelText('Name'), 'new-c')
    await user.selectOptions(within(dialog).getByLabelText('Inventory'), 'main')
    await user.selectOptions(within(dialog).getByLabelText('ArgoCD instance'), 'main')
    await user.click(within(dialog).getByRole('button', { name: 'Advanced' }))
    await user.type(within(dialog).getByLabelText('Kubeconfig ref'), 'k8s-secret://ns/kube/config')
    await user.click(within(dialog).getByRole('button', { name: 'Onboard' }))
    expect(await screen.findByText('detail page')).toBeInTheDocument()
    expect(body).toEqual({
      name: 'new-c',
      inventory: 'main',
      argocd_instance: 'main',
      auth: { strategy: 'serviceaccount-token' },
      access: { kubeconfig_ref: 'k8s-secret://ns/kube/config' },
    })
  })

  it('onboards by hand with env, provider, labels and endpoint', async () => {
    show(['admin'])
    let body: Record<string, unknown> | undefined
    server.use(
      http.post('/v1/clusters', async ({ request }) => {
        body = (await request.json()) as Record<string, unknown>
        return HttpResponse.json(
          { name: 'hand', state: 'ONBOARDING', auto_installs: [] },
          { status: 201 },
        )
      }),
    )
    const user = userEvent.setup()
    const dialog = await openForm(user)
    await user.selectOptions(within(dialog).getByLabelText('Inventory'), 'builtin')
    await user.type(within(dialog).getByLabelText('Name'), 'hand')
    await user.selectOptions(within(dialog).getByLabelText('ArgoCD instance'), 'main')
    await user.type(within(dialog).getByLabelText('Environment'), 'dev')
    await user.type(within(dialog).getByLabelText('Provider'), 'cloud-a')
    await user.click(within(dialog).getByRole('button', { name: 'Add label' }))
    await user.type(within(dialog).getByLabelText('Label key 1'), 'tier')
    await user.type(within(dialog).getByLabelText('Label value 1'), 'one')
    await user.click(within(dialog).getByRole('button', { name: 'Advanced' }))
    await user.type(within(dialog).getByLabelText('Server for ArgoCD'), 'https://k.example.com')
    await user.type(within(dialog).getByLabelText('Kubeconfig ref'), 'k8s-secret://ns/kube/config')
    await user.click(within(dialog).getByRole('button', { name: 'Onboard' }))
    await screen.findByText('detail page')
    expect(body).toEqual({
      name: 'hand',
      inventory: 'builtin',
      argocd_instance: 'main',
      env: 'dev',
      provider: 'cloud-a',
      labels: { tier: 'one' },
      argocd_endpoint: { server: 'https://k.example.com' },
      auth: { strategy: 'serviceaccount-token' },
      access: { kubeconfig_ref: 'k8s-secret://ns/kube/config' },
    })
  })

  it('sends token_ref for provided-token', async () => {
    show(['admin'])
    let body: Record<string, unknown> | undefined
    server.use(
      http.post('/v1/clusters', async ({ request }) => {
        body = (await request.json()) as Record<string, unknown>
        return HttpResponse.json(
          { name: 'p', state: 'ONBOARDING', auto_installs: [] },
          { status: 201 },
        )
      }),
    )
    const user = userEvent.setup()
    const dialog = await openForm(user)
    await user.type(within(dialog).getByLabelText('Name'), 'p')
    await user.selectOptions(within(dialog).getByLabelText('Inventory'), 'main')
    await user.selectOptions(within(dialog).getByLabelText('ArgoCD instance'), 'main')
    await user.click(within(dialog).getByRole('button', { name: 'Advanced' }))
    await user.selectOptions(within(dialog).getByLabelText('Login'), 'provided-token')
    await user.type(within(dialog).getByLabelText('Token ref'), 'k8s-secret://ns/t/token')
    await user.click(within(dialog).getByRole('button', { name: 'Onboard' }))
    await screen.findByText('detail page')
    expect(body).toEqual({
      name: 'p',
      inventory: 'main',
      argocd_instance: 'main',
      auth: { strategy: 'provided-token', config: { token_ref: 'k8s-secret://ns/t/token' } },
    })
  })

  it('hints a bad name and shows a server 422 detail', async () => {
    show(['admin'])
    server.use(
      http.post('/v1/clusters', () =>
        HttpResponse.json(
          { title: 'x', status: 422, detail: 'inventory does not know c' },
          { status: 422 },
        ),
      ),
    )
    const user = userEvent.setup()
    const dialog = await openForm(user)
    await user.type(within(dialog).getByLabelText('Name'), 'Bad_Name')
    expect(within(dialog).getByText(/lowercase letters, digits and dashes/i)).toBeInTheDocument()
    await user.clear(within(dialog).getByLabelText('Name'))
    await user.type(within(dialog).getByLabelText('Name'), 'good')
    expect(
      within(dialog).queryByText(/lowercase letters, digits and dashes/i),
    ).not.toBeInTheDocument()
    await user.selectOptions(within(dialog).getByLabelText('Inventory'), 'main')
    await user.selectOptions(within(dialog).getByLabelText('ArgoCD instance'), 'main')
    await user.click(within(dialog).getByRole('button', { name: 'Advanced' }))
    await user.type(within(dialog).getByLabelText('Kubeconfig ref'), 'k8s-secret://a/b/c')
    await user.click(within(dialog).getByRole('button', { name: 'Onboard' }))
    expect(await within(dialog).findByText('inventory does not know c')).toBeInTheDocument()
    await waitFor(() => expect(screen.queryByText('detail page')).not.toBeInTheDocument())
  })
})

// kubeconfig has 2 contexts, so a test can see that only one is sent.
function kubeconfig(cluster: Record<string, unknown> = {}, server = 'https://k.example.com:6443') {
  return JSON.stringify({
    'current-context': 'a',
    contexts: [
      { name: 'a', context: { cluster: 'a', user: 'admin' } },
      { name: 'b', context: { cluster: 'b', user: 'other' } },
    ],
    clusters: [
      {
        name: 'a',
        cluster: { server, 'certificate-authority-data': btoa('PEM-A'), ...cluster },
      },
      { name: 'b', cluster: { server: 'https://b.example.com' } },
    ],
    users: [
      { name: 'admin', user: { token: 'MARK-TOKEN' } },
      { name: 'other', user: { token: 'OTHER-TOKEN' } },
    ],
  })
}

type Body = Record<string, unknown> & { access?: { kubeconfig?: string } }

describe('Onboard from a kubeconfig', () => {
  // start opens the form with no inventory configured, and keeps each body.
  async function start(answers: (() => Response)[] = []) {
    const { client } = show(['admin'], { inventories: [] })
    const bodies: Body[] = []
    server.use(
      http.post('/v1/clusters', async ({ request }) => {
        bodies.push((await request.json()) as Body)
        const answer = answers[bodies.length - 1]
        return answer
          ? answer()
          : HttpResponse.json({ name: 'k', state: 'READY', auto_installs: [] }, { status: 201 })
      }),
    )
    const user = userEvent.setup()
    const dialog = within(await openForm(user))
    const paste = async (text: string) => {
      await user.clear(dialog.getByLabelText('Kubeconfig'))
      await user.click(dialog.getByLabelText('Kubeconfig'))
      await user.paste(text)
    }
    const onboard = () => user.click(dialog.getByRole('button', { name: 'Onboard' }))
    const advanced = () => user.click(dialog.getByRole('button', { name: 'Advanced' }))
    return { user, dialog, bodies, client, paste, onboard, advanced }
  }

  it('needs only the kubeconfig and a name', async () => {
    const t = await start()
    expect(t.dialog.queryByLabelText('Inventory')).not.toBeInTheDocument()
    expect(t.dialog.queryByLabelText('Kubeconfig ref')).not.toBeInTheDocument()
    await t.paste(kubeconfig())
    await t.user.type(t.dialog.getByLabelText('Name'), 'k')
    await t.onboard()
    await screen.findByText('detail page')
    const sent = atob(t.bodies[0]!.access!.kubeconfig!)
    expect(sent).toContain('MARK-TOKEN')
    expect(sent).not.toContain('OTHER-TOKEN')
    expect(t.bodies[0]).toEqual({
      name: 'k',
      inventory: 'builtin',
      argocd_instance: 'main',
      auth: { strategy: 'serviceaccount-token' },
      access: { kubeconfig: t.bodies[0]!.access!.kubeconfig },
      argocd_endpoint: { server: 'https://k.example.com:6443', ca_data: btoa('PEM-A') },
    })
  })

  it('takes the server name and the proxy from the kubeconfig', async () => {
    const t = await start()
    await t.paste(kubeconfig({ 'tls-server-name': 'k8s.local', 'proxy-url': 'http://p:3128' }))
    await t.user.type(t.dialog.getByLabelText('Name'), 'k')
    await t.onboard()
    await screen.findByText('detail page')
    expect(t.bodies[0]!.argocd_endpoint).toEqual({
      server: 'https://k.example.com:6443',
      ca_data: btoa('PEM-A'),
      server_name: 'k8s.local',
      proxy_url: 'http://p:3128',
    })
  })

  it('keeps a server that the user edited after another paste', async () => {
    const t = await start()
    await t.paste(kubeconfig())
    await t.user.type(t.dialog.getByLabelText('Name'), 'k')
    await t.advanced()
    const box = t.dialog.getByLabelText('Server for ArgoCD')
    expect(box).toHaveValue('https://k.example.com:6443')
    await t.user.clear(box)
    await t.user.type(box, 'https://inside.example.com')
    await t.paste(kubeconfig({ 'certificate-authority-data': btoa('PEM-NEW') }, 'https://new:6443'))
    await t.onboard()
    await screen.findByText('detail page')
    expect(t.bodies[0]!.argocd_endpoint).toEqual({
      server: 'https://inside.example.com',
      ca_data: btoa('PEM-NEW'),
    })
  })

  it('uses a CA ref in place of the CA of the kubeconfig', async () => {
    const t = await start()
    await t.paste(kubeconfig())
    await t.user.type(t.dialog.getByLabelText('Name'), 'k')
    await t.advanced()
    await t.user.type(t.dialog.getByLabelText('CA ref'), 'k8s-secret://ns/ca/ca.crt')
    await t.onboard()
    await screen.findByText('detail page')
    expect(t.bodies[0]!.argocd_endpoint).toEqual({
      server: 'https://k.example.com:6443',
      ca_ref: 'k8s-secret://ns/ca/ca.crt',
    })
  })

  it('sends a pasted token, and does not send the kubeconfig with it', async () => {
    const t = await start()
    await t.paste(kubeconfig())
    await t.user.type(t.dialog.getByLabelText('Name'), 'k')
    await t.advanced()
    await t.user.selectOptions(t.dialog.getByLabelText('Login'), 'provided-token')
    const token = t.dialog.getByLabelText('Token')
    expect(token).toHaveAttribute('type', 'password')
    await t.user.type(token, 'PASTED')
    await t.onboard()
    await screen.findByText('detail page')
    expect(t.bodies[0]).toEqual({
      name: 'k',
      inventory: 'builtin',
      argocd_instance: 'main',
      auth: { strategy: 'provided-token', material: { token: 'PASTED' } },
      argocd_endpoint: { server: 'https://k.example.com:6443', ca_data: btoa('PEM-A') },
    })
  })

  it('takes the server and CA of a kubeconfig with exec for the Token login', async () => {
    const t = await start()
    await t.paste(kubeconfig().replace('"token":"MARK-TOKEN"', '"exec":{"command":"x"}'))
    await t.user.type(t.dialog.getByLabelText('Name'), 'k')
    expect(t.dialog.getByRole('alert')).toHaveTextContent('user.exec is not allowed')
    expect(t.dialog.getByRole('button', { name: 'Onboard' })).toBeDisabled()
    expect(t.dialog.getByText(/Login: Token/)).toBeInTheDocument()
    await t.advanced()
    await t.user.selectOptions(t.dialog.getByLabelText('Login'), 'provided-token')
    expect(t.dialog.queryByRole('alert')).not.toBeInTheDocument()
    await t.user.type(t.dialog.getByLabelText('Token'), 'PASTED')
    await t.onboard()
    await screen.findByText('detail page')
    expect(t.bodies[0]).toEqual({
      name: 'k',
      inventory: 'builtin',
      argocd_instance: 'main',
      auth: { strategy: 'provided-token', material: { token: 'PASTED' } },
      argocd_endpoint: { server: 'https://k.example.com:6443', ca_data: btoa('PEM-A') },
    })
  })

  it('refuses pasted text and a ref for the same thing', async () => {
    const t = await start()
    await t.paste(kubeconfig())
    await t.advanced()
    const both = 'Use the pasted text or the ref, not both.'
    await t.user.type(t.dialog.getByLabelText('Kubeconfig ref'), 'k8s-secret://a/b/c')
    expect(t.dialog.getByText(both)).toBeInTheDocument()
    expect(t.dialog.getByRole('button', { name: 'Onboard' })).toBeDisabled()
    await t.user.clear(t.dialog.getByLabelText('Kubeconfig ref'))
    expect(t.dialog.queryByText(both)).not.toBeInTheDocument()

    await t.user.type(t.dialog.getByLabelText('CA certificate (PEM)'), 'X')
    await t.user.type(t.dialog.getByLabelText('CA ref'), 'k8s-secret://a/b/c')
    expect(t.dialog.getByText(both)).toBeInTheDocument()
    await t.user.clear(t.dialog.getByLabelText('CA ref'))

    await t.user.selectOptions(t.dialog.getByLabelText('Login'), 'provided-token')
    await t.user.type(t.dialog.getByLabelText('Token'), 'x')
    await t.user.type(t.dialog.getByLabelText('Token ref'), 'k8s-secret://a/b/c')
    expect(t.dialog.getByText(both)).toBeInTheDocument()
    expect(t.dialog.getByRole('button', { name: 'Onboard' })).toBeDisabled()
  })

  it('does not send a kubeconfig that it cannot use', async () => {
    const t = await start()
    await t.paste(kubeconfig({}, 'http://k.example.com'))
    expect(t.dialog.getByRole('alert')).toHaveTextContent('must start with https://')
    expect(t.dialog.getByRole('button', { name: 'Onboard' })).toBeDisabled()
  })

  it('keeps the text after an error, so a second try works', async () => {
    const refused = () =>
      HttpResponse.json(
        { title: 'x', status: 502, detail: 'cluster login: no route' },
        { status: 502 },
      )
    const t = await start([refused])
    await t.paste(kubeconfig())
    await t.user.type(t.dialog.getByLabelText('Name'), 'k')
    await t.onboard()
    expect(await t.dialog.findByText('cluster login: no route')).toBeInTheDocument()
    await t.onboard()
    await screen.findByText('detail page')
    expect(t.bodies[1]).toEqual(t.bodies[0])
  })

  it('leaves the login in no cache, storage or URL', async () => {
    const refused = () =>
      HttpResponse.json({ title: 'x', status: 422, detail: 'refused' }, { status: 422 })
    const t = await start([refused])
    const traces = () =>
      JSON.stringify([
        t.client
          .getMutationCache()
          .getAll()
          .map((m) => m.state),
        t.client
          .getQueryCache()
          .getAll()
          .map((q) => [q.queryKey, q.state]),
        { ...sessionStorage },
        { ...localStorage },
        window.location.href,
      ])
    const clean = () => {
      expect(traces()).not.toContain('MARK-TOKEN')
      expect(traces()).not.toContain(t.bodies[0]!.access!.kubeconfig)
    }
    await t.paste(kubeconfig())
    await t.user.type(t.dialog.getByLabelText('Name'), 'k')
    await t.onboard()
    await t.dialog.findByText('refused')
    clean()
    await t.onboard()
    await screen.findByText('detail page')
    clean()
  })

  it('forgets the text when the dialog closes', async () => {
    const t = await start()
    await t.paste(kubeconfig())
    await t.user.click(t.dialog.getByRole('button', { name: 'Cancel' }))
    const again = within(await openForm(t.user))
    expect(again.getByLabelText('Kubeconfig')).toHaveValue('')
  })
})

it('onboards from an inventory with a pasted kubeconfig and no endpoint', async () => {
  show(['admin'])
  let body: Body | undefined
  server.use(
    http.post('/v1/clusters', async ({ request }) => {
      body = (await request.json()) as Body
      return HttpResponse.json({ name: 'k', state: 'READY', auto_installs: [] }, { status: 201 })
    }),
  )
  const user = userEvent.setup()
  const dialog = within(await openForm(user))
  await user.click(dialog.getByLabelText('Kubeconfig'))
  await user.paste(kubeconfig())
  await user.type(dialog.getByLabelText('Name'), 'k')
  await user.click(dialog.getByRole('button', { name: 'Onboard' }))
  await screen.findByText('detail page')
  expect(Object.keys(body!).sort()).toEqual([
    'access',
    'argocd_instance',
    'auth',
    'inventory',
    'name',
  ])
  expect(atob(body!.access!.kubeconfig!)).toContain('MARK-TOKEN')
})
