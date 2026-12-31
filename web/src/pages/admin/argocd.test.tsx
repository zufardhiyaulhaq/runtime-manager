import { screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { http, HttpResponse } from 'msw'
import { describe, expect, it, vi } from 'vitest'
import { server } from '../../test/msw'
import { renderWithProviders, useUser, type Role } from '../../test/utils'
import ArgoCD from './argocd'

vi.mock('../../api/redirect', () => ({ redirectToLogin: vi.fn() }))

// useUser is a test helper, not a hook.
const loginAs = useUser

const instances = [
  {
    name: 'main',
    url: 'https://argocd.example.com',
    namespace: 'argocd',
    status: 'active',
    has_credentials: true,
    delete_breaker_tripped_at: '2026-12-01T10:00:00Z',
    delete_breaker_message: 'too many deletes',
  },
  {
    name: 'second',
    url: 'https://second.example.com',
    namespace: 'argocd',
    status: 'draining',
    has_credentials: false,
    delete_breaker_tripped_at: null,
    delete_breaker_message: '',
  },
]

function show(roles: Role[], items: unknown[] = instances) {
  loginAs(roles)
  server.use(http.get('/v1/argocd-instances', () => HttpResponse.json({ items })))
  return renderWithProviders(<ArgoCD />, '/admin/argocd')
}

describe('ArgoCD page', () => {
  it('lists the instances with status, credentials and breaker', async () => {
    show(['viewer'])
    const table = await screen.findByRole('table', { name: 'ArgoCD instances' })
    const main = within(table).getByRole('row', { name: /main/ })
    expect(within(main).getByText('Active')).toBeInTheDocument()
    expect(within(main).getByText('Credentials set')).toBeInTheDocument()
    expect(within(main).getByText('Breaker tripped')).toBeInTheDocument()
    expect(within(main).getByText('too many deletes')).toBeInTheDocument()
    const second = within(table).getByRole('row', { name: /second/ })
    expect(within(second).getByText('Draining')).toBeInTheDocument()
    expect(within(second).getByText('No credentials')).toBeInTheDocument()
    const waits = 'Nothing runs on its clusters until an admin sets the token.'
    expect(within(second).getByText(waits)).toBeInTheDocument()
    expect(within(main).queryByText(waits)).not.toBeInTheDocument()
    expect(within(second).queryByText('Breaker tripped')).not.toBeInTheDocument()
    expect(
      screen.getByText('A change of the URL removes the token, so set it again after that.'),
    ).toBeInTheDocument()
    expect(screen.queryByText(/through the API/)).not.toBeInTheDocument()
  })

  it('has no write button for a viewer or an operator', async () => {
    show(['operator'])
    await screen.findByRole('table', { name: 'ArgoCD instances' })
    expect(screen.queryByRole('button', { name: 'Create instance' })).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /Reset breaker/ })).not.toBeInTheDocument()
    expect(screen.queryByRole('link', { name: /Adopt clusters/ })).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /token for/ })).not.toBeInTheDocument()
  })

  it('links admins from each instance to its adopt page', async () => {
    show(['admin'])
    expect(await screen.findByRole('link', { name: 'Adopt clusters of second' })).toHaveAttribute(
      'href',
      '/admin/adopt?instance=second',
    )
    expect(screen.getByRole('link', { name: 'Adopt clusters of main' })).toBeInTheDocument()
  })

  it('shows Reset breaker only on a tripped instance, and asks first', async () => {
    show(['admin'])
    await screen.findByRole('table', { name: 'ArgoCD instances' })
    expect(screen.getAllByRole('button', { name: /Reset breaker/ })).toHaveLength(1)
    let called = 0
    server.use(
      http.post('/v1/argocd-instances/main\\:reset-delete-breaker', () => {
        called++
        return HttpResponse.json({ ...instances[0], delete_breaker_tripped_at: null })
      }),
    )
    const user = userEvent.setup()
    await user.click(screen.getByRole('button', { name: 'Reset breaker for main' }))
    const dialog = await screen.findByRole('dialog')
    expect(called).toBe(0)
    await user.click(within(dialog).getByRole('button', { name: 'Reset breaker' }))
    await vi.waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument())
    expect(called).toBe(1)
  })

  it('shows the problem when the reset fails', async () => {
    show(['admin'])
    server.use(
      http.post('/v1/argocd-instances/main\\:reset-delete-breaker', () =>
        HttpResponse.json({ title: 'x', status: 500, detail: 'store down' }, { status: 500 }),
      ),
    )
    const user = userEvent.setup()
    await user.click(await screen.findByRole('button', { name: 'Reset breaker for main' }))
    const dialog = await screen.findByRole('dialog')
    await user.click(within(dialog).getByRole('button', { name: 'Reset breaker' }))
    expect(await within(dialog).findByText('store down')).toBeInTheDocument()
  })

  it('creates an instance without a token, and sends no token call', async () => {
    show(['admin'])
    let body: unknown
    let tokenCalls = 0
    server.use(
      http.post('/v1/argocd-instances', async ({ request }) => {
        body = await request.json()
        return HttpResponse.json({ name: 'third' }, { status: 201 })
      }),
      http.put('/v1/argocd-instances/third/credentials', () => {
        tokenCalls++
        return new HttpResponse(null, { status: 204 })
      }),
    )
    const user = userEvent.setup()
    await user.click(await screen.findByRole('button', { name: 'Create instance' }))
    const dialog = await screen.findByRole('dialog')
    expect(within(dialog).queryByText(/through the API/)).not.toBeInTheDocument()
    const save = within(dialog).getByRole('button', { name: 'Create' })
    expect(save).toBeDisabled()
    await user.type(within(dialog).getByLabelText('Name'), 'third')
    await user.type(within(dialog).getByLabelText('URL'), 'not a url')
    expect(save).toBeDisabled()
    await user.clear(within(dialog).getByLabelText('URL'))
    await user.type(within(dialog).getByLabelText('URL'), 'https://third.example.com')
    await user.type(within(dialog).getByLabelText('Namespace'), 'gitops')
    await user.click(save)
    await vi.waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument())
    expect(body).toEqual({ name: 'third', url: 'https://third.example.com', namespace: 'gitops' })
    expect(tokenCalls).toBe(0)
  })

  it('creates an instance and stores its token', async () => {
    show(['admin'])
    const calls: string[] = []
    let token: unknown
    server.use(
      http.post('/v1/argocd-instances', async ({ request }) => {
        calls.push('create')
        expect(JSON.stringify(await request.json())).not.toContain('secret-token')
        return HttpResponse.json({ name: 'third' }, { status: 201 })
      }),
      http.put('/v1/argocd-instances/third/credentials', async ({ request }) => {
        calls.push('token')
        token = await request.json()
        return new HttpResponse(null, { status: 204 })
      }),
    )
    const user = userEvent.setup()
    await user.click(await screen.findByRole('button', { name: 'Create instance' }))
    const dialog = await screen.findByRole('dialog')
    const field = within(dialog).getByLabelText('ArgoCD token')
    expect(field).toHaveAttribute('type', 'password')
    expect(field).toHaveAttribute('autocomplete', 'off')
    await user.type(within(dialog).getByLabelText('Name'), 'third')
    await user.type(within(dialog).getByLabelText('URL'), 'http://argocd-server.argocd.svc')
    await user.type(field, '  secret-token\n')
    await user.click(within(dialog).getByRole('button', { name: 'Create' }))
    await vi.waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument())
    expect(calls).toEqual(['create', 'token'])
    expect(token).toEqual({ token: 'secret-token' })
  })

  it('keeps the instance when ArgoCD refuses the token, and lets you try another', async () => {
    show(['admin'])
    let creates = 0
    const tokens: unknown[] = []
    server.use(
      http.post('/v1/argocd-instances', () => {
        creates++
        return HttpResponse.json({ name: 'third' }, { status: 201 })
      }),
      http.put('/v1/argocd-instances/third/credentials', async ({ request }) => {
        tokens.push(await request.json())
        return tokens.length === 1
          ? HttpResponse.json(
              { title: 'x', status: 422, detail: 'ArgoCD refused the token' },
              { status: 422 },
            )
          : new HttpResponse(null, { status: 204 })
      }),
    )
    const user = userEvent.setup()
    await user.click(await screen.findByRole('button', { name: 'Create instance' }))
    const dialog = await screen.findByRole('dialog')
    await user.type(within(dialog).getByLabelText('Name'), 'third')
    await user.type(within(dialog).getByLabelText('URL'), 'https://third.example.com')
    await user.type(within(dialog).getByLabelText('ArgoCD token'), 'wrong')
    await user.click(within(dialog).getByRole('button', { name: 'Create' }))
    expect(await within(dialog).findByText('ArgoCD refused the token')).toBeInTheDocument()
    expect(
      within(dialog).getByText('The instance third is created, but its token is not stored.'),
    ).toBeInTheDocument()
    expect(within(dialog).getByLabelText('Name')).toBeDisabled()
    expect(within(dialog).getByLabelText('URL')).toBeDisabled()
    expect(within(dialog).getByLabelText('Namespace')).toBeDisabled()
    const field = within(dialog).getByLabelText('ArgoCD token')
    await user.clear(field)
    await user.type(field, 'right')
    await user.click(within(dialog).getByRole('button', { name: 'Save token' }))
    await vi.waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument())
    expect(creates).toBe(1)
    expect(tokens).toEqual([{ token: 'wrong' }, { token: 'right' }])
  })

  it('sets or changes the token of an instance from its row', async () => {
    show(['admin'])
    await screen.findByRole('table', { name: 'ArgoCD instances' })
    expect(screen.getByRole('button', { name: 'Change token for main' })).toHaveTextContent(
      'Change token',
    )
    let token: unknown
    server.use(
      http.put('/v1/argocd-instances/second/credentials', async ({ request }) => {
        token = await request.json()
        return new HttpResponse(null, { status: 204 })
      }),
    )
    const user = userEvent.setup()
    const button = screen.getByRole('button', { name: 'Set token for second' })
    expect(button).toHaveTextContent('Set token')
    await user.click(button)
    const dialog = await screen.findByRole('dialog')
    const save = within(dialog).getByRole('button', { name: 'Save token' })
    expect(save).toBeDisabled()
    const field = within(dialog).getByLabelText('ArgoCD token')
    expect(field).toHaveAttribute('type', 'password')
    await user.type(field, '   ')
    expect(save).toBeDisabled()
    await user.type(field, 'abc')
    await user.click(save)
    await vi.waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument())
    expect(token).toEqual({ token: 'abc' })
  })

  it('shows why ArgoCD refused a token from the row', async () => {
    show(['admin'])
    server.use(
      http.put('/v1/argocd-instances/second/credentials', () =>
        HttpResponse.json(
          { title: 'x', status: 409, detail: 'no cluster record matches' },
          { status: 409 },
        ),
      ),
    )
    const user = userEvent.setup()
    await user.click(await screen.findByRole('button', { name: 'Set token for second' }))
    const dialog = await screen.findByRole('dialog')
    await user.type(within(dialog).getByLabelText('ArgoCD token'), 'abc')
    await user.click(within(dialog).getByRole('button', { name: 'Save token' }))
    expect(await within(dialog).findByText('no cluster record matches')).toBeInTheDocument()
  })

  it('shows the server problem when create fails', async () => {
    show(['admin'])
    server.use(
      http.post('/v1/argocd-instances', () =>
        HttpResponse.json(
          { title: 'x', status: 409, detail: 'instance third exists' },
          { status: 409 },
        ),
      ),
    )
    const user = userEvent.setup()
    await user.click(await screen.findByRole('button', { name: 'Create instance' }))
    const dialog = await screen.findByRole('dialog')
    await user.type(within(dialog).getByLabelText('Name'), 'third')
    await user.type(within(dialog).getByLabelText('URL'), 'https://third.example.com')
    await user.click(within(dialog).getByRole('button', { name: 'Create' }))
    expect(await within(dialog).findByText('instance third exists')).toBeInTheDocument()
  })

  it('renders hostile text as text', async () => {
    const { container } = show(
      ['viewer'],
      [{ ...instances[1], name: 'x', delete_breaker_message: '<img src=x onerror=alert(1)>' }],
    )
    await screen.findByRole('table', { name: 'ArgoCD instances' })
    expect(container.querySelector('img')).toBeNull()
  })

  it('shows an empty state', async () => {
    show(['viewer'], [])
    expect(await screen.findByText('No ArgoCD instances')).toBeInTheDocument()
  })
})

