import { act, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { http, HttpResponse } from 'msw'
import { Route, Routes } from 'react-router'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { server } from '../../test/msw'
import { renderWithProviders, useUser, type Role } from '../../test/utils'
import Adopt from './adopt'

vi.mock('../../api/redirect', () => ({ redirectToLogin: vi.fn() }))

// useUser is a test helper, not a hook.
const loginAs = useUser

const record = (name: string, over: Record<string, unknown> = {}) => ({
  name,
  server: `https://${name}.example.com`,
  server_version: '1.33',
  connection_state: 'Successful',
  adoptable: true,
  ...over,
})

const records = [
  record('c1'),
  record('c2', { connection_state: 'Failed', server_version: '' }),
  record('Bad_Name', { adoptable: false, reason: 'the name "Bad_Name" is not a DNS label' }),
]

const plan = {
  record: record('c1'),
  env: 'prod',
  provider: 'cloud-a',
  labels: { env: 'prod', tier: 'one' },
  project: 'addons-c1',
  project_exists: false,
  apps_in_project: [] as string[],
}

type Call = { dryRun: boolean; body: unknown }

// mock answers the lists and the adopt call. A real adopt takes the record
// off the list, as the server does.
function mock(instances: string[], items: ReturnType<typeof record>[]) {
  const state = { items, calls: [] as Call[], lists: [] as string[] }
  server.use(
    http.get('/v1/argocd-instances', () =>
      HttpResponse.json({ items: instances.map((name) => ({ name, status: 'active' })) }),
    ),
    http.get('/v1/argocd-instances/:i/unmanaged-clusters', ({ params }) => {
      state.lists.push(String(params.i))
      return HttpResponse.json({ items: state.items, next_cursor: '' })
    }),
    http.post('/v1/clusters/c1\\:adopt', async ({ request }) => {
      const dryRun = new URL(request.url).searchParams.get('dry_run') === 'true'
      state.calls.push({ dryRun, body: await request.json() })
      if (dryRun) return HttpResponse.json(plan)
      state.items = state.items.filter((r) => r.name !== 'c1')
      return HttpResponse.json(
        { name: 'c1', origin: 'adopted', state: 'READY' },
        { status: 201, headers: { ETag: '"1"' } },
      )
    }),
  )
  return state
}

function show(
  roles: Role[],
  {
    instances = ['main'],
    items = records,
    route = '/admin/adopt',
  }: { instances?: string[]; items?: ReturnType<typeof record>[]; route?: string } = {},
) {
  loginAs(roles)
  const state = mock(instances, items)
  renderWithProviders(
    <Routes>
      <Route path="/admin/adopt" element={<Adopt />} />
      <Route path="/clusters/:c" element={<p>detail page</p>} />
    </Routes>,
    route,
  )
  return state
}

const table = () => screen.findByRole('table', { name: 'Clusters to adopt' })

async function openForm(user: ReturnType<typeof userEvent.setup>) {
  await user.click(await screen.findByRole('button', { name: 'Adopt c1' }))
  return screen.findByRole('dialog', { name: 'Adopt c1' })
}

const adoptButton = (dialog: HTMLElement) => within(dialog).getByRole('button', { name: 'Adopt' })

async function preview(user: ReturnType<typeof userEvent.setup>, dialog: HTMLElement) {
  await user.click(within(dialog).getByRole('button', { name: 'Preview' }))
}

afterEach(() => {
  vi.useRealTimers()
})

describe('Adopt page', () => {
  it('lists the records with an Adopt button or the reason', async () => {
    show(['admin'])
    const t = await table()
    const c1 = within(t).getByRole('row', { name: /c1/ })
    expect(within(c1).getByText('https://c1.example.com')).toBeInTheDocument()
    expect(within(c1).getByText('1.33')).toBeInTheDocument()
    expect(within(c1).getByText('Successful')).toBeInTheDocument()
    expect(within(c1).getByRole('button', { name: 'Adopt c1' })).toBeEnabled()
    const bad = within(t).getByRole('row', { name: /Bad_Name/ })
    expect(within(bad).getByText('the name "Bad_Name" is not a DNS label')).toBeInTheDocument()
    expect(within(bad).queryByRole('button')).not.toBeInTheDocument()
  })

  it.each<Role>(['viewer', 'operator'])('is read-only for role %s', async (role) => {
    show([role])
    const t = await table()
    expect(within(t).queryByRole('button')).not.toBeInTheDocument()
    expect(
      within(within(t).getByRole('row', { name: /c1/ })).getByText('Can be adopted'),
    ).toBeInTheDocument()
    expect(screen.getByText('Read only. Only an admin can adopt clusters.')).toBeInTheDocument()
  })

  it('picks the only instance', async () => {
    show(['admin'])
    await table()
    expect(screen.getByLabelText('ArgoCD instance')).toHaveValue('main')
  })

  // Each read of this list is one cluster list call to ArgoCD.
  it('reads the records again after 60 s, not after 10 s', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true })
    const state = show(['admin'])
    await table()
    expect(state.lists).toHaveLength(1)
    await act(() => vi.advanceTimersByTimeAsync(50_000))
    expect(state.lists).toHaveLength(1)
    await act(() => vi.advanceTimersByTimeAsync(10_000))
    await waitFor(() => expect(state.lists).toHaveLength(2))
  })

  it('asks for an instance when there are more', async () => {
    const state = show(['admin'], { instances: ['main', 'second'] })
    const user = userEvent.setup()
    const picker = await screen.findByLabelText('ArgoCD instance')
    await within(picker).findByRole('option', { name: 'second' })
    expect(picker).toHaveValue('')
    expect(screen.queryByRole('table')).not.toBeInTheDocument()
    expect(state.lists).toEqual([])
    await user.selectOptions(picker, 'second')
    await table()
    expect(state.lists).toEqual(['second'])
  })

  it('takes the instance from the query string', async () => {
    const state = show(['admin'], {
      instances: ['main', 'second'],
      route: '/admin/adopt?instance=second',
    })
    await table()
    expect(screen.getByLabelText('ArgoCD instance')).toHaveValue('second')
    expect(state.lists).toEqual(['second'])
  })

  it('filters the rows', async () => {
    show(['admin'])
    const user = userEvent.setup()
    await table()
    await user.type(screen.getByRole('searchbox', { name: 'Filter records' }), 'c2.example')
    expect(screen.getByRole('button', { name: 'Adopt c2' })).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Adopt c1' })).not.toBeInTheDocument()
  })

  it('says when there is nothing to adopt', async () => {
    show(['admin'], { items: [] })
    expect(await screen.findByText('Nothing to adopt')).toBeInTheDocument()
  })

  it('says when there is no ArgoCD instance', async () => {
    show(['admin'], { instances: [] })
    expect(await screen.findByText('Add an ArgoCD instance first')).toBeInTheDocument()
    expect(screen.getByRole('link', { name: 'Add an ArgoCD instance' })).toHaveAttribute(
      'href',
      '/admin/argocd',
    )
  })

  it('shows the problem when ArgoCD fails', async () => {
    loginAs(['admin'])
    mock(['main'], [])
    server.use(
      http.get('/v1/argocd-instances/main/unmanaged-clusters', () =>
        HttpResponse.json({ status: 502, detail: 'ArgoCD refused the token' }, { status: 502 }),
      ),
    )
    renderWithProviders(<Adopt />, '/admin/adopt')
    expect(await screen.findByText('ArgoCD refused the token')).toBeInTheDocument()
  })
})

