import { act, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { http, HttpResponse } from 'msw'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { server } from '../../test/msw'
import { renderWithProviders, useUser, type Role } from '../../test/utils'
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

function show(inv: unknown[] = [inventory], src: unknown[] = [source], roles: Role[] = ['viewer']) {
  loginAs(roles)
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

describe('Sync now', () => {
  afterEach(() => vi.useRealTimers())

  // start counts the reads. The source has a new attempt after `after` reads.
  function start(after: number) {
    vi.useFakeTimers({ shouldAdvanceTime: true })
    let reads = 0
    let asked = 0
    show([inventory], [source], ['admin'])
    server.use(
      http.get('/v1/catalog-sources', () => {
        reads++
        const last_attempt_at = reads > after ? '2026-12-02T10:00:00Z' : source.last_attempt_at
        return HttpResponse.json({ items: [{ ...source, last_attempt_at }] })
      }),
      http.post('/v1/catalog-sources/git-main\\:sync', () => {
        asked++
        return new HttpResponse(null, { status: 202 })
      }),
    )
    const user = userEvent.setup({ advanceTimers: (ms) => vi.advanceTimersByTime(ms) })
    return { user, asked: () => asked }
  }
  const pass = (ms: number) => act(() => vi.advanceTimersByTimeAsync(ms))

  it('asks for a sync, and ends when the source has a new attempt', async () => {
    const t = start(2)
    await t.user.click(await screen.findByRole('button', { name: 'Sync now git-main' }))
    expect(await screen.findByText('Sync asked')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Sync now git-main' })).toBeDisabled()
    expect(t.asked()).toBe(1)
    await pass(5_500)
    expect(screen.getByText('Sync asked')).toBeInTheDocument()
    await pass(5_500)
    expect(screen.queryByText('Sync asked')).not.toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Sync now git-main' })).toBeEnabled()
  })

  it('stops waiting after a minute', async () => {
    const t = start(1000)
    await t.user.click(await screen.findByRole('button', { name: 'Sync now git-main' }))
    await screen.findByText('Sync asked')
    await pass(61_000)
    expect(screen.queryByText('Sync asked')).not.toBeInTheDocument()
  })

  it('reads fast until the last of 2 sources is done', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true })
    let reads = 0
    const fresh = '2026-12-02T10:00:00Z'
    show([inventory], [source], ['admin'])
    server.use(
      http.get('/v1/catalog-sources', () => {
        reads++
        // git-main is done at read 3, git-two at read 4.
        return HttpResponse.json({
          items: [
            { ...source, last_attempt_at: reads > 2 ? fresh : source.last_attempt_at },
            {
              ...source,
              name: 'git-two',
              last_attempt_at: reads > 3 ? fresh : source.last_attempt_at,
            },
          ],
        })
      }),
      http.post(/:sync$/, () => new HttpResponse(null, { status: 202 })),
    )
    const user = userEvent.setup({ advanceTimers: (ms) => vi.advanceTimersByTime(ms) })
    await user.click(await screen.findByRole('button', { name: 'Sync now git-main' }))
    await user.click(screen.getByRole('button', { name: 'Sync now git-two' }))
    await waitFor(() => expect(screen.getAllByText('Sync asked')).toHaveLength(2))
    while (reads < 3) await pass(1_000)
    await waitFor(() => expect(screen.getAllByText('Sync asked')).toHaveLength(1))
    await pass(5_500)
    expect(screen.queryByText('Sync asked')).not.toBeInTheDocument()
  })

  it('shows why it failed', async () => {
    const t = start(1000)
    server.use(
      http.post('/v1/catalog-sources/git-main\\:sync', () =>
        HttpResponse.json({ title: 'x', status: 404, detail: 'no such source' }, { status: 404 }),
      ),
    )
    await t.user.click(await screen.findByRole('button', { name: 'Sync now git-main' }))
    expect(await screen.findByText('no such source')).toBeInTheDocument()
  })

  it('is for admins only, and not on inventories', async () => {
    show([inventory], [source], ['operator'])
    await screen.findByRole('table', { name: 'Catalog sources' })
    expect(screen.queryByRole('button', { name: /Sync/ })).not.toBeInTheDocument()
  })
})
