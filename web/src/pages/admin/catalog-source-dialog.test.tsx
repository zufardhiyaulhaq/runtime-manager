import { screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { delay, http, HttpResponse } from 'msw'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { server } from '../../test/msw'
import { renderWithProviders, useUser } from '../../test/utils'
import { DeleteSourceDialog, SourceDialog } from './catalog-source-dialog'

vi.mock('../../api/redirect', () => ({ redirectToLogin: vi.fn() }))

const loginAs = useUser

const git = {
  name: 'platform',
  type: 'git',
  managed_in: 'api',
  url: 'https://git.example.com/c.git',
  branch: 'main',
  path: 'catalog',
  interval_seconds: 300,
  has_token: true,
  hidden: false,
  revision: 'abc1234def',
  error: '',
  errors: {},
  last_attempt_at: null,
  last_success_at: null,
}
const result = {
  revision: 'r1',
  addons: [
    { name: 'ingress', versions: 3, overlays: 0, error: '' },
    { name: 'dns', versions: 1, overlays: 1, error: '' },
    { name: 'vault', versions: 1, overlays: 0, error: 'owned by api' },
  ],
  gone: [] as string[],
}

type Call = { method: string; path: string; body: unknown; ifMatch: string | null }
let calls: Call[] = []

beforeEach(() => {
  calls = []
  loginAs(['admin'])
})

// answer records each write and gives it this answer.
function answer(method: 'post' | 'patch' | 'delete', path: string | RegExp, res: () => Response) {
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
const TEST = '/v1/catalog-sources\\:test'

function add() {
  const onClose = vi.fn()
  const view = renderWithProviders(<SourceDialog onClose={onClose} />)
  return { user: userEvent.setup(), onClose, ...view }
}

async function edit(row: Partial<typeof git> = {}) {
  const onClose = vi.fn()
  let reads = 0
  server.use(
    http.get('/v1/catalog-sources/platform', () => {
      reads++
      return HttpResponse.json(
        { ...git, ...row, ...(reads > 1 ? { path: 'from-reload' } : {}) },
        { headers: { ETag: `"${reads}"` } },
      )
    }),
  )
  const view = renderWithProviders(<SourceDialog name="platform" onClose={onClose} />)
  await screen.findByLabelText('URL')
  return { user: userEvent.setup(), onClose, ...view }
}

const box = (label: string) => screen.getByLabelText(label)
const button = (name: string) => screen.getByRole('button', { name })

describe('Add catalog source', () => {
  it('adds a git source with every field', async () => {
    answer('post', '/v1/catalog-sources', () => HttpResponse.json(git, { status: 201 }))
    const { user, onClose } = add()
    expect(button('Add')).toBeDisabled()
    await user.type(box('Name'), 'platform')
    await user.type(box('URL'), 'https://git.example.com/c.git')
    await user.type(box('Folder'), 'catalog')
    await user.type(box('Token'), ' s3cret ')
    await user.selectOptions(box('Read every'), '1 hour')
    expect(box('Token')).toHaveAttribute('type', 'password')
    await user.click(button('Add'))
    await waitFor(() => expect(onClose).toHaveBeenCalled())
    expect(calls).toEqual([
      {
        method: 'POST',
        path: '/v1/catalog-sources',
        ifMatch: null,
        body: {
          name: 'platform',
          type: 'git',
          url: 'https://git.example.com/c.git',
          branch: 'main',
          path: 'catalog',
          interval_seconds: 3600,
          token: 's3cret',
        },
      },
    ])
  })

  it('has no branch and folder for HTTP, and no token when it is empty', async () => {
    answer('post', '/v1/catalog-sources', () => HttpResponse.json(git, { status: 201 }))
    const { user, onClose } = add()
    await user.type(box('Folder'), 'catalog')
    await user.click(screen.getByRole('radio', { name: 'HTTP' }))
    expect(screen.queryByLabelText('Branch')).not.toBeInTheDocument()
    expect(screen.queryByLabelText('Folder')).not.toBeInTheDocument()
    await user.type(box('Name'), 'svc')
    await user.type(box('URL'), 'http://catalog.example.com')
    await user.click(button('Add'))
    await waitFor(() => expect(onClose).toHaveBeenCalled())
    expect(calls[0]?.body).toEqual({
      name: 'svc',
      type: 'http',
      url: 'http://catalog.example.com',
      interval_seconds: 300,
    })
  })

  it('checks the name and the URL before it sends them', async () => {
    const { user } = add()
    await user.type(box('Name'), 'Bad_Name')
    await user.type(box('URL'), 'http://git.example.com/c.git')
    expect(screen.getByText('Use lower-case letters, digits and -.')).toBeInTheDocument()
    expect(screen.getByText('Enter a full https URL.')).toBeInTheDocument()
    expect(button('Add')).toBeDisabled()
    expect(button('Test')).toBeDisabled()
    await user.click(screen.getByRole('radio', { name: 'HTTP' }))
    expect(screen.queryByText(/Enter a full/)).not.toBeInTheDocument()
  })

  it('warns when a token goes over http', async () => {
    const { user } = add()
    await user.click(screen.getByRole('radio', { name: 'HTTP' }))
    await user.type(box('URL'), 'http://catalog.example.com')
    expect(screen.queryByText(/plain text/)).not.toBeInTheDocument()
    await user.type(box('Token'), 'x')
    expect(screen.getByText(/plain text/)).toBeInTheDocument()
  })

  it('shows why it was refused, and stays open', async () => {
    answer('post', '/v1/catalog-sources', () =>
      problem(409, 'source platform is set in the server config; change it there'),
    )
    const { user, onClose } = add()
    await user.type(box('Name'), 'platform')
    await user.type(box('URL'), 'https://git.example.com/c.git')
    await user.click(button('Add'))
    expect(await screen.findByText(/set in the server config/)).toBeInTheDocument()
    expect(onClose).not.toHaveBeenCalled()
  })
})

describe('Test', () => {
  it('shows what the source holds, and forgets it when a field changes', async () => {
    answer('post', TEST, () => HttpResponse.json(result))
    const { user } = add()
    await user.type(box('URL'), 'https://git.example.com/c.git')
    await user.type(box('Token'), 's3cret')
    await user.click(button('Test'))
    expect(await screen.findByText('3 addons found, 1 with an error')).toBeInTheDocument()
    const list = screen.getByRole('list', { name: 'Addons found' })
    expect(within(list).getByText('3 versions')).toBeInTheDocument()
    expect(within(list).getByText('1 version')).toBeInTheDocument()
    expect(within(list).getByText('owned by api')).toBeInTheDocument()
    expect(calls[0]?.body).toEqual({
      type: 'git',
      url: 'https://git.example.com/c.git',
      branch: 'main',
      path: '',
      token: 's3cret',
    })
    await user.type(box('Folder'), 'x')
    expect(screen.queryByText(/addons found/)).not.toBeInTheDocument()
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
    await user.type(box('URL'), 'https://git.example.com/c.git')
    await user.click(button('Test'))
    expect(await screen.findByText('Reading the source...')).toBeInTheDocument()
    await user.type(box('Folder'), 'x')
    await waitFor(() => expect(done).toBe(true))
    await delay(30)
    expect(screen.queryByText(/addons found/)).not.toBeInTheDocument()
    expect(screen.queryByText('Reading the source...')).not.toBeInTheDocument()
    expect(screen.queryByRole('alert')).not.toBeInTheDocument()
    expect(button('Test')).toBeEnabled()
  })

  it('shows why the source cannot be read', async () => {
    answer('post', TEST, () => problem(422, 'no addons/<addon>/ folder under the source path'))
    const { user } = add()
    await user.type(box('URL'), 'https://git.example.com/c.git')
    await user.click(button('Test'))
    expect(await screen.findByText(/no addons\/<addon>\/ folder/)).toBeInTheDocument()
  })
})

describe('Edit catalog source', () => {
  it('sends only what changed, with the ETag, and keeps the token', async () => {
    answer('patch', '/v1/catalog-sources/platform', () => HttpResponse.json(git))
    const { user, onClose } = await edit()
    expect(screen.queryByLabelText('Name')).not.toBeInTheDocument()
    expect(screen.queryByRole('radio')).not.toBeInTheDocument()
    expect(box('Token')).toHaveValue('')
    expect(screen.getByText('Leave empty to keep the stored token.')).toBeInTheDocument()
    expect(button('Save')).toBeDisabled()
    await user.selectOptions(box('Read every'), '15 minutes')
    expect(screen.queryByText(/nobody can install them/)).not.toBeInTheDocument()
    await user.click(button('Save'))
    await waitFor(() => expect(onClose).toHaveBeenCalled())
    expect(calls).toEqual([
      {
        method: 'PATCH',
        path: '/v1/catalog-sources/platform',
        ifMatch: '"1"',
        body: { interval_seconds: 900 },
      },
    ])
  })

  it('shows an interval that is not in the list', async () => {
    await edit({ interval_seconds: 90 })
    expect(box('Read every')).toHaveDisplayValue('90 seconds')
  })

  it('warns about a new place, and the test names the addons that are not there', async () => {
    answer('post', TEST, () => HttpResponse.json({ ...result, gone: ['cert', 'loki'] }))
    const { user } = await edit()
    await user.type(box('Folder'), '/new')
    expect(screen.getByText(/nobody can install them/)).toBeInTheDocument()
    await user.click(button('Test'))
    expect(await screen.findByText(/cert, loki/)).toBeInTheDocument()
    expect(calls[0]?.body).toEqual({
      name: 'platform',
      type: 'git',
      url: 'https://git.example.com/c.git',
      branch: 'main',
      path: 'catalog/new',
    })
  })

  it('says that a new URL removes the token, but not for a / at the end', async () => {
    answer('patch', '/v1/catalog-sources/platform', () => HttpResponse.json(git))
    const { user, onClose } = await edit()
    await user.type(box('URL'), '/')
    expect(screen.getByText('Leave empty to keep the stored token.')).toBeInTheDocument()
    expect(button('Save')).toBeDisabled()
    await user.type(box('URL'), 'x')
    expect(
      screen.getByText('The URL changed, so the stored token is removed. Enter it again.'),
    ).toBeInTheDocument()
    expect(screen.queryByRole('checkbox', { name: 'Remove token' })).not.toBeInTheDocument()
    await user.type(box('Token'), 'new')
    await user.click(button('Save'))
    await waitFor(() => expect(onClose).toHaveBeenCalled())
    expect(calls[0]?.body).toEqual({ url: 'https://git.example.com/c.git/x', token: 'new' })
  })

  it('removes the token', async () => {
    answer('patch', '/v1/catalog-sources/platform', () => HttpResponse.json(git))
    const { user, onClose } = await edit()
    await user.click(screen.getByRole('checkbox', { name: 'Remove token' }))
    expect(box('Token')).toBeDisabled()
    await user.click(button('Save'))
    await waitFor(() => expect(onClose).toHaveBeenCalled())
    expect(calls[0]?.body).toEqual({ token: '' })
  })

  it('has no Remove token when there is none', async () => {
    await edit({ has_token: false })
    expect(screen.queryByRole('checkbox', { name: 'Remove token' })).not.toBeInTheDocument()
    expect(screen.queryByText('Leave empty to keep the stored token.')).not.toBeInTheDocument()
  })

  it('reloads after a 412, with the fields locked until then', async () => {
    answer('patch', '/v1/catalog-sources/platform', () => problem(412, 'the object changed'))
    const { user } = await edit()
    await user.type(box('Folder'), '-mine')
    await user.type(box('Token'), 'typed')
    await user.click(button('Save'))
    expect(await screen.findByText(/Someone else changed this source/)).toBeInTheDocument()
    server.use(
      http.get('/v1/catalog-sources/platform', async () => {
        await delay(60)
        return HttpResponse.json({ ...git, path: 'theirs' }, { headers: { ETag: '"9"' } })
      }),
    )
    await user.click(button('Reload'))
    await waitFor(() => expect(box('Folder')).toBeDisabled())
    await waitFor(() => expect(box('Folder')).toHaveValue('theirs'))
    expect(box('Folder')).toBeEnabled()
    expect(box('Token')).toHaveValue('')
    answer('patch', '/v1/catalog-sources/platform', () => HttpResponse.json(git))
    await user.type(box('Folder'), '2')
    await user.click(button('Save'))
    await waitFor(() => expect(calls).toHaveLength(2))
    expect(calls[1]).toMatchObject({ ifMatch: '"9"', body: { path: 'theirs2' } })
  })
})

describe('Delete catalog source', () => {
  it('says what stays, and sends the ETag', async () => {
    server.use(
      http.get('/v1/catalog-sources/platform', () =>
        HttpResponse.json(git, { headers: { ETag: '"4"' } }),
      ),
    )
    answer('delete', '/v1/catalog-sources/platform', () => new HttpResponse(null, { status: 204 }))
    const onClose = vi.fn()
    renderWithProviders(<DeleteSourceDialog name="platform" onClose={onClose} />)
    expect(
      screen.getByText(
        /The addons stay in the catalog and keep running. You can then edit them in the UI./,
      ),
    ).toBeInTheDocument()
    await waitFor(() => expect(button('Delete source')).toBeEnabled())
    await userEvent.setup().click(button('Delete source'))
    await waitFor(() => expect(onClose).toHaveBeenCalled())
    expect(calls).toEqual([
      { method: 'DELETE', path: '/v1/catalog-sources/platform', ifMatch: '"4"', body: undefined },
    ])
  })
})

it('says that the addons of a hidden source belong to the server config', () => {
  renderWithProviders(<DeleteSourceDialog name="platform" hidden onClose={vi.fn()} />)
  expect(screen.getByText(/Nothing else changes/)).toBeInTheDocument()
  expect(screen.queryByText(/edit them in the UI/)).not.toBeInTheDocument()
})

it('keeps no token in the page or the storage after it closes', async () => {
  answer('post', TEST, () => HttpResponse.json(result))
  const { user, unmount, client } = add()
  await user.type(box('URL'), 'https://git.example.com/c.git')
  await user.type(box('Token'), 's3cret-token')
  await user.click(button('Test'))
  await screen.findByText(/addons found/)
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
  expect(document.body.innerHTML).not.toContain('s3cret')
})
