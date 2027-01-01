import { screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { delay, http, HttpResponse } from 'msw'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { server } from '../../test/msw'
import { renderWithProviders, useUser } from '../../test/utils'
import { DeleteInventoryDialog, InventoryDialog } from './inventory-dialog'

vi.mock('../../api/redirect', () => ({ redirectToLogin: vi.fn() }))

const loginAs = useUser

const cmdb = {
  name: 'cmdb',
  type: 'http',
  managed_in: 'api',
  url: 'https://cmdb.example.com/rm',
  interval_seconds: 3600,
  has_token: true,
  hidden: false,
  clusters: 2,
  revision: '',
  error: '',
  errors: {},
  last_attempt_at: null,
  last_success_at: null,
}
const result = {
  clusters: 42,
  with_kubeconfig: 40,
  errors: [{ name: 'C2', error: 'the name must be a DNS label' }],
  gone: [] as string[],
}

type Call = { method: string; path: string; body: unknown; ifMatch: string | null }
let calls: Call[] = []

beforeEach(() => {
  calls = []
  loginAs(['admin'])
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
const problem = (status: number, detail: string) =>
  HttpResponse.json({ title: 'x', status, detail }, { status })
const TEST = '/v1/inventories\\:test'

function add() {
  const onClose = vi.fn()
  const view = renderWithProviders(<InventoryDialog onClose={onClose} />)
  return { user: userEvent.setup(), onClose, ...view }
}

async function edit(row: Partial<typeof cmdb> = {}) {
  const onClose = vi.fn()
  server.use(
    http.get('/v1/inventories/cmdb', () =>
      HttpResponse.json({ ...cmdb, ...row }, { headers: { ETag: '"1"' } }),
    ),
  )
  renderWithProviders(<InventoryDialog name="cmdb" onClose={onClose} />)
  await screen.findByLabelText('URL')
  return { user: userEvent.setup(), onClose }
}

const box = (label: string) => screen.getByLabelText(label)
const button = (name: string) => screen.getByRole('button', { name })

describe('Add inventory', () => {
  it('sends every field, and no / at the end of the URL', async () => {
    answer('post', '/v1/inventories', () => HttpResponse.json(cmdb, { status: 201 }))
    const { user, onClose } = add()
    expect(button('Add')).toBeDisabled()
    await user.type(box('Name'), 'cmdb')
    await user.type(box('URL'), 'https://cmdb.example.com/rm/')
    await user.type(box('Token'), ' s3cret ')
    expect(box('Read every')).toHaveDisplayValue('1 hour')
    await user.selectOptions(box('Read every'), '6 hours')
    expect(box('Token')).toHaveAttribute('type', 'password')
    await user.click(button('Add'))
    await waitFor(() => expect(onClose).toHaveBeenCalled())
    expect(calls).toEqual([
      {
        method: 'POST',
        path: '/v1/inventories',
        ifMatch: null,
        body: {
          name: 'cmdb',
          url: 'https://cmdb.example.com/rm',
          interval_seconds: 21600,
          token: 's3cret',
        },
      },
    ])
  })

  it('checks the name and the URL before it sends them', async () => {
    const { user } = add()
    await user.type(box('Name'), 'Bad_Name')
    await user.type(box('URL'), 'ftp://cmdb.example.com')
    expect(screen.getByText('Use lower-case letters, digits and -.')).toBeInTheDocument()
    expect(screen.getByText('Enter a full http or https URL.')).toBeInTheDocument()
    expect(button('Add')).toBeDisabled()
    expect(button('Test')).toBeDisabled()
  })

  it('warns about http, also with no token', async () => {
    const { user } = add()
    await user.type(box('URL'), 'https://cmdb.example.com')
    expect(screen.queryByText(/plain text/)).not.toBeInTheDocument()
    await user.clear(box('URL'))
    await user.type(box('URL'), 'http://cmdb.example.com')
    expect(
      screen.getByText(/the token and the kubeconfigs are sent as plain text/),
    ).toBeInTheDocument()
  })

  it('shows why it was refused, and stays open', async () => {
    answer('post', '/v1/inventories', () =>
      problem(409, 'inventory cmdb is set in the server config; change it there'),
    )
    const { user, onClose } = add()
    await user.type(box('Name'), 'cmdb')
    await user.type(box('URL'), 'https://cmdb.example.com')
    await user.click(button('Add'))
    expect(await screen.findByText(/set in the server config/)).toBeInTheDocument()
    expect(onClose).not.toHaveBeenCalled()
  })
})

describe('Test', () => {
  it('shows what the inventory has, and forgets it when a field changes', async () => {
    answer('post', TEST, () => HttpResponse.json(result))
    const { user } = add()
    await user.type(box('URL'), 'https://cmdb.example.com')
    await user.type(box('Token'), 's3cret')
    await user.click(button('Test'))
    expect(
      await screen.findByText('42 clusters, 40 with a kubeconfig, 1 with an error'),
    ).toBeInTheDocument()
    const list = screen.getByRole('list', { name: 'Clusters with an error' })
    expect(within(list).getByText('C2')).toBeInTheDocument()
    expect(within(list).getByText('the name must be a DNS label')).toBeInTheDocument()
    expect(calls[0]?.body).toEqual({ url: 'https://cmdb.example.com', token: 's3cret' })
    await user.type(box('URL'), '/x')
    expect(screen.queryByText(/42 clusters/)).not.toBeInTheDocument()
  })

  it('ignores an answer for values that changed meanwhile', async () => {
    let done = false
    server.use(
      http.post(TEST, async () => {
        await delay(80)
        done = true
        return HttpResponse.json(result)
      }),
    )
    const { user } = add()
    await user.type(box('URL'), 'https://cmdb.example.com')
    await user.click(button('Test'))
    expect(await screen.findByText('Reading the inventory...')).toBeInTheDocument()
    await user.type(box('URL'), '/x')
    await waitFor(() => expect(done).toBe(true))
    await delay(30)
    expect(screen.queryByText(/42 clusters/)).not.toBeInTheDocument()
    expect(screen.queryByRole('alert')).not.toBeInTheDocument()
    expect(button('Test')).toBeEnabled()
  })

  it('shows why the inventory cannot be read', async () => {
    answer('post', TEST, () => problem(422, 'GET /clusters answered 401'))
    const { user } = add()
    await user.type(box('URL'), 'https://cmdb.example.com')
    await user.click(button('Test'))
    expect(await screen.findByText('GET /clusters answered 401')).toBeInTheDocument()
  })
})

describe('Edit inventory', () => {
  it('sends only what changed, with the ETag', async () => {
    answer('patch', '/v1/inventories/cmdb', () => HttpResponse.json(cmdb))
    const { user, onClose } = await edit()
    expect(screen.queryByLabelText('Name')).not.toBeInTheDocument()
    expect(screen.getByText('Leave empty to keep the stored token.')).toBeInTheDocument()
    expect(button('Save')).toBeDisabled()
    await user.selectOptions(box('Read every'), '15 minutes')
    await user.click(button('Save'))
    await waitFor(() => expect(onClose).toHaveBeenCalled())
    expect(calls).toEqual([
      {
        method: 'PATCH',
        path: '/v1/inventories/cmdb',
        ifMatch: '"1"',
        body: { interval_seconds: 900 },
      },
    ])
  })

  it('warns about a new URL, and the test names the clusters that are not there', async () => {
    answer('post', TEST, () => HttpResponse.json({ ...result, gone: ['c7', 'c8'] }))
    const { user } = await edit()
    await user.type(box('URL'), '2')
    expect(
      screen.getByText('The URL changed, so the stored token is removed. Enter it again.'),
    ).toBeInTheDocument()
    expect(screen.getByText(/are then marked missing. Nothing is deleted./)).toBeInTheDocument()
    await user.click(button('Test'))
    expect(await screen.findByText('c7, c8')).toBeInTheDocument()
    expect(calls[0]?.body).toEqual({ name: 'cmdb', url: 'https://cmdb.example.com/rm2' })
  })

  it('reloads after a 412, with the fields locked until then', async () => {
    answer('patch', '/v1/inventories/cmdb', () => problem(412, 'the object changed'))
    const { user } = await edit()
    await user.type(box('URL'), '-mine')
    await user.type(box('Token'), 'typed')
    await user.click(button('Save'))
    expect(await screen.findByText(/Someone else changed this inventory/)).toBeInTheDocument()
    server.use(
      http.get('/v1/inventories/cmdb', async () => {
        await delay(60)
        return HttpResponse.json(
          { ...cmdb, url: 'https://theirs.example.com' },
          { headers: { ETag: '"9"' } },
        )
      }),
    )
    await user.click(button('Reload'))
    await waitFor(() => expect(box('URL')).toBeDisabled())
    await waitFor(() => expect(box('URL')).toHaveValue('https://theirs.example.com'))
    expect(box('URL')).toBeEnabled()
    expect(box('Token')).toHaveValue('')
  })
})

describe('Delete inventory', () => {
  function del(props: Partial<Parameters<typeof DeleteInventoryDialog>[0]> = {}) {
    server.use(
      http.get('/v1/inventories/cmdb', () => HttpResponse.json(cmdb, { headers: { ETag: '"4"' } })),
    )
    const onClose = vi.fn()
    renderWithProviders(
      <DeleteInventoryDialog name="cmdb" clusters={2} onClose={onClose} {...props} />,
    )
    return onClose
  }

  it('says what happens to the clusters, and sends the ETag', async () => {
    answer('delete', '/v1/inventories/cmdb', () => new HttpResponse(null, { status: 204 }))
    const onClose = del()
    expect(screen.getByText(/2 clusters use it. They stay as they are/)).toBeInTheDocument()
    expect(screen.getByText(/leaves its ServiceAccount on the cluster/)).toBeInTheDocument()
    await waitFor(() => expect(button('Delete inventory')).toBeEnabled())
    await userEvent.setup().click(button('Delete inventory'))
    await waitFor(() => expect(onClose).toHaveBeenCalled())
    expect(calls).toEqual([
      { method: 'DELETE', path: '/v1/inventories/cmdb', ifMatch: '"4"', body: undefined },
    ])
  })

  it('speaks of one cluster', () => {
    del({ clusters: 1 })
    expect(
      screen.getByText(/1 cluster uses it. It stays as it is and keeps its/),
    ).toBeInTheDocument()
  })

  it('is short when no cluster uses it', () => {
    del({ clusters: 0 })
    expect(screen.getByText(/No cluster uses it./)).toBeInTheDocument()
    expect(screen.queryByText(/ServiceAccount/)).not.toBeInTheDocument()
  })

  it('says that a hidden one was not used', () => {
    del({ clusters: 0, hidden: true })
    expect(screen.getByText(/Nothing else changes/)).toBeInTheDocument()
  })
})

it('keeps no token in the page or the storage after it closes', async () => {
  answer('post', TEST, () => HttpResponse.json(result))
  const { user, unmount, client } = add()
  await user.type(box('URL'), 'https://cmdb.example.com')
  await user.type(box('Token'), 's3cret-token')
  await user.click(button('Test'))
  await screen.findByText(/42 clusters/)
  unmount()
  const kept = JSON.stringify([
    client
      .getQueryCache()
      .getAll()
      .map((q) => q.state),
    client
      .getMutationCache()
      .getAll()
      .map((m) => m.state),
    { ...localStorage },
    { ...sessionStorage },
  ])
  expect(kept).not.toContain('s3cret')
})

it('keeps no request with the token after a save', async () => {
  answer('post', '/v1/inventories', () => HttpResponse.json({ name: 'cmdb' }, { status: 201 }))
  const { user, unmount, client } = add()
  await user.type(box('Name'), 'cmdb')
  await user.type(box('URL'), 'https://cmdb.example.com')
  await user.type(box('Token'), 's3cret-token')
  await user.click(button('Add'))
  await waitFor(() => expect(calls).toHaveLength(1))
  unmount()
  await waitFor(() => expect(client.getMutationCache().getAll()).toHaveLength(0))
})
