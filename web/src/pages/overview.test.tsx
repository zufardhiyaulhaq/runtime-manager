import { screen, within } from '@testing-library/react'
import { http, HttpResponse } from 'msw'
import { describe, expect, it, vi } from 'vitest'
import { server } from '../test/msw'
import { renderWithProviders, useUser } from '../test/utils'
import Overview from './overview'

vi.mock('../api/redirect', () => ({ redirectToLogin: vi.fn() }))

const summary = {
  clusters: { READY: 4, ONBOARDING: 1 },
  instances: { healthy: 10, degraded: 2, unknown: 1 },
  operations: { running: 3, waiting_approval: 2, failed_24h: 7 },
}
const ops = [
  {
    id: 'op-1',
    kind: 'install',
    cluster: 'c1',
    instance: 'cert-manager',
    state: 'RUNNING',
    created_at: new Date(Date.now() - 120_000).toISOString(),
  },
  {
    id: 'op-2',
    kind: 'update',
    cluster: 'c2',
    instance: 'ingress',
    state: 'FAILED',
    created_at: new Date(Date.now() - 3_600_000).toISOString(),
  },
]
const audit = [
  {
    id: 3,
    at: new Date(Date.now() - 60_000).toISOString(),
    actor: 'user:a@example.com',
    action: 'cluster.onboard',
    object_kind: 'cluster',
    object_key: 'c1',
  },
  {
    id: 2,
    at: new Date(Date.now() - 600_000).toISOString(),
    actor: 'token:ci',
    action: 'addon.update',
    object_kind: 'addon',
    object_key: 'cert-manager',
  },
  {
    id: 1,
    at: new Date(Date.now() - 6_000_000).toISOString(),
    actor: 'token:ci',
    action: 'argocd.create',
    object_kind: 'argocd',
    object_key: 'main',
  },
]

function mock(opts: { ops?: unknown[]; audit?: unknown[]; summary?: unknown } = {}) {
  server.use(
    http.get('/v1/summary', () => HttpResponse.json(opts.summary ?? summary)),
    http.get('/v1/operations', () =>
      HttpResponse.json({ items: opts.ops ?? ops, next_cursor: '' }),
    ),
    http.get('/v1/audit', () => HttpResponse.json({ items: opts.audit ?? audit, next_cursor: '' })),
  )
}

describe('Overview', () => {
  it('shows a stat card for each count in the summary', async () => {
    useUser(['viewer'])
    mock()
    renderWithProviders(<Overview />)
    const clusters = (
      await screen.findByText('Clusters', { selector: 'h2, h3, p, span, div' })
    ).closest('[data-slot="card"]') as HTMLElement
    expect(within(clusters).getByText('5')).toBeInTheDocument()
    expect(within(clusters).getByText('Ready')).toBeInTheDocument()
    expect(within(clusters).getByText('Onboarding')).toBeInTheDocument()

    const instances = screen.getByText('Instances').closest('[data-slot="card"]') as HTMLElement
    expect(within(instances).getByText('13')).toBeInTheDocument()
    expect(within(instances).getByText('Degraded')).toBeInTheDocument()

    const running = screen
      .getByText('Running operations')
      .closest('[data-slot="card"]') as HTMLElement
    expect(within(running).getByText('3')).toBeInTheDocument()
    const waiting = screen
      .getByText('Waiting for approval')
      .closest('[data-slot="card"]') as HTMLElement
    expect(within(waiting).getByText('2')).toBeInTheDocument()
    const failed = screen
      .getByText('Failed in 24 hours')
      .closest('[data-slot="card"]') as HTMLElement
    expect(within(failed).getByText('7')).toBeInTheDocument()
  })

  it('lists recent operations with a link to View all', async () => {
    useUser(['viewer'])
    mock()
    renderWithProviders(<Overview />)
    const section = await screen.findByRole('region', { name: 'Recent operations' })
    expect(await within(section).findByText('cert-manager')).toBeInTheDocument()
    expect(within(section).getByText('Running')).toBeInTheDocument()
    expect(within(section).getByText('Failed')).toBeInTheDocument()
    expect(within(section).getByRole('link', { name: /View all/ })).toHaveAttribute(
      'href',
      '/operations',
    )
    expect(within(section).getByRole('link', { name: /install.*cert-manager/ })).toHaveAttribute(
      'href',
      '/operations/op-1',
    )
  })

  it('lists recent activity and links cluster and addon rows only', async () => {
    useUser(['viewer'])
    mock()
    renderWithProviders(<Overview />)
    const section = await screen.findByRole('region', { name: 'Recent activity' })
    expect(await within(section).findByText('cluster.onboard')).toBeInTheDocument()
    expect(within(section).getByRole('link', { name: /cluster\/c1/ })).toHaveAttribute(
      'href',
      '/clusters/c1',
    )
    expect(within(section).getByRole('link', { name: /addon\/cert-manager/ })).toHaveAttribute(
      'href',
      '/admin/addons/cert-manager',
    )
    expect(within(section).getByText('argocd/main')).toBeInTheDocument()
    expect(within(section).queryByRole('link', { name: /argocd\/main/ })).not.toBeInTheDocument()
  })

  it('shows empty states', async () => {
    useUser(['viewer'])
    mock({
      ops: [],
      audit: [],
      summary: {
        clusters: {},
        instances: {},
        operations: { running: 0, waiting_approval: 0, failed_24h: 0 },
      },
    })
    renderWithProviders(<Overview />)
    expect(await screen.findByText('No operations yet')).toBeInTheDocument()
    expect(screen.getByText('No activity yet')).toBeInTheDocument()
    expect(screen.getAllByText('None')).not.toHaveLength(0)
  })

  it('shows a problem when the summary fails', async () => {
    useUser(['viewer'])
    mock()
    server.use(
      http.get('/v1/summary', () =>
        HttpResponse.json({ title: 'x', status: 500, detail: 'db down' }, { status: 500 }),
      ),
    )
    renderWithProviders(<Overview />)
    expect(await screen.findByText('db down')).toBeInTheDocument()
  })

  it('renders hostile text as text', async () => {
    useUser(['viewer'])
    mock({
      audit: [
        {
          id: 1,
          at: new Date().toISOString(),
          actor: '<script>alert(1)</script>',
          action: 'x',
          object_kind: 'cluster',
          object_key: '"><b>c</b>',
        },
      ],
    })
    const { container } = renderWithProviders(<Overview />)
    expect(await screen.findByText('<script>alert(1)</script>')).toBeInTheDocument()
    expect(container.querySelector('script, b')).toBeNull()
  })
})
