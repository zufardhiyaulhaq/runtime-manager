import { screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { http, HttpResponse } from 'msw'
import { Route, Routes } from 'react-router'
import { describe, expect, it, vi } from 'vitest'
import { server } from '../../test/msw'
import { loggedIn, renderWithProviders } from '../../test/utils'
import Addons from './addons'

vi.mock('../../api/redirect', () => ({ redirectToLogin: vi.fn() }))

const addons = [
  { name: 'web', category: 'ingress', type: 'argocd-helm', target_namespace: 'web', source: 'api' },
  {
    name: 'dns',
    category: 'dns',
    type: 'argocd-helm',
    target_namespace: 'dns',
    source: 'git-main',
  },
  { name: 'old', category: 'x', type: 'argocd-helm', target_namespace: 'old', source: 'gone' },
]

function show() {
  loggedIn()
  server.use(
    http.get('/v1/addons', () => HttpResponse.json({ items: addons })),
    http.get('/v1/catalog-sources', () => HttpResponse.json({ items: [{ name: 'git-main' }] })),
  )
  return renderWithProviders(
    <Routes>
      <Route path="/admin/addons" element={<Addons />} />
      <Route path="/admin/addons/:a" element={<p>addon page</p>} />
    </Routes>,
    '/admin/addons',
  )
}

describe('Addons list', () => {
  it('shows each addon with its source', async () => {
    show()
    const table = await screen.findByRole('table', { name: 'Addons' })
    const web = within(table).getByRole('row', { name: /web/ })
    expect(within(web).getByText('api')).toBeInTheDocument()
    const dns = within(table).getByRole('row', { name: /dns/ })
    expect(within(dns).getByText('git-main')).toBeInTheDocument()
    expect(within(dns).getByText('Owned by a source')).toBeInTheDocument()
    const old = within(table).getByRole('row', { name: /old/ })
    expect(within(old).getByText('Released')).toBeInTheDocument()
  })

  it('links to the addon page', async () => {
    show()
    const user = userEvent.setup()
    await user.click(await screen.findByRole('link', { name: 'web' }))
    expect(await screen.findByText('addon page')).toBeInTheDocument()
  })

  it('renders hostile text as text', async () => {
    loggedIn()
    server.use(
      http.get('/v1/addons', () =>
        HttpResponse.json({
          items: [{ name: 'x', category: '<img src=x onerror=alert(1)>', target_namespace: 'n' }],
        }),
      ),
      http.get('/v1/catalog-sources', () => HttpResponse.json({ items: [] })),
    )
    const { container } = renderWithProviders(<Addons />, '/admin/addons')
    expect(await screen.findByText('<img src=x onerror=alert(1)>')).toBeInTheDocument()
    expect(container.querySelector('img')).toBeNull()
  })

  it('creates an addon', async () => {
    show()
    let body: unknown
    server.use(
      http.post('/v1/addons', async ({ request }) => {
        body = await request.json()
        return HttpResponse.json({ name: 'new-one' }, { status: 201 })
      }),
    )
    const user = userEvent.setup()
    await user.click(await screen.findByRole('button', { name: 'Create addon' }))
    const dialog = await screen.findByRole('dialog')
    const save = within(dialog).getByRole('button', { name: 'Create' })
    expect(save).toBeDisabled()
    await user.type(within(dialog).getByLabelText('Name'), 'new-one')
    await user.type(within(dialog).getByLabelText('Target namespace'), 'new-ns')
    await user.type(within(dialog).getByLabelText('Depends on'), 'a, b')
    expect(save).toBeEnabled()
    expect(within(dialog).queryByRole('checkbox')).not.toBeInTheDocument()
    expect(dialog).not.toHaveTextContent(/free-form/i)
    await user.click(save)
    await screen.findByText('addon page')
    expect(body).toEqual({
      name: 'new-one',
      category: '',
      target_namespace: 'new-ns',
      depends_on: ['a', 'b'],
      install_selector: '',
      uninstall_policy: 'cascade',
    })
  })

  it('blocks a name that is not a DNS label', async () => {
    show()
    const user = userEvent.setup()
    await user.click(await screen.findByRole('button', { name: 'Create addon' }))
    const dialog = await screen.findByRole('dialog')
    await user.type(within(dialog).getByLabelText('Name'), 'Bad_Name')
    await user.type(within(dialog).getByLabelText('Target namespace'), 'ns')
    expect(within(dialog).getByRole('button', { name: 'Create' })).toBeDisabled()
    expect(within(dialog).getByText(/lower-case/)).toBeInTheDocument()
  })

  it('shows the server problem when create fails', async () => {
    show()
    server.use(
      http.post('/v1/addons', () =>
        HttpResponse.json({ title: 'x', status: 409, detail: 'addon web exists' }, { status: 409 }),
      ),
    )
    const user = userEvent.setup()
    await user.click(await screen.findByRole('button', { name: 'Create addon' }))
    const dialog = await screen.findByRole('dialog')
    await user.type(within(dialog).getByLabelText('Name'), 'web')
    await user.type(within(dialog).getByLabelText('Target namespace'), 'ns')
    await user.click(within(dialog).getByRole('button', { name: 'Create' }))
    expect(await within(dialog).findByText('addon web exists')).toBeInTheDocument()
  })
})
