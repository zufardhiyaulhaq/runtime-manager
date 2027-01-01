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
  managed_in: 'config',
  url: 'https://cmdb.example.com/rm',
  interval_seconds: 3600,
  has_token: false,
  hidden: false,
  clusters: 2,
}
const source = {
  name: 'git-main',
  type: 'git',
  revision: 'abc1234def5678',
  error: '',
  errors: { cert: '<b>broken file</b>' },
  last_attempt_at: '2026-12-01T10:00:00Z',
  last_success_at: null,
  managed_in: 'config',
  url: 'https://git.example.com/main.git',
  branch: 'main',
  path: '',
  interval_seconds: 300,
  has_token: false,
  hidden: false,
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
    expect(await screen.findByText('No inventories')).toBeInTheDocument()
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

describe('Catalog sources of the UI', () => {
  const ui = { ...source, name: 'platform', managed_in: 'api', url: 'https://c.example.com' }
  const table = () => screen.findByRole('table', { name: 'Catalog sources' })
  const buttons = (r: HTMLElement) =>
    within(r)
      .queryAllByRole('button')
      .map((b) => b.getAttribute('aria-label'))

  it('gives each kind of source its own actions', async () => {
    const hidden = { ...ui, name: 'git-main', hidden: true, url: 'https://hidden.example.com' }
    show([], [source, hidden, ui], ['admin'])
    const rows = within(await table())
      .getAllByRole('row')
      .slice(1)
    expect(rows).toHaveLength(3)
    const [config, hid, api] = rows as [HTMLElement, HTMLElement, HTMLElement]
    expect(within(config).getByText('Server config')).toBeInTheDocument()
    expect(within(config).getByText('https://git.example.com/main.git')).toBeInTheDocument()
    expect(buttons(config)).toEqual(['Sync now git-main'])
    expect(within(hid).getByText(/Not used: the server config has a source/)).toBeInTheDocument()
    expect(within(hid).queryByText('OK')).not.toBeInTheDocument()
    expect(buttons(hid)).toEqual(['Delete git-main'])
    expect(within(api).getByText('UI')).toBeInTheDocument()
    expect(buttons(api)).toEqual(['Sync now platform', 'Edit platform', 'Delete platform'])
  })

  it('opens the dialogs', async () => {
    show([], [ui], ['admin'])
    server.use(
      http.get('/v1/catalog-sources/platform', () =>
        HttpResponse.json(ui, { headers: { ETag: '"1"' } }),
      ),
    )
    const user = userEvent.setup()
    await table()
    for (const [name, title] of [
      ['Add source', 'Add catalog source'],
      ['Edit platform', 'Edit platform'],
      ['Delete platform', 'Delete platform'],
    ] as const) {
      await user.click(screen.getByRole('button', { name }))
      expect(await screen.findByRole('dialog', { name: title })).toBeInTheDocument()
      await user.click(screen.getByRole('button', { name: 'Cancel' }))
      await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument())
    }
  })

  it('has no actions for a user who is not an admin', async () => {
    show([], [ui], ['operator'])
    expect(buttons(await table())).toEqual([])
    expect(screen.queryByRole('button', { name: 'Add source' })).not.toBeInTheDocument()
  })

  it('reads fast until a new source had its first sync', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true })
    let reads = 0
    show([], [], ['admin'])
    server.use(
      http.get('/v1/catalog-sources', () => {
        reads++
        const last_attempt_at = reads > 1 ? '2026-12-02T10:00:00Z' : null
        return HttpResponse.json({ items: [{ ...ui, errors: {}, last_attempt_at }] })
      }),
    )
    expect(within(await table()).getByText('Not read yet')).toBeInTheDocument()
    await act(() => vi.advanceTimersByTimeAsync(5_500))
    expect(within(await table()).getByText('OK')).toBeInTheDocument()
    const n = reads
    await act(() => vi.advanceTimersByTimeAsync(5_500))
    expect(reads).toBe(n)
    vi.useRealTimers()
  })
})

describe('Inventories', () => {
  const ui = { ...inventory, name: 'cmdb', managed_in: 'api', error: '', errors: {} }
  const row = async (name: RegExp) =>
    within(
      within(await screen.findByRole('table', { name: 'Inventories' })).getByRole('row', { name }),
    )

  it('has no buttons for a viewer', async () => {
    show([ui], [], ['viewer'])
    const r = await row(/cmdb/)
    expect(r.getByText('https://cmdb.example.com/rm')).toBeInTheDocument()
    expect(r.getByText('UI')).toBeInTheDocument()
    expect(r.getByText('2 clusters')).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /inventory|cmdb/ })).not.toBeInTheDocument()
  })

  it('lets an admin edit and delete one of the UI, and not one of the config', async () => {
    show([inventory, ui], [], ['admin'])
    const config = await row(/main-inv/)
    expect(config.getByText('Server config')).toBeInTheDocument()
    expect(config.queryByRole('button')).not.toBeInTheDocument()
    expect(await screen.findByRole('button', { name: 'Edit cmdb' })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Delete cmdb' })).toBeInTheDocument()
  })

  it('shows a hidden one, which can only be deleted', async () => {
    show(
      [
        { ...inventory, error: '' },
        { ...ui, name: 'main-inv', hidden: true },
      ],
      [],
      ['admin'],
    )
    expect(
      await screen.findByText('Not used: the server config has an inventory with the same name.'),
    ).toBeInTheDocument()
    expect(await screen.findByRole('button', { name: 'Delete main-inv' })).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Edit main-inv' })).not.toBeInTheDocument()
  })

  it('opens the dialogs', async () => {
    show([ui], [], ['admin'])
    server.use(
      http.get('/v1/inventories/cmdb', () => HttpResponse.json(ui, { headers: { ETag: '"1"' } })),
    )
    const user = userEvent.setup()
    await user.click(await screen.findByRole('button', { name: 'Add inventory' }))
    const add = await screen.findByRole('dialog', { name: 'Add inventory' })
    await user.click(within(add).getByRole('button', { name: 'Cancel' }))
    await user.click(screen.getByRole('button', { name: 'Delete cmdb' }))
    const del = await screen.findByRole('dialog', { name: 'Delete cmdb' })
    expect(del).toHaveTextContent(/2 clusters use it/)
  })
})