type Json = Record<string, unknown>
type Sent = { method: string; ifMatch: string | null; body: Json | null }

describe('Edit and delete an ArgoCD instance', () => {
  // record serves the instance and keeps each write. answers are in call order.
  function record(answers: (() => Response)[] = []) {
    const sent: Sent[] = []
    const handle = async ({ request }: { request: Request }) => {
      const raw = await request.text()
      sent.push({
        method: request.method,
        ifMatch: request.headers.get('If-Match'),
        body: raw === '' ? null : (JSON.parse(raw) as Json),
      })
      const answer = answers[sent.length - 1]
      return answer ? answer() : new HttpResponse(null, { status: 204 })
    }
    server.use(
      http.get('/v1/argocd-instances/main', () =>
        HttpResponse.json(instances[0], { headers: { ETag: '"4"' } }),
      ),
      http.patch('/v1/argocd-instances/main', handle),
      http.put('/v1/argocd-instances/main/credentials', handle),
      http.delete('/v1/argocd-instances/main', handle),
    )
    return sent
  }

  const ok = () => HttpResponse.json(instances[0], { headers: { ETag: '"5"' } })
  const problem = (status: number, detail: string) => () =>
    HttpResponse.json({ title: 'x', status, detail }, { status })

  async function open(button: string) {
    const user = userEvent.setup()
    await user.click(await screen.findByRole('button', { name: button }))
    const dialog = within(await screen.findByRole('dialog'))
    return { user, dialog }
  }

  it('hides both from an operator', async () => {
    show(['operator'])
    await screen.findByRole('table', { name: 'ArgoCD instances' })
    expect(screen.queryByRole('button', { name: /Edit|Delete/ })).not.toBeInTheDocument()
  })

  it('sends only what changed, and asks for no token without a new URL', async () => {
    show(['admin'])
    const sent = record([ok])
    const { user, dialog } = await open('Edit main')
    expect(await dialog.findByLabelText('URL')).toHaveValue('https://argocd.example.com')
    expect(dialog.getByRole('button', { name: 'Save' })).toBeDisabled()
    await user.click(dialog.getByRole('checkbox', { name: /Stop new clusters/ }))
    expect(dialog.queryByLabelText('ArgoCD token')).not.toBeInTheDocument()
    await user.click(dialog.getByRole('button', { name: 'Save' }))
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument())
    expect(sent).toEqual([{ method: 'PATCH', ifMatch: '"4"', body: { status: 'draining' } }])
  })

  it('stores a new token after a new URL, and asks again when ArgoCD refuses it', async () => {
    show(['admin'])
    const sent = record([ok, problem(422, 'ArgoCD refused the token')])
    const { user, dialog } = await open('Edit main')
    const url = await dialog.findByLabelText('URL')
    await user.clear(url)
    await user.type(url, 'https://moved.example.com')
    await user.type(dialog.getByLabelText('ArgoCD token'), 'bad')
    await user.click(dialog.getByRole('button', { name: 'Save' }))
    expect(await dialog.findByText('ArgoCD refused the token')).toBeInTheDocument()
    expect(
      dialog.getByText(
        'The new URL is saved, but its token is not stored. Nothing runs on its clusters until it has one.',
      ),
    ).toBeInTheDocument()
    expect(dialog.getByLabelText('URL')).toBeDisabled()
    await user.clear(dialog.getByLabelText('ArgoCD token'))
    await user.type(dialog.getByLabelText('ArgoCD token'), 'good')
    await user.click(dialog.getByRole('button', { name: 'Save token' }))
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument())
    expect(sent.map((s) => [s.method, s.body])).toEqual([
      ['PATCH', { url: 'https://moved.example.com' }],
      ['PUT', { token: 'bad' }],
      ['PUT', { token: 'good' }],
    ])
  })

  it('does not count a / at the end as a new URL', async () => {
    show(['admin'])
    record()
    const { user, dialog } = await open('Edit main')
    await user.type(await dialog.findByLabelText('URL'), '/')
    expect(dialog.queryByLabelText('ArgoCD token')).not.toBeInTheDocument()
    expect(dialog.getByRole('button', { name: 'Save' })).toBeDisabled()
  })

  it('shows why the namespace cannot change', async () => {
    show(['admin'])
    record([problem(409, '2 clusters use this instance')])
    const { user, dialog } = await open('Edit main')
    await user.type(await dialog.findByLabelText('Namespace'), '-new')
    await user.click(dialog.getByRole('button', { name: 'Save' }))
    expect(await dialog.findByText('2 clusters use this instance')).toBeInTheDocument()
  })

  it('deletes after the name is typed, and shows a 409', async () => {
    show(['admin'])
    const sent = record([problem(409, 'it still has clusters')])
    const { user, dialog } = await open('Delete main')
    const button = dialog.getByRole('button', { name: 'Delete instance' })
    expect(button).toBeDisabled()
    await user.type(dialog.getByLabelText(/to confirm/), 'main')
    await waitFor(() => expect(button).toBeEnabled())
    await user.click(button)
    expect(await dialog.findByText('it still has clusters')).toBeInTheDocument()
    await user.click(button)
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument())
    expect(sent.map((s) => [s.method, s.ifMatch])).toEqual([
      ['DELETE', '"4"'],
      ['DELETE', '"4"'],
    ])
  })
})
