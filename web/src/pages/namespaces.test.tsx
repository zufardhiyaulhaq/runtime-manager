import { screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { http, HttpResponse } from 'msw'
import { Route, Routes } from 'react-router'
import { describe, expect, it, vi } from 'vitest'
import { server } from '../test/msw'
import { renderWithProviders, useUser } from '../test/utils'
import { NamespacesTab } from './cluster-tabs'

vi.mock('../api/redirect', () => ({ redirectToLogin: vi.fn() }))

type Row = {
  name: string
  labels?: Record<string, string>
  annotations?: Record<string, string>
  desired: boolean
}

const row = (name: string, desired = true, labels: Record<string, string> = {}): Row => ({
  name,
  labels,
  annotations: {},
  desired,
})

type Sent = { method: string; ifMatch: string | null; body?: unknown }

// mock serves the list and one GET per row. It counts list reads and
// records each PUT and DELETE.
function mock(rows: Row[], etag = '"4"') {
  const seen = { lists: 0, gets: 0, sent: [] as Sent[] }
  server.use(
    http.get('/v1/clusters/c1/namespaces', () => {
      seen.lists++
      return HttpResponse.json({ items: rows.map((r) => ({ cluster: 'c1', ...r })) })
    }),
    http.get('/v1/clusters/c1/namespaces/:ns', ({ params }) => {
      seen.gets++
      const r = rows.find((x) => x.name === params.ns)
      if (!r) return HttpResponse.json({ detail: 'not found' }, { status: 404 })
      return HttpResponse.json({ cluster: 'c1', ...r }, { headers: { ETag: etag } })
    }),
  )
  return seen
}

function onPut(seen: ReturnType<typeof mock>, answer: () => Response) {
  server.use(
    http.put('/v1/clusters/c1/namespaces/:ns', async ({ request }) => {
      seen.sent.push({
        method: 'PUT',
        ifMatch: request.headers.get('If-Match'),
        body: await request.json(),
      })
      return answer()
    }),
  )
}

function onDelete(seen: ReturnType<typeof mock>, answer: () => Response) {
  server.use(
    http.delete('/v1/clusters/c1/namespaces/:ns', ({ request }) => {
      seen.sent.push({ method: 'DELETE', ifMatch: request.headers.get('If-Match') })
      return answer()
    }),
  )
}

// loginAs is a test helper, not a hook. A write reads /v1/me for its CSRF
// token first.
const loginAs = useUser

function show(canWrite: boolean) {
  loginAs(canWrite ? ['operator'] : ['viewer'])
  return renderWithProviders(
    <Routes>
      <Route path="/clusters/:c" element={<NamespacesTab cluster="c1" canWrite={canWrite} />} />
      <Route path="/operations/:id" element={<p>operation page</p>} />
    </Routes>,
    '/clusters/c1',
  )
}

describe('NamespacesTab', () => {
  it('shows a viewer the rows and no action', async () => {
    mock([row('team-a', true, { team: 'a' }), row('old', false)])
    show(false)
    expect(await screen.findByText('team-a')).toBeInTheDocument()
    expect(screen.getByText('team=a')).toBeInTheDocument()
    expect(screen.getByText('old')).toBeInTheDocument()
    for (const name of [/create namespace/i, /^edit/i, /stop managing/i, /manage again/i]) {
      expect(screen.queryByRole('button', { name })).not.toBeInTheDocument()
    }
  })

  it('says that runtime-manager never deletes a namespace', async () => {
    mock([])
    show(false)
    expect(await screen.findByText(/never deletes a namespace/i)).toBeInTheDocument()
  })

  it('creates a namespace with no If-Match and reloads the list', async () => {
    const seen = mock([])
    onPut(seen, () => HttpResponse.json({ cluster: 'c1', name: 'team-a' }, { status: 201 }))
    show(true)
    const user = userEvent.setup()
    await user.click(await screen.findByRole('button', { name: 'Create namespace' }))
    const dialog = await screen.findByRole('dialog', { name: 'Create namespace' })

    expect(within(dialog).getByText(/argocd\.argoproj\.io\//)).toBeInTheDocument()
    expect(within(dialog).getByText(/helm\.sh\//)).toBeInTheDocument()
    expect(within(dialog).getByText(/already exists on the cluster/i)).toBeInTheDocument()
    expect(within(dialog).getByText(/change each other's labels/i)).toBeInTheDocument()

    await user.type(within(dialog).getByLabelText('Name'), 'team-a')
    await user.click(within(dialog).getByRole('button', { name: 'Add label' }))
    await user.type(within(dialog).getByLabelText('Label key 1'), 'team')
    await user.type(within(dialog).getByLabelText('Label value 1'), 'a')
    await user.click(within(dialog).getByRole('button', { name: 'Add annotation' }))
    await user.type(within(dialog).getByLabelText('Annotation key 1'), 'owner')
    await user.type(within(dialog).getByLabelText('Annotation value 1'), 'platform')
    const lists = seen.lists
    await user.click(within(dialog).getByRole('button', { name: 'Create' }))

    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument())
    expect(seen.sent).toEqual([
      {
        method: 'PUT',
        ifMatch: null,
        body: { labels: { team: 'a' }, annotations: { owner: 'platform' } },
      },
    ])
    await waitFor(() => expect(seen.lists).toBeGreaterThan(lists))
  })

  it('refuses a name that is not a DNS label before it sends', async () => {
    mock([])
    show(true)
    const user = userEvent.setup()
    await user.click(await screen.findByRole('button', { name: 'Create namespace' }))
    const dialog = await screen.findByRole('dialog', { name: 'Create namespace' })
    await user.type(within(dialog).getByLabelText('Name'), 'Team_A')
    expect(within(dialog).getByRole('button', { name: 'Create' })).toBeDisabled()
  })

  it('shows the detail of a 422 in the dialog', async () => {
    const seen = mock([])
    onPut(seen, () =>
      HttpResponse.json(
        { title: 'name is protected', detail: 'kube-system is a protected namespace' },
        { status: 422 },
      ),
    )
    show(true)
    const user = userEvent.setup()
    await user.click(await screen.findByRole('button', { name: 'Create namespace' }))
    const dialog = await screen.findByRole('dialog', { name: 'Create namespace' })
    await user.type(within(dialog).getByLabelText('Name'), 'kube-system')
    await user.click(within(dialog).getByRole('button', { name: 'Create' }))
    expect(
      await within(dialog).findByText('kube-system is a protected namespace'),
    ).toBeInTheDocument()
  })

  it('edits with the ETag of the row it read', async () => {
    const seen = mock([row('team-a', true, { team: 'a' })])
    onPut(seen, () => HttpResponse.json({ cluster: 'c1', name: 'team-a' }))
    show(true)
    const user = userEvent.setup()
    await user.click(await screen.findByRole('button', { name: 'Edit team-a' }))
    const dialog = await screen.findByRole('dialog', { name: 'Edit team-a' })
    const value = await within(dialog).findByLabelText('Label value 1')
    expect(value).toHaveValue('a')
    await user.clear(value)
    await user.type(value, 'b')
    await user.click(within(dialog).getByRole('button', { name: 'Save' }))

    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument())
    expect(seen.sent).toEqual([
      { method: 'PUT', ifMatch: '"4"', body: { labels: { team: 'b' }, annotations: {} } },
    ])
  })

  it('says that someone else changed it on a 412, and reloads', async () => {
    const seen = mock([row('team-a', true, { team: 'a' })])
    onPut(seen, () => HttpResponse.json({ detail: 'stale' }, { status: 412 }))
    show(true)
    const user = userEvent.setup()
    await user.click(await screen.findByRole('button', { name: 'Edit team-a' }))
    const dialog = await screen.findByRole('dialog', { name: 'Edit team-a' })
    const value = await within(dialog).findByLabelText('Label value 1')
    await user.type(value, 'x')
    await user.click(within(dialog).getByRole('button', { name: 'Save' }))

    expect(await within(dialog).findByText(/someone else changed/i)).toBeInTheDocument()
    expect(seen.gets).toBe(1)
    await user.click(within(dialog).getByRole('button', { name: 'Reload' }))
    await waitFor(() => expect(seen.gets).toBe(2))
    await waitFor(() => expect(within(dialog).getByLabelText('Label value 1')).toHaveValue('a'))
    expect(within(dialog).queryByText(/someone else changed/i)).not.toBeInTheDocument()
  })

  it('keeps Save off while Reload reads, then saves with the new ETag', async () => {
    const seen = mock([row('team-a', true, { team: 'a' })])
    let puts = 0
    onPut(seen, () =>
      ++puts === 1
        ? HttpResponse.json({ detail: 'stale' }, { status: 412 })
        : HttpResponse.json({ cluster: 'c1', name: 'team-a' }),
    )
    show(true)
    const user = userEvent.setup()
    await user.click(await screen.findByRole('button', { name: 'Edit team-a' }))
    const dialog = await screen.findByRole('dialog', { name: 'Edit team-a' })
    await user.type(await within(dialog).findByLabelText('Label value 1'), 'x')
    await user.click(within(dialog).getByRole('button', { name: 'Save' }))
    expect(await within(dialog).findByText(/someone else changed/i)).toBeInTheDocument()

    // The next GET waits until the test lets it answer, with a new ETag.
    let answer = () => {}
    const gate = new Promise<void>((resolve) => (answer = resolve))
    server.use(
      http.get('/v1/clusters/c1/namespaces/:ns', async () => {
        seen.gets++
        await gate
        return HttpResponse.json(
          { cluster: 'c1', ...row('team-a', true, { team: 'b' }) },
          { headers: { ETag: '"5"' } },
        )
      }),
    )
    await user.click(within(dialog).getByRole('button', { name: 'Reload' }))
    await waitFor(() => expect(seen.gets).toBe(2))
    expect(within(dialog).getByRole('button', { name: 'Save' })).toBeDisabled()

    answer()
    await waitFor(() => expect(within(dialog).getByLabelText('Label value 1')).toHaveValue('b'))
    const save = within(dialog).getByRole('button', { name: 'Save' })
    await waitFor(() => expect(save).toBeEnabled())
    await user.click(save)
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument())
    expect(seen.sent.map((x) => x.ifMatch)).toEqual(['"4"', '"5"'])
  })

  it('locks the fields while Reload reads, so the save starts from the new row', async () => {
    const seen = mock([row('team-a', true, { team: 'a' })])
    let puts = 0
    onPut(seen, () =>
      ++puts === 1
        ? HttpResponse.json({ detail: 'stale' }, { status: 412 })
        : HttpResponse.json({ cluster: 'c1', name: 'team-a' }),
    )
    show(true)
    const user = userEvent.setup()
    await user.click(await screen.findByRole('button', { name: 'Edit team-a' }))
    const dialog = await screen.findByRole('dialog', { name: 'Edit team-a' })
    await user.type(await within(dialog).findByLabelText('Label value 1'), 'x')
    await user.click(within(dialog).getByRole('button', { name: 'Save' }))
    expect(await within(dialog).findByText(/someone else changed/i)).toBeInTheDocument()

    let answer = () => {}
    const gate = new Promise<void>((resolve) => (answer = resolve))
    server.use(
      http.get('/v1/clusters/c1/namespaces/:ns', async () => {
        seen.gets++
        await gate
        return HttpResponse.json(
          { cluster: 'c1', ...row('team-a', true, { team: 'b' }) },
          { headers: { ETag: '"5"' } },
        )
      }),
    )
    await user.click(within(dialog).getByRole('button', { name: 'Reload' }))
    await waitFor(() => expect(seen.gets).toBe(2))
    // Typing now would build the body from the old row.
    expect(within(dialog).getByLabelText('Label value 1')).toBeDisabled()
    expect(within(dialog).getByLabelText('Label key 1')).toBeDisabled()
    expect(within(dialog).getByRole('button', { name: 'Add label' })).toBeDisabled()

    answer()
    const value = within(dialog).getByLabelText('Label value 1')
    await waitFor(() => expect(value).toBeEnabled())
    expect(value).toHaveValue('b')
    await user.type(value, 'y')
    const save = within(dialog).getByRole('button', { name: 'Save' })
    await waitFor(() => expect(save).toBeEnabled())
    await user.click(save)
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument())
    expect(seen.sent[1]).toMatchObject({ ifMatch: '"5"', body: { labels: { team: 'by' } } })
  })

  it('keeps Stop managing off while Reload reads, then sends the new ETag', async () => {
    const seen = mock([row('team-a')])
    let deletes = 0
    onDelete(seen, () =>
      ++deletes === 1
        ? HttpResponse.json({ detail: 'stale' }, { status: 412 })
        : new HttpResponse(null, { status: 204 }),
    )
    show(true)
    const user = userEvent.setup()
    await user.click(await screen.findByRole('button', { name: 'Stop managing team-a' }))
    const dialog = await screen.findByRole('dialog', { name: 'Stop managing team-a' })
    const confirm = within(dialog).getByRole('button', { name: 'Stop managing' })
    await waitFor(() => expect(confirm).toBeEnabled())
    await user.click(confirm)
    expect(await within(dialog).findByText(/someone else changed/i)).toBeInTheDocument()

    let answer = () => {}
    const gate = new Promise<void>((resolve) => (answer = resolve))
    server.use(
      http.get('/v1/clusters/c1/namespaces/:ns', async () => {
        seen.gets++
        await gate
        return HttpResponse.json({ cluster: 'c1', ...row('team-a') }, { headers: { ETag: '"5"' } })
      }),
    )
    await user.click(within(dialog).getByRole('button', { name: 'Reload' }))
    await waitFor(() => expect(seen.gets).toBe(2))
    expect(within(dialog).getByRole('button', { name: 'Stop managing' })).toBeDisabled()

    answer()
    const again = within(dialog).getByRole('button', { name: 'Stop managing' })
    await waitFor(() => expect(again).toBeEnabled())
    await user.click(again)
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument())
    expect(seen.sent.map((x) => x.ifMatch)).toEqual(['"4"', '"5"'])
  })

  it('ties the name hint to the name input', async () => {
    mock([])
    show(true)
    const user = userEvent.setup()
    await user.click(await screen.findByRole('button', { name: 'Create namespace' }))
    const dialog = await screen.findByRole('dialog', { name: 'Create namespace' })
    expect(within(dialog).getByLabelText('Name')).toHaveAccessibleDescription(
      /lower-case letters, digits and -/,
    )
  })

  it('stops managing with If-Match and closes on 204', async () => {
    const seen = mock([row('team-a')])
    onDelete(seen, () => new HttpResponse(null, { status: 204 }))
    show(true)
    const user = userEvent.setup()
    await user.click(await screen.findByRole('button', { name: 'Stop managing team-a' }))
    const dialog = await screen.findByRole('dialog', { name: 'Stop managing team-a' })
    expect(
      within(dialog).getByText(/namespace and its workloads stay on the cluster/i),
    ).toBeInTheDocument()
    const confirm = within(dialog).getByRole('button', { name: 'Stop managing' })
    await waitFor(() => expect(confirm).toBeEnabled())
    const lists = seen.lists
    await user.click(confirm)

    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument())
    expect(seen.sent).toEqual([{ method: 'DELETE', ifMatch: '"4"' }])
    await waitFor(() => expect(seen.lists).toBeGreaterThan(lists))
  })

  it('links to the Operation when an approval holds the stop', async () => {
    const seen = mock([row('team-a')])
    onDelete(seen, () =>
      HttpResponse.json(
        { operation: { id: 'op1', kind: 'namespace-delete', state: 'WAITING_APPROVAL' } },
        { status: 202 },
      ),
    )
    show(true)
    const user = userEvent.setup()
    await user.click(await screen.findByRole('button', { name: 'Stop managing team-a' }))
    const dialog = await screen.findByRole('dialog', { name: 'Stop managing team-a' })
    const confirm = within(dialog).getByRole('button', { name: 'Stop managing' })
    await waitFor(() => expect(confirm).toBeEnabled())
    await user.click(confirm)

    const link = await screen.findByRole('link', { name: /operation/i })
    expect(link).toHaveAttribute('href', '/operations/op1')
    expect(screen.getByText(/approval/i)).toBeInTheDocument()
  })

  it('sorts not-managed rows last, greys them, and manages one again', async () => {
    const seen = mock([row('old', false, { team: 'o' }), row('zeta'), row('alpha')], '"9"')
    onPut(seen, () => HttpResponse.json({ cluster: 'c1', name: 'old' }))
    show(true)
    const user = userEvent.setup()
    const table = await screen.findByRole('table', { name: 'Namespaces' })
    const names = within(table)
      .getAllByRole('row')
      .slice(1)
      .map((r) => within(r).getAllByRole('cell')[0].textContent)
    expect(names).toEqual(['alpha', 'zeta', 'old'])

    const old = within(table).getAllByRole('row')[3]
    expect(old).toHaveAttribute('data-managed', 'false')
    expect(old.className).toMatch(/text-muted-foreground/)
    expect(within(old).getByText('Not managed')).toBeInTheDocument()
    expect(within(old).queryByRole('button', { name: /edit/i })).not.toBeInTheDocument()
    expect(within(old).queryByRole('button', { name: /stop managing/i })).not.toBeInTheDocument()

    await user.click(within(old).getByRole('button', { name: 'Manage again old' }))
    const dialog = await screen.findByRole('dialog', { name: 'Manage old again' })
    expect(await within(dialog).findByLabelText('Label value 1')).toHaveValue('o')
    await user.click(within(dialog).getByRole('button', { name: 'Manage again' }))

    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument())
    expect(seen.sent).toEqual([
      { method: 'PUT', ifMatch: '"9"', body: { labels: { team: 'o' }, annotations: {} } },
    ])
  })
})