describe('Adopt form', () => {
  it('previews, then adopts, and stays on the list with a link', async () => {
    const state = show(['admin'])
    const user = userEvent.setup()
    const dialog = await openForm(user)
    expect(
      within(dialog).getByText(/default to the labels on the ArgoCD record/),
    ).toBeInTheDocument()
    expect(adoptButton(dialog)).toBeDisabled()

    await preview(user, dialog)
    const region = await within(dialog).findByRole('region', { name: 'Preview' })
    expect(within(region).getByText('prod')).toBeInTheDocument()
    expect(within(region).getByText('cloud-a')).toBeInTheDocument()
    expect(within(region).getByText('tier=one')).toBeInTheDocument()
    expect(within(region).getByText('addons-c1')).toBeInTheDocument()
    expect(within(region).getByText('Adopt creates it.')).toBeInTheDocument()
    expect(within(region).getByText('None')).toBeInTheDocument()

    await user.click(adoptButton(dialog))
    const status = await screen.findByRole('status')
    expect(status).toHaveTextContent('c1 is adopted.')
    expect(within(status).getByRole('link', { name: 'Open c1' })).toHaveAttribute(
      'href',
      '/clusters/c1',
    )
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Adopt c1' })).not.toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Adopt c2' })).toBeInTheDocument()
    // The Adopt button that opened the form is gone, so the focus goes here.
    await waitFor(() => expect(status).toHaveFocus())
    // Fields that are empty are not sent.
    expect(state.calls).toEqual([
      { dryRun: true, body: { argocd_instance: 'main' } },
      { dryRun: false, body: { argocd_instance: 'main' } },
    ])
  })

  it('gives the focus back to the button after Cancel, also after an earlier adopt', async () => {
    show(['admin'])
    const user = userEvent.setup()
    const first = await openForm(user)
    await preview(user, first)
    await waitFor(() => expect(adoptButton(first)).toBeEnabled())
    await user.click(adoptButton(first))
    await screen.findByRole('status')
    await user.click(screen.getByRole('button', { name: 'Adopt c2' }))
    const second = await screen.findByRole('dialog', { name: 'Adopt c2' })
    await user.click(within(second).getByRole('button', { name: 'Cancel' }))
    await waitFor(() => expect(screen.getByRole('button', { name: 'Adopt c2' })).toHaveFocus())
  })

  it('sends env, provider and labels', async () => {
    const state = show(['admin'])
    const user = userEvent.setup()
    const dialog = await openForm(user)
    await user.type(within(dialog).getByLabelText('Environment'), 'dev')
    await user.type(within(dialog).getByLabelText('Provider'), 'cloud-b')
    await user.click(within(dialog).getByRole('button', { name: 'Add label' }))
    await user.type(within(dialog).getByLabelText('Label key 1'), 'tier')
    await user.type(within(dialog).getByLabelText('Label value 1'), 'two')
    await preview(user, dialog)
    await waitFor(() => expect(state.calls).toHaveLength(1))
    expect(state.calls[0]?.body).toEqual({
      argocd_instance: 'main',
      env: 'dev',
      provider: 'cloud-b',
      labels: { tier: 'two' },
    })
  })

  it('needs a new preview after a field changes', async () => {
    const state = show(['admin'])
    const user = userEvent.setup()
    const dialog = await openForm(user)
    await preview(user, dialog)
    await waitFor(() => expect(adoptButton(dialog)).toBeEnabled())
    await user.type(within(dialog).getByLabelText('Environment'), 'dev')
    expect(adoptButton(dialog)).toBeDisabled()
    expect(within(dialog).getByText(/The values changed after this preview/)).toBeInTheDocument()
    await preview(user, dialog)
    await waitFor(() => expect(adoptButton(dialog)).toBeEnabled())
    await user.click(adoptButton(dialog))
    await screen.findByRole('status')
    expect(state.calls.at(-1)).toEqual({
      dryRun: false,
      body: { argocd_instance: 'main', env: 'dev' },
    })
  })

  it('does not enable Adopt when a field changes while the preview runs', async () => {
    show(['admin'])
    let answer = () => {}
    const wait = new Promise<void>((resolve) => (answer = resolve))
    server.use(
      http.post('/v1/clusters/c1\\:adopt', async () => {
        await wait
        return HttpResponse.json(plan)
      }),
    )
    const user = userEvent.setup()
    const dialog = await openForm(user)
    await preview(user, dialog)
    await user.type(within(dialog).getByLabelText('Environment'), 'dev')
    answer()
    expect(
      await within(dialog).findByText(/The values changed after this preview/),
    ).toBeInTheDocument()
    expect(adoptButton(dialog)).toBeDisabled()
  })

  it('shows the project and the Applications that are there already', async () => {
    show(['admin'])
    server.use(
      http.post('/v1/clusters/c1\\:adopt', () =>
        HttpResponse.json({ ...plan, project_exists: true, apps_in_project: ['app-a', 'app-b'] }),
      ),
    )
    const user = userEvent.setup()
    const dialog = await openForm(user)
    await preview(user, dialog)
    const region = await within(dialog).findByRole('region', { name: 'Preview' })
    expect(within(region).getByText('It exists already.')).toBeInTheDocument()
    expect(within(region).getByText('app-a')).toBeInTheDocument()
    expect(within(region).getByText('app-b')).toBeInTheDocument()
  })

  it.each([
    [422, 'env is required: the ArgoCD record has no label env'],
    [409, 'ArgoCD already has a project addons-c1 that runtime-manager did not make'],
  ])('shows the text of a %i preview in the form', async (status, detail) => {
    show(['admin'])
    server.use(
      http.post('/v1/clusters/c1\\:adopt', () => HttpResponse.json({ status, detail }, { status })),
    )
    const user = userEvent.setup()
    const dialog = await openForm(user)
    await preview(user, dialog)
    expect(await within(dialog).findByRole('alert')).toHaveTextContent(detail)
    expect(adoptButton(dialog)).toBeDisabled()
  })

  it('keeps the form open when the adopt fails, also when the row is gone', async () => {
    const state = show(['admin'])
    const user = userEvent.setup()
    const dialog = await openForm(user)
    await preview(user, dialog)
    await waitFor(() => expect(adoptButton(dialog)).toBeEnabled())
    server.use(
      http.post('/v1/clusters/c1\\:adopt', () => {
        // The row is stored, so the record is off the list.
        state.items = []
        return HttpResponse.json(
          { status: 502, detail: 'ArgoCD project upsert: timeout' },
          { status: 502 },
        )
      }),
    )
    await user.click(adoptButton(dialog))
    expect(await within(dialog).findByRole('alert')).toHaveTextContent(
      'ArgoCD project upsert: timeout',
    )
    await waitFor(() => expect(screen.getByText('Nothing to adopt')).toBeInTheDocument())
    // The same call again finishes the adopt.
    expect(adoptButton(dialog)).toBeEnabled()
  })

  it('says so when someone else adopted the cluster before the preview', async () => {
    show(['admin'])
    server.use(
      http.post('/v1/clusters/c1\\:adopt', () =>
        HttpResponse.json({ name: 'c1', origin: 'adopted', state: 'READY', env: 'prod' }),
      ),
    )
    const user = userEvent.setup()
    const dialog = await openForm(user)
    await preview(user, dialog)
    expect(await within(dialog).findByText(/is adopted already/)).toBeInTheDocument()
    expect(within(dialog).getByRole('link', { name: 'Open c1' })).toHaveAttribute(
      'href',
      '/clusters/c1',
    )
    expect(adoptButton(dialog)).toBeDisabled()
    expect(within(dialog).queryByRole('region', { name: 'Preview' })).not.toBeInTheDocument()
  })
})
