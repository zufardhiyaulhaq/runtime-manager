import { screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { delay, http, HttpResponse } from 'msw'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { server } from '../../test/msw'
import { loggedIn, renderWithProviders } from '../../test/utils'
import Events from './events'

vi.mock('../../api/redirect', () => ({ redirectToLogin: vi.fn() }))

const alerts = {
  name: 'alerts',
  type: 'webhook',
  managed_in: 'api',
  hidden: false,
  url: 'https://hooks.example.com/rm',
  types: ['operation.failed', 'breaker.'],
  pending: 0,
  dead: 0,
  failing: false,
  last_error: '',
  last_delivered: '2026-12-01T10:00:00Z' as string | null,
}
type Sink = typeof alerts
const SECRET = 's3cret-0123456789'

type Call = { method: string; path: string; body: unknown; ifMatch: string | null }
let calls: Call[] = []

beforeEach(() => {
  calls = []
  loggedIn()
})

// answer records each write and gives it this answer.
function answer(method: 'post' | 'patch' | 'delete', path: string, res: () => Response) {
  server.use(
    http[method](path, async ({ request }) => {
      const text = await request.text()
      calls.push({
        method: request.method,
        path: new URL(request.url).pathname,
        body: text ? JSON.parse(text) : undefined,
        ifMatch: request.headers.get('If-Match'),
      })
      return res()
    }),
  )
}
const problem = (status: number, title: string, detail: string) =>
  HttpResponse.json({ title, status, detail }, { status })
const TEST = '/v1/event-sinks\\:test'

async function show(...rows: Partial<Sink>[]) {
  const items = rows.map((r) => ({ ...alerts, ...r }))
  server.use(
    http.get('/v1/event-sinks', () => HttpResponse.json({ items })),
    http.get('/v1/event-sinks/:s', ({ params }) =>
      HttpResponse.json(
        items.find((i) => i.name === params.s),
        { headers: { ETag: '"1"' } },
      ),
    ),
  )
  renderWithProviders(<Events />, '/admin/events')
  await screen.findByRole('button', { name: 'Add webhook' })
  await waitFor(() => expect(document.querySelector('[aria-busy]')).toBeNull())
  return userEvent.setup()
}

const row = (name: string) => screen.getByText(name).closest('tr') as HTMLElement
const box = (label: string) => screen.getByLabelText(label)
const button = (name: string) => screen.getByRole('button', { name })
const closed = () => waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument())

describe('Events', () => {
  it('shows what was sent to each webhook', async () => {
    await show(
      {},
      {
        name: 'audit',
        managed_in: 'config',
        types: [],
        pending: 14,
        dead: 2,
        failing: true,
        last_error: 'POST https://bus.example.com/in answered 503',
      },
      { name: 'new', last_delivered: null },
      { name: 'back', pending: 1, dead: 2, last_error: 'an old error' },
      { name: 'twin', hidden: true },
    )
    expect(row('alerts')).toHaveTextContent('operation.failed')
    expect(within(row('alerts')).getByText('OK')).toBeVisible()
    const audit = row('audit')
    for (const text of ['Server config', 'Every event', '14', 'Failing', 'answered 503'])
      expect(audit).toHaveTextContent(text)
    expect(audit).toHaveTextContent('2 not sent: given up after 24 hours')
    // One of the config cannot change here.
    expect(within(audit).queryByRole('button')).not.toBeInTheDocument()
    // It works again: only an old event failed.
    expect(row('back')).not.toHaveTextContent('Failing')
    expect(row('back')).toHaveTextContent('an old error')
    expect(row('new')).toHaveTextContent('Nothing sent yet')
    expect(row('twin')).toHaveTextContent('Not used')
    expect(within(row('twin')).queryByRole('button', { name: /Edit/ })).not.toBeInTheDocument()
    expect(within(row('twin')).getByRole('button', { name: 'Delete twin' })).toBeVisible()
  })

  it('says when there is none, and when the list cannot be read', async () => {
    await show()
    expect(screen.getByText('No webhooks')).toBeVisible()
    server.use(http.get('/v1/event-sinks', () => problem(500, 'Broken', 'no database')))
    renderWithProviders(<Events />, '/admin/events')
    expect(await screen.findByText('no database')).toBeVisible()
  })
})

