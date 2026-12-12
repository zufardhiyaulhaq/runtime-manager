import { act, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { http, HttpResponse } from 'msw'
import { Route, Routes } from 'react-router'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { server } from '../test/msw'
import { renderWithProviders, useUser, type Role } from '../test/utils'
import Operation from './operation'

// useUser is a test helper, not a hook.
const loginAs = useUser

vi.mock('../api/redirect', () => ({ redirectToLogin: vi.fn() }))

const base = {
  id: 'op-1',
  kind: 'install',
  cluster: 'c1',
  instance: 'cm-a',
  target_generation: 3,
  state: 'SUCCEEDED',
  approval_ref: '',
  message: 'all done',
  actor: 'user:a@example.com',
  params: { version: '1.2.0', nested: { a: 1 } },
  created_at: '2026-12-01T10:00:00Z',
  updated_at: '2026-12-01T10:05:00Z',
  started_at: '2026-12-01T10:01:00Z',
  finished_at: '2026-12-01T10:05:00Z',
  gate: '',
  gate_ref: '',
}
const waiting = {
  ...base,
  state: 'WAITING_APPROVAL',
  started_at: null,
  finished_at: null,
  gate: 'change-board',
  gate_ref: 'CR-42',
}

function show(roles: Role[], first: Record<string, unknown> = base) {
  loginAs(roles)
  let gets = 0
  server.use(
    http.get('/v1/operations/op-1', () => {
      gets++
      return HttpResponse.json(first)
    }),
  )
  renderWithProviders(
    <Routes>
      <Route path="/operations/:id" element={<Operation />} />
    </Routes>,
    '/operations/op-1',
  )
  return { gets: () => gets }
}

function setHidden(hidden: boolean) {
  Object.defineProperty(document, 'hidden', { configurable: true, get: () => hidden })
  Object.defineProperty(document, 'visibilityState', {
    configurable: true,
    get: () => (hidden ? 'hidden' : 'visible'),
  })
  act(() => {
    document.dispatchEvent(new Event('visibilitychange'))
  })
}

afterEach(() => {
  vi.useRealTimers()
  setHidden(false)
})

describe('Operation detail', () => {
  it('shows kind, target, state, message, params, times and links', async () => {
    show(['viewer'])
    expect(await screen.findByRole('heading', { name: 'install' })).toBeInTheDocument()
    expect(screen.getByText('Succeeded')).toBeInTheDocument()
    expect(screen.getByText('all done')).toBeInTheDocument()
    expect(screen.getByText('user:a@example.com')).toBeInTheDocument()
    expect(screen.getByText('3')).toBeInTheDocument()
    expect(screen.getByRole('link', { name: 'c1' })).toHaveAttribute('href', '/clusters/c1')
    expect(screen.getByRole('link', { name: 'cm-a' })).toHaveAttribute(
      'href',
      '/clusters/c1/instances/cm-a',
    )
    const params = screen.getByLabelText('Params')
    expect(params.tagName).toBe('PRE')
    expect(params).toHaveTextContent('"version": "1.2.0"')
    expect(screen.getByText('Created')).toBeInTheDocument()
    expect(screen.getByText('Finished')).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Cancel operation' })).toBeNull()
  })

  it('has no instance link when the instance is empty', async () => {
    show(['viewer'], { ...base, instance: '' })
    await screen.findByRole('heading', { name: 'install' })
    expect(screen.queryByRole('link', { name: 'cm-a' })).toBeNull()
  })

  it('renders hostile and long text as text', async () => {
    const long = 'word '.repeat(400)
    show(['viewer'], { ...base, message: `<script>x()</script> ${long}`, params: { a: '<b>' } })
    await screen.findByRole('heading', { name: 'install' })
    const msg = screen.getByTestId('message')
    expect(msg).toHaveTextContent('<script>x()</script>')
    expect(msg.className).toContain('break-words')
    expect(document.querySelector('script, b')).toBeNull()
  })

  it('shows a problem when the operation is not found', async () => {
    loginAs(['viewer'])
    server.use(
      http.get('/v1/operations/op-1', () =>
        HttpResponse.json({ title: 'Not Found', detail: 'no such operation' }, { status: 404 }),
      ),
    )
    renderWithProviders(
      <Routes>
        <Route path="/operations/:id" element={<Operation />} />
      </Routes>,
      '/operations/op-1',
    )
    expect(await screen.findByText('no such operation')).toBeInTheDocument()
  })
})

describe('Operation polling', () => {
  it('polls every 2 s while running and stops at a final state', async () => {
    loginAs(['viewer'])
    let n = 0
    server.use(
      http.get('/v1/operations/op-1', () => {
        n++
        return HttpResponse.json(n < 3 ? { ...base, state: 'RUNNING' } : base)
      }),
    )
    vi.useFakeTimers({ shouldAdvanceTime: true })
    renderWithProviders(
      <Routes>
        <Route path="/operations/:id" element={<Operation />} />
      </Routes>,
      '/operations/op-1',
    )
    await screen.findByText('Running')
    expect(n).toBe(1)
    await act(() => vi.advanceTimersByTimeAsync(2100))
    await waitFor(() => expect(n).toBe(2))
    await act(() => vi.advanceTimersByTimeAsync(2100))
    expect(await screen.findByText('Succeeded')).toBeInTheDocument()
    expect(n).toBe(3)
    await act(() => vi.advanceTimersByTimeAsync(10_000))
    expect(n).toBe(3)
  })

  it('does not poll while the page is hidden, and polls again when shown', async () => {
    loginAs(['viewer'])
    let n = 0
    server.use(
      http.get('/v1/operations/op-1', () => {
        n++
        return HttpResponse.json({ ...base, state: 'RUNNING' })
      }),
    )
    vi.useFakeTimers({ shouldAdvanceTime: true })
    renderWithProviders(
      <Routes>
        <Route path="/operations/:id" element={<Operation />} />
      </Routes>,
      '/operations/op-1',
    )
    await screen.findByText('Running')
    setHidden(true)
    const before = n
    await act(() => vi.advanceTimersByTimeAsync(10_000))
    expect(n).toBe(before)
    setHidden(false)
    await act(() => vi.advanceTimersByTimeAsync(2100))
    await waitFor(() => expect(n).toBeGreaterThan(before))
  })
})

describe('Waiting for approval', () => {
  it('shows the gate, its ref and since, and Cancel for an operator', async () => {
    show(['operator'], waiting)
    expect(await screen.findByText('change-board')).toBeInTheDocument()
    expect(screen.getByText('CR-42')).toBeInTheDocument()
    expect(screen.getByText(/Waiting since/)).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Cancel operation' })).toBeInTheDocument()
  })

  it('hides Cancel from a viewer', async () => {
    show(['viewer'], waiting)
    await screen.findByText('change-board')
    expect(screen.queryByRole('button', { name: 'Cancel operation' })).toBeNull()
  })

  it('needs admin to cancel an offboard or update-endpoint', async () => {
    show(['operator'], { ...waiting, kind: 'offboard' })
    await screen.findByText('change-board')
    expect(screen.queryByRole('button', { name: 'Cancel operation' })).toBeNull()
  })

  it('lets an admin cancel an offboard', async () => {
    show(['admin'], { ...waiting, kind: 'offboard' })
    expect(await screen.findByRole('button', { name: 'Cancel operation' })).toBeInTheDocument()
  })

  it('cancels after the dialog and shows the new state', async () => {
    let posted = 0
    server.use(
      http.post('/v1/operations/op-1\\:cancel', () => {
        posted++
        return HttpResponse.json({ ...waiting, state: 'CANCELLED' })
      }),
    )
    show(['operator'], waiting)
    const user = userEvent.setup()
    await user.click(await screen.findByRole('button', { name: 'Cancel operation' }))
    const dialog = await screen.findByRole('dialog')
    expect(posted).toBe(0)
    await user.click(screen.getByRole('button', { name: 'Cancel it' }))
    expect(await screen.findByText('Cancelled')).toBeInTheDocument()
    expect(posted).toBe(1)
    await waitFor(() => expect(dialog).not.toBeInTheDocument())
    expect(screen.queryByRole('button', { name: 'Cancel operation' })).toBeNull()
  })

  it('says so on a 409 and refetches', async () => {
    loginAs(['operator'])
    let gets = 0
    server.use(
      http.get('/v1/operations/op-1', () => {
        gets++
        return HttpResponse.json(gets === 1 ? waiting : { ...waiting, state: 'RUNNING' })
      }),
      http.post('/v1/operations/op-1\\:cancel', () =>
        HttpResponse.json({ title: 'Conflict', detail: 'not waiting' }, { status: 409 }),
      ),
    )
    renderWithProviders(
      <Routes>
        <Route path="/operations/:id" element={<Operation />} />
      </Routes>,
      '/operations/op-1',
    )
    const user = userEvent.setup()
    await user.click(await screen.findByRole('button', { name: 'Cancel operation' }))
    await user.click(await screen.findByRole('button', { name: 'Cancel it' }))
    expect(await screen.findByText('This Operation is not waiting any more.')).toBeInTheDocument()
    await waitFor(() => expect(gets).toBeGreaterThan(1))
    expect(await screen.findByText('Running')).toBeInTheDocument()
  })

  it('shows the problem on a 403', async () => {
    server.use(
      http.post('/v1/operations/op-1\\:cancel', () =>
        HttpResponse.json({ title: 'Forbidden', detail: 'no' }, { status: 403 }),
      ),
    )
    show(['operator'], waiting)
    const user = userEvent.setup()
    await user.click(await screen.findByRole('button', { name: 'Cancel operation' }))
    await user.click(await screen.findByRole('button', { name: 'Cancel it' }))
    expect(await screen.findByText('Your role does not allow this.')).toBeInTheDocument()
  })
})
