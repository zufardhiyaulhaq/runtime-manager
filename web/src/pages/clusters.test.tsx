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
    await user.type(within(dialog).getByLabelText('API server URL'), 'https://k.example.com')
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

  it('offers only ref fields and the provided-token strategy', async () => {
    show(['admin'])
    const user = userEvent.setup()
    const dialog = await openForm(user)
    expect(within(dialog).queryByRole('textbox', { name: /kubeconfig$/i })).not.toBeInTheDocument()
    expect(dialog.querySelector('textarea')).toBeNull()
    expect(dialog.querySelector('input[type="password"]')).toBeNull()
    expect(
      within(dialog).getByText(
        'Pasting a kubeconfig, token or key is only possible through the API. The UI takes credential refs only.',
      ),
    ).toBeInTheDocument()
    const strategy = within(dialog).getByLabelText('Auth strategy')
    expect(
      within(strategy)
        .getAllByRole('option')
        .map((o) => o.textContent),
    ).toEqual(['serviceaccount-token', 'provided-token'])
    await user.selectOptions(strategy, 'provided-token')
    expect(within(dialog).getByLabelText('Token ref')).toBeInTheDocument()
    expect(within(dialog).queryByLabelText('Kubeconfig ref')).not.toBeInTheDocument()
    expect(dialog.querySelector('textarea')).toBeNull()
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
    await user.selectOptions(within(dialog).getByLabelText('Auth strategy'), 'provided-token')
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
    await user.type(within(dialog).getByLabelText('Kubeconfig ref'), 'k8s-secret://a/b/c')
    await user.click(within(dialog).getByRole('button', { name: 'Onboard' }))
    expect(await within(dialog).findByText('inventory does not know c')).toBeInTheDocument()
    await waitFor(() => expect(screen.queryByText('detail page')).not.toBeInTheDocument())
  })
})