describe('Add webhook', () => {
  it('sends the chosen types and the secret', async () => {
    answer('post', '/v1/event-sinks', () => HttpResponse.json(alerts, { status: 201 }))
    const user = await show()
    await user.click(button('Add webhook'))
    await user.type(box('Name'), 'alerts')
    await user.type(box('URL'), 'https://hooks.example.com/rm/')
    await user.type(box('Secret'), 'short')
    expect(screen.getByText('Use at least 16 characters.')).toBeVisible()
    expect(button('Add')).toBeDisabled()
    await user.clear(box('Secret'))
    await user.type(box('Secret'), SECRET)
    expect(box('Secret')).toHaveAttribute('type', 'password')
    expect(button('Add')).toBeEnabled()
    await user.click(screen.getByLabelText('Only these'))
    expect(button('Add')).toBeDisabled()
    await user.click(screen.getByLabelText(/A change failed/))
    await user.click(screen.getByLabelText(/Delete breaker/))
    await user.click(button('Add'))
    await closed()
    expect(calls).toEqual([
      {
        method: 'POST',
        path: '/v1/event-sinks',
        ifMatch: null,
        body: {
          name: 'alerts',
          url: 'https://hooks.example.com/rm',
          secret: SECRET,
          types: ['operation.failed', 'breaker.'],
        },
      },
    ])
  })

  it('makes a secret, shows it once and copies it', async () => {
    answer('post', '/v1/event-sinks', () => HttpResponse.json(alerts, { status: 201 }))
    const user = await show()
    await user.click(button('Add webhook'))
    await user.click(button('Make one'))
    const secret = (box('Secret') as HTMLInputElement).value
    expect(secret).toMatch(/^[0-9a-f]{64}$/)
    expect(box('Secret')).toHaveAttribute('type', 'text')
    await user.click(button('Copy secret'))
    expect(await screen.findByText(/^Copied\./)).toBeVisible()
    expect(await navigator.clipboard.readText()).toBe(secret)
    await user.click(button('Make one'))
    const second = (box('Secret') as HTMLInputElement).value
    expect(second).not.toBe(secret)
    expect(screen.queryByText(/^Copied\./)).not.toBeInTheDocument()
    await user.type(box('Name'), 'alerts')
    await user.type(box('URL'), 'http://hooks.internal')
    expect(screen.getByRole('note')).toHaveTextContent('plain text')
    await user.click(button('Add'))
    await closed()
    expect(calls[0]?.body).toMatchObject({ secret: second, types: [] })
    expect(document.body).not.toHaveTextContent(second)
    await user.click(button('Add webhook'))
    expect(box('Secret')).toHaveValue('')
  })

  it('sends a test event, and drops the result when a value changes', async () => {
    let ok = true
    answer('post', TEST, () =>
      ok
        ? HttpResponse.json({ status: 204 })
        : problem(422, 'The service did not take the test event', 'POST https://h answered 503'),
    )
    const user = await show()
    await user.click(button('Add webhook'))
    await user.type(box('URL'), 'https://h.example.com')
    expect(button('Send a test event')).toBeDisabled() // no secret yet
    await user.type(box('Secret'), SECRET)
    await user.click(button('Send a test event'))
    expect(await screen.findByText('The service answered 204.')).toBeVisible()
    expect(calls[0]?.body).toEqual({ url: 'https://h.example.com', secret: SECRET })
    await user.type(box('URL'), '/in')
    expect(screen.queryByText('The service answered 204.')).not.toBeInTheDocument()
    ok = false
    await user.click(button('Send a test event'))
    expect(await screen.findByText('POST https://h answered 503')).toBeVisible()
  })
})

describe('Edit webhook', () => {
  it('sends only what changed, with the ETag', async () => {
    answer('patch', '/v1/event-sinks/alerts', () => HttpResponse.json(alerts))
    const user = await show({ types: ['operation.failed', 'cluster.onboarded'] })
    await user.click(button('Edit alerts'))
    await waitFor(() => expect(box('URL')).toHaveValue('https://hooks.example.com/rm'))
    expect(button('Save')).toBeDisabled()
    // A type that only the API can set stays, and can be removed.
    const other = screen.getByLabelText(/cluster\.onboarded/)
    expect(other).toBeChecked()
    await user.click(other)
    expect(button('Save')).toBeEnabled()
    await user.click(button('Save'))
    await closed()
    expect(calls).toEqual([
      {
        method: 'PATCH',
        path: '/v1/event-sinks/alerts',
        ifMatch: '"1"',
        body: { types: ['operation.failed'] },
      },
    ])
  })

  it('tests a new URL with the stored secret', async () => {
    answer('post', TEST, () => HttpResponse.json({ status: 200 }))
    const user = await show({})
    await user.click(button('Edit alerts'))
    await waitFor(() => expect(box('URL')).toBeEnabled())
    await user.clear(box('URL'))
    await user.type(box('URL'), 'https://other.example.com')
    await user.click(button('Send a test event'))
    await screen.findByText('The service answered 200.')
    expect(calls[0]?.body).toEqual({ name: 'alerts', url: 'https://other.example.com' })
  })

  it('locks the fields while it reads the new values after a conflict', async () => {
    answer('patch', '/v1/event-sinks/alerts', () => problem(412, 'Conflict', 'changed'))
    const user = await show({})
    await user.click(button('Edit alerts'))
    await waitFor(() => expect(box('URL')).toBeEnabled())
    await user.click(screen.getByLabelText('Every event'))
    await user.click(button('Save'))
    expect(await screen.findByText(/Someone else changed this webhook/)).toBeVisible()
    server.use(
      http.get('/v1/event-sinks/alerts', async () => {
        await delay(50)
        return HttpResponse.json(
          { ...alerts, url: 'https://new.example.com' },
          { headers: { ETag: '"2"' } },
        )
      }),
    )
    await user.click(button('Reload'))
    expect(box('URL')).toBeDisabled()
    await waitFor(() => expect(box('URL')).toHaveValue('https://new.example.com'))
    expect(box('URL')).toBeEnabled()
  })
})

describe('Delete webhook', () => {
  it('says what is lost and sends the ETag', async () => {
    answer('delete', '/v1/event-sinks/alerts', () => new HttpResponse(null, { status: 204 }))
    const user = await show({ pending: 3 })
    await user.click(button('Delete alerts'))
    expect(screen.getByRole('dialog')).toHaveTextContent('3 events that wait for it are not sent')
    await waitFor(() => expect(button('Delete webhook')).toBeEnabled())
    await user.click(button('Delete webhook'))
    await closed()
    expect(calls).toMatchObject([{ method: 'DELETE', ifMatch: '"1"' }])
  })
})
