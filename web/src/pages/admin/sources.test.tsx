import { screen, within } from '@testing-library/react'
import { http, HttpResponse } from 'msw'
import { describe, expect, it, vi } from 'vitest'
import { server } from '../../test/msw'
import { renderWithProviders, useUser } from '../../test/utils'
import Sources from './sources'

vi.mock('../../api/redirect', () => ({ redirectToLogin: vi.fn() }))

// useUser is a test helper, not a hook.
const loginAs = useUser

const inventory = {
  name: 'main-inv',
  type: 'http',
  revision: '',
  error: 'dial tcp: refused',
  errors: { 'cluster-a': 'bad endpoint' },
  last_attempt_at: '2026-12-01T10:00:00Z',
  last_success_at: '2026-11-30T10:00:00Z',
}
const source = {
  name: 'git-main',
  type: 'git',
  revision: 'abc1234def5678',
  error: '',
  errors: { cert: '<b>broken file</b>' },
  last_attempt_at: '2026-12-01T10:00:00Z',
  last_success_at: null,
}

function show(inv: unknown[] = [inventory], src: unknown[] = [source]) {
  loginAs(['viewer'])
  server.use(
    http.get('/v1/inventories', () => HttpResponse.json({ items: inv })),
    http.get('/v1/catalog-sources', () => HttpResponse.json({ items: src })),
  )
  return renderWithProviders(<Sources />, '/admin/sources')
}

describe('Sources page', () => {
  it('shows each inventory with its error and per-cluster errors', async () => {
    show()
    const table = await screen.findByRole('table', { name: 'Inventories' })
    const r = within(table).getByRole('row', { name: /main-inv/ })
    expect(within(r).getByText('http')).toBeInTheDocument()
    expect(within(r).getByText('dial tcp: refused')).toBeInTheDocument()
    expect(within(r).getByText('cluster-a')).toBeInTheDocument()
    expect(within(r).getByText('bad endpoint')).toBeInTheDocument()
  })

  it('shows each catalog source with revision, last success and per-addon errors', async () => {
    const { container } = show()
    const table = await screen.findByRole('table', { name: 'Catalog sources' })
    const r = within(table).getByRole('row', { name: /git-main/ })
    expect(within(r).getByText('abc1234')).toBeInTheDocument()
    expect(within(r).getByText('never')).toBeInTheDocument()
    expect(within(r).getByText('cert')).toBeInTheDocument()
    expect(within(r).getByText('<b>broken file</b>')).toBeInTheDocument()
    expect(container.querySelector('b')).toBeNull()
  })

  it('shows the whole revision of a source that is not git', async () => {
    show([], [{ ...source, name: 'cat-a', type: 'http', revision: '2026-12-15.3' }])
    const table = await screen.findByRole('table', { name: 'Catalog sources' })
    expect(within(table).getByText('http')).toBeInTheDocument()
    expect(within(table).getByText('2026-12-15.3')).toBeInTheDocument()
  })

  it('shows OK for a source with no error', async () => {
    show([], [{ ...source, errors: {}, last_success_at: '2026-12-01T10:00:00Z' }])
    const table = await screen.findByRole('table', { name: 'Catalog sources' })
    expect(within(table).getByText('OK')).toBeInTheDocument()
    expect(await screen.findByText('No inventories are configured')).toBeInTheDocument()
  })

  it('shows the problem when a list fails', async () => {
    loginAs(['viewer'])
    server.use(
      http.get('/v1/inventories', () =>
        HttpResponse.json({ title: 'x', status: 500, detail: 'boom' }, { status: 500 }),
      ),
      http.get('/v1/catalog-sources', () => HttpResponse.json({ items: [] })),
    )
    renderWithProviders(<Sources />, '/admin/sources')
    expect(await screen.findByText('boom')).toBeInTheDocument()
  })
})
