import { screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { http, HttpResponse } from 'msw'
import { Route, Routes } from 'react-router'
import { describe, expect, it, vi } from 'vitest'
import { server } from '../../test/msw'
import { renderWithProviders, useUser, type Role } from '../../test/utils'
import Addon from './addon'

vi.mock('../../api/redirect', () => ({ redirectToLogin: vi.fn() }))

// useUser is a test helper, not a hook.
const loginAs = useUser

type Row = Record<string, unknown>

const version = (v: string, status: string): Row => ({
  addon: 'web',
  version: v,
  artifact: { repo_url: 'https://charts.example.com', chart: 'web', target_revision: v },
  default_values: { replicas: 2 },
  values_schema: { type: 'object' },
  k8s_min: '1.30',
  k8s_max: '',
  status,
})

const overlay = (name: string): Row => ({
  addon: 'web',
  name,
  selector: 'env=prod',
  priority: 10,
  values: { replicas: 5 },
  source: 'api',
})

type Opts = {
  source?: string
  sources?: string[]
  versions?: Row[]
  overlays?: Row[]
  name?: string
}

function mock(o: Opts = {}) {
  const versions = o.versions ?? [version('1.0.0', 'default'), version('0.9.0', 'deprecated')]
  server.use(
    http.get('/v1/addons/web', () =>
      HttpResponse.json(
        {
          name: 'web',
          category: 'ingress',
          type: 'argocd-helm',
          target_namespace: 'web',
          depends_on: ['dns'],
          allow_freeform_values: false,
          install_selector: '',
          uninstall_policy: 'cascade',
          source: o.source ?? 'api',
        },
        { headers: { ETag: '"4"' } },
      ),
    ),
    http.get('/v1/catalog-sources', () =>
      HttpResponse.json({ items: (o.sources ?? []).map((name) => ({ name })) }),
    ),
    http.get('/v1/addons/web/versions', () => HttpResponse.json({ items: versions })),
    http.get('/v1/addons/web/versions/:v', ({ params }) =>
      HttpResponse.json(
        versions.find((x) => x.version === params.v),
        {
          headers: { ETag: '"9"' },
        },
      ),
    ),
    http.get('/v1/addons/web/overlays', () =>
      HttpResponse.json({ items: o.overlays ?? [overlay('prod')] }),
    ),
    http.get('/v1/addons/web/overlays/:o', ({ params }) =>
      HttpResponse.json(overlay(String(params.o)), { headers: { ETag: '"6"' } }),
    ),
    http.get('/v1/audit', ({ request }) => {
      expect(new URL(request.url).searchParams.get('object')).toBe('addon/web')
      return HttpResponse.json({
        items: [
          {
            id: 1,
            at: '2026-12-01T10:00:00Z',
            actor: 'user:a@example.com',
            action: 'update',
            object_kind: 'addon',
            object_key: 'web',
          },
        ],
      })
    }),
  )
}

function show(roles: Role[], opts: Opts = {}, route = '/admin/addons/web') {
  loginAs(roles)
  mock(opts)
  return renderWithProviders(
    <Routes>
      <Route path="/admin/addons" element={<p>addons list</p>} />
      <Route path="/admin/addons/:a" element={<Addon />} />
    </Routes>,
    route,
  )
}

const saveEffect = (clusters: string) =>
  `The values of every instance of web on ${clusters} change within about a minute, with no approval and no preview. Objects that the new values turn off are deleted.`

const row = (table: HTMLElement, text: RegExp) => within(table).getByRole('row', { name: text })

describe('Addon page, an addon of the API', () => {
  it('shows the addon and its versions with status badges', async () => {
    show(['admin'])
    const table = await screen.findByRole('table', { name: 'Versions' })
    expect(within(row(table, /1\.0\.0/)).getByText('Default')).toBeInTheDocument()
    expect(within(row(table, /0\.9\.0/)).getByText('Deprecated')).toBeInTheDocument()
    expect(screen.getByText('ingress')).toBeInTheDocument()
    expect(screen.queryByText(/Owned by catalog source/)).not.toBeInTheDocument()
  })

  it('edits the addon with the ETag it read and sends only what changed', async () => {
    show(['admin'])
    let ifMatch: string | null = null
    let body: unknown
    server.use(
      http.patch('/v1/addons/web', async ({ request }) => {
        ifMatch = request.headers.get('If-Match')
        body = await request.json()
        return HttpResponse.json({ name: 'web' }, { headers: { ETag: '"5"' } })
      }),
    )
    const user = userEvent.setup()
    await user.click(await screen.findByRole('button', { name: 'Edit addon' }))
    const dialog = await screen.findByRole('dialog')
    const cat = within(dialog).getByLabelText('Category')
    await user.clear(cat)
    await user.type(cat, 'edge')
    await user.click(within(dialog).getByRole('button', { name: 'Save' }))
    await screen.findByRole('button', { name: 'Edit addon' })
    expect(ifMatch).toBe('"4"')
    expect(body).toEqual({ category: 'edge' })
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
  })

  it('says someone else changed it on a 412', async () => {
    show(['admin'])
    server.use(
      http.patch('/v1/addons/web', () =>
        HttpResponse.json({ title: 'x', status: 412, detail: 'rv' }, { status: 412 }),
      ),
    )
    const user = userEvent.setup()
    await user.click(await screen.findByRole('button', { name: 'Edit addon' }))
    const dialog = await screen.findByRole('dialog')
    const cat = within(dialog).getByLabelText('Category')
    await user.type(cat, 'x')
    await user.click(within(dialog).getByRole('button', { name: 'Save' }))
    expect(
      await within(dialog).findByText('Someone else changed this. Reload.'),
    ).toBeInTheDocument()
  })

  it('deletes the addon after a confirm and goes to the list', async () => {
    show(['admin'])
    let ifMatch: string | null = null
    server.use(
      http.delete('/v1/addons/web', ({ request }) => {
        ifMatch = request.headers.get('If-Match')
        return new HttpResponse(null, { status: 204 })
      }),
    )
    const user = userEvent.setup()
    await user.click(await screen.findByRole('button', { name: 'Delete addon' }))
    const dialog = await screen.findByRole('dialog')
    await user.type(within(dialog).getByLabelText(/Type web to confirm/), 'web')
    await user.click(within(dialog).getByRole('button', { name: 'Delete addon' }))
    expect(await screen.findByText('addons list')).toBeInTheDocument()
    expect(ifMatch).toBe('"4"')
  })

  it('shows the server reason when a delete is refused', async () => {
    show(['admin'])
    server.use(
      http.delete('/v1/addons/web', () =>
        HttpResponse.json(
          { title: 'x', status: 409, detail: 'addon web has instances' },
          { status: 409 },
        ),
      ),
    )
    const user = userEvent.setup()
    await user.click(await screen.findByRole('button', { name: 'Delete addon' }))
    const dialog = await screen.findByRole('dialog')
    await user.type(within(dialog).getByLabelText(/Type web to confirm/), 'web')
    await user.click(within(dialog).getByRole('button', { name: 'Delete addon' }))
    expect(await within(dialog).findByText('addon web has instances')).toBeInTheDocument()
  })

  it('creates a version from checked YAML', async () => {
    show(['admin'])
    let body: Row | undefined
    server.use(
      http.post('/v1/addons/web/versions', async ({ request }) => {
        body = (await request.json()) as Row
        return HttpResponse.json(version('2.0.0', 'available'), { status: 201 })
      }),
    )
    const user = userEvent.setup()
    await user.click(await screen.findByRole('button', { name: 'Add version' }))
    const dialog = await screen.findByRole('dialog')
    const save = within(dialog).getByRole('button', { name: 'Create' })
    await user.type(within(dialog).getByLabelText('Version'), '2.0.0')
    await user.type(within(dialog).getByLabelText('Repository URL'), 'https://charts.example.com')
    await user.type(within(dialog).getByLabelText('Chart'), 'web')
    await user.type(within(dialog).getByLabelText('Target revision'), '2.0.0')
    expect(save).toBeEnabled()

    // The YAML must parse to a map.
    const defaults = within(dialog).getByLabelText('Default values (YAML)')
    await user.type(defaults, '- a')
    expect(within(dialog).getByText(/must be a map/)).toBeInTheDocument()
    expect(save).toBeDisabled()
    await user.clear(defaults)
    await user.type(defaults, 'replicas: 3')
    expect(save).toBeEnabled()

    // The schema must be a usable JSON Schema.
    const schema = within(dialog).getByLabelText('Values schema (YAML)')
    await user.type(schema, 'type: array')
    expect(within(dialog).getByText(/does not describe a map/)).toBeInTheDocument()
    expect(save).toBeDisabled()
    await user.clear(schema)
    await user.type(schema, 'type: object')
    expect(save).toBeEnabled()

    await user.click(save)
    await within(screen.getByRole('table', { name: 'Versions' })).findByText('Default')
    expect(body).toMatchObject({
      version: '2.0.0',
      artifact: {
        repo_url: 'https://charts.example.com',
        chart: 'web',
        target_revision: '2.0.0',
      },
      default_values: { replicas: 3 },
      values_schema: { type: 'object' },
    })
    await vi.waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument())
  })

  it('edits a version with the ETag read when the dialog opened', async () => {
    show(['admin'])
    let ifMatch: string | null = null
    let body: unknown
    server.use(
      http.patch('/v1/addons/web/versions/0.9.0', async ({ request }) => {
        ifMatch = request.headers.get('If-Match')
        body = await request.json()
        return HttpResponse.json(version('0.9.0', 'blocked'), { headers: { ETag: '"10"' } })
      }),
    )
    const user = userEvent.setup()
    await user.click(await screen.findByRole('button', { name: 'Edit 0.9.0' }))
    const dialog = await screen.findByRole('dialog')
    await within(dialog).findByDisplayValue('1.30')
    await user.selectOptions(within(dialog).getByLabelText('Status'), 'blocked')
    await user.click(within(dialog).getByRole('button', { name: 'Save' }))
    await vi.waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument())
    expect(ifMatch).toBe('"9"')
    expect(body).toEqual({ status: 'blocked' })
  })

  it('shows 412 on a version edit and keeps the dialog', async () => {
    show(['admin'])
    server.use(
      http.patch('/v1/addons/web/versions/0.9.0', () =>
        HttpResponse.json({ title: 'x', status: 412, detail: 'rv' }, { status: 412 }),
      ),
    )
    const user = userEvent.setup()
    await user.click(await screen.findByRole('button', { name: 'Edit 0.9.0' }))
    const dialog = await screen.findByRole('dialog')
    await within(dialog).findByDisplayValue('1.30')
    await user.selectOptions(within(dialog).getByLabelText('Status'), 'blocked')
    await user.click(within(dialog).getByRole('button', { name: 'Save' }))
    expect(
      await within(dialog).findByText('Someone else changed this. Reload.'),
    ).toBeInTheDocument()
  })

  it('disables Save when the version has no ETag', async () => {
    show(['admin'])
    server.use(
      http.get('/v1/addons/web/versions/0.9.0', () =>
        HttpResponse.json(version('0.9.0', 'deprecated')),
      ),
    )
    const user = userEvent.setup()
    await user.click(await screen.findByRole('button', { name: 'Edit 0.9.0' }))
    const dialog = await screen.findByRole('dialog')
    expect(await within(dialog).findByText(/Reload the page/)).toBeInTheDocument()
    expect(within(dialog).getByRole('button', { name: 'Save' })).toBeDisabled()
  })

  it('deletes a version with its own ETag', async () => {
    show(['admin'])
    let ifMatch: string | null = null
    server.use(
      http.delete('/v1/addons/web/versions/0.9.0', ({ request }) => {
        ifMatch = request.headers.get('If-Match')
        return new HttpResponse(null, { status: 204 })
      }),
    )
    const user = userEvent.setup()
    await user.click(await screen.findByRole('button', { name: 'Delete 0.9.0' }))
    const dialog = await screen.findByRole('dialog')
    const del = within(dialog).getByRole('button', { name: 'Delete version' })
    await vi.waitFor(() => expect(del).toBeEnabled())
    await user.click(del)
    await vi.waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument())
    expect(ifMatch).toBe('"9"')
  })

  it('creates an overlay with a selector, a priority and YAML values', async () => {
    show(['admin'])
    let body: unknown
    server.use(
      http.post('/v1/addons/web/overlays', async ({ request }) => {
        body = await request.json()
        return HttpResponse.json(overlay('stage'), { status: 201 })
      }),
    )
    const user = userEvent.setup()
    await user.click(await screen.findByRole('tab', { name: 'Overlays' }))
    await user.click(await screen.findByRole('button', { name: 'Add overlay' }))
    const dialog = await screen.findByRole('dialog')
    const save = within(dialog).getByRole('button', { name: 'Create' })
    expect(within(dialog).getByRole('note')).toHaveTextContent(saveEffect('a matching cluster'))
    expect(within(dialog).getByText(/Empty matches every cluster/)).toBeInTheDocument()
    await user.type(within(dialog).getByLabelText('Name'), 'stage')
    await user.type(within(dialog).getByLabelText('Selector'), 'env=stage')
    await user.clear(within(dialog).getByLabelText('Priority'))
    await user.type(within(dialog).getByLabelText('Priority'), '20')
    await user.type(within(dialog).getByLabelText('Values (YAML)'), '[[1')
    expect(save).toBeDisabled()
    await user.clear(within(dialog).getByLabelText('Values (YAML)'))
    await user.type(within(dialog).getByLabelText('Values (YAML)'), 'replicas: 1')
    await user.click(save)
    await vi.waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument())
    expect(body).toEqual({
      name: 'stage',
      selector: 'env=stage',
      priority: 20,
      values: { replicas: 1 },
    })
  })

  it('edits an overlay with the ETag read when the dialog opened', async () => {
    show(['admin'])
    let ifMatch: string | null = null
    let body: unknown
    server.use(
      http.patch('/v1/addons/web/overlays/prod', async ({ request }) => {
        ifMatch = request.headers.get('If-Match')
        body = await request.json()
        return HttpResponse.json(overlay('prod'), { headers: { ETag: '"7"' } })
      }),
    )
    const user = userEvent.setup()
    await user.click(await screen.findByRole('tab', { name: 'Overlays' }))
    await user.click(await screen.findByRole('button', { name: 'Edit prod' }))
    const dialog = await screen.findByRole('dialog')
    const prio = await within(dialog).findByDisplayValue('10')
    expect(within(dialog).getByRole('note')).toHaveTextContent(
      saveEffect('a cluster that matches the old or the new selector'),
    )
    await user.clear(prio)
    await user.type(prio, '30')
    await user.click(within(dialog).getByRole('button', { name: 'Save' }))
    await vi.waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument())
    expect(ifMatch).toBe('"6"')
    expect(body).toEqual({ priority: 30 })
  })

  it('deletes an overlay after a warning and its typed name', async () => {
    show(['admin'])
    let ifMatch: string | null = null
    server.use(
      http.delete('/v1/addons/web/overlays/prod', ({ request }) => {
        ifMatch = request.headers.get('If-Match')
        return new HttpResponse(null, { status: 204 })
      }),
    )
    const user = userEvent.setup()
    await user.click(await screen.findByRole('tab', { name: 'Overlays' }))
    await user.click(await screen.findByRole('button', { name: 'Delete prod' }))
    const dialog = await screen.findByRole('dialog')
    expect(dialog).toHaveAccessibleDescription(
      'This deletes overlay prod of web. The server refuses it while the overlay matches a cluster with an instance of web. To take it away from running addons, first edit its selector: their values then change within about a minute, with no approval and no preview, and objects that only this overlay turned on are deleted.',
    )
    const del = within(dialog).getByRole('button', { name: 'Delete overlay' })
    const typed = within(dialog).getByLabelText('Type prod to confirm')
    await user.type(typed, 'pro')
    expect(del).toBeDisabled()
    await user.type(typed, 'd')
    await vi.waitFor(() => expect(del).toBeEnabled())
    await user.click(del)
    await vi.waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument())
    expect(ifMatch).toBe('"6"')
  })

  it('shows why the server refuses the delete of an overlay in use', async () => {
    show(['admin'])
    const detail = 'in use: overlay web/prod matches cluster c1'
    server.use(
      http.delete('/v1/addons/web/overlays/prod', () =>
        HttpResponse.json({ title: 'In use', status: 409, detail }, { status: 409 }),
      ),
    )
    const user = userEvent.setup()
    await user.click(await screen.findByRole('tab', { name: 'Overlays' }))
    await user.click(await screen.findByRole('button', { name: 'Delete prod' }))
    const dialog = await screen.findByRole('dialog')
    await user.type(within(dialog).getByLabelText('Type prod to confirm'), 'prod')
    const del = within(dialog).getByRole('button', { name: 'Delete overlay' })
    await vi.waitFor(() => expect(del).toBeEnabled())
    await user.click(del)
    expect(await within(dialog).findByText(detail)).toBeInTheDocument()
  })

  it('shows the audit rows of the addon on the Activity tab', async () => {
    show(['admin'])
    const user = userEvent.setup()
    await user.click(await screen.findByRole('tab', { name: 'Activity' }))
    const table = await screen.findByRole('table', { name: 'Activity' })
    expect(within(table).getByText('update')).toBeInTheDocument()
  })

  it('keeps the tab in the URL and ignores a tab that does not exist', async () => {
    show(['admin'], {}, '/admin/addons/web?tab=overlays')
    expect(await screen.findByRole('table', { name: 'Overlays' })).toBeInTheDocument()
  })

  it('falls back to Versions for a bad tab', async () => {
    show(['admin'], {}, '/admin/addons/web?tab=nope')
    expect(await screen.findByRole('table', { name: 'Versions' })).toBeInTheDocument()
  })

  it('renders hostile text as text', async () => {
    const { container } = show(['admin'], {
      versions: [
        {
          ...version('1.0.0', 'available'),
          artifact: { repo_url: 'u', chart: '<b>x</b>', target_revision: 'r' },
        },
      ],
    })
    await screen.findByRole('table', { name: 'Versions' })
    expect(await screen.findByText(/<b>x<\/b>/)).toBeInTheDocument()
    expect(container.querySelector('b')).toBeNull()
  })
})

describe('Addon page, an addon of a catalog source', () => {
  const owned = { source: 'git-main', sources: ['git-main'] }

  it('is read only and says who owns it', async () => {
    show(['admin'], { ...owned, versions: [version('1.0.0', 'default')] })
    expect(
      await screen.findByText('Owned by catalog source git-main; change it in the source.'),
    ).toBeInTheDocument()
    await screen.findByRole('table', { name: 'Versions' })
    expect(screen.queryByRole('button', { name: 'Edit addon' })).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Delete addon' })).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Add version' })).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Edit 1.0.0' })).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Delete 1.0.0' })).not.toBeInTheDocument()
  })

  it('allows only the delete of a missing version', async () => {
    show(['admin'], {
      ...owned,
      versions: [version('1.0.0', 'default'), version('0.5.0', 'missing')],
    })
    await screen.findByRole('table', { name: 'Versions' })
    expect(await screen.findByRole('button', { name: 'Delete 0.5.0' })).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Edit 0.5.0' })).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Delete 1.0.0' })).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Delete addon' })).not.toBeInTheDocument()
  })

  it('allows the delete of the addon when every version is missing', async () => {
    show(['admin'], { ...owned, versions: [version('0.5.0', 'missing')] })
    expect(await screen.findByRole('button', { name: 'Delete addon' })).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Edit addon' })).not.toBeInTheDocument()
  })

  it('shows the overlays read only', async () => {
    show(['admin'], owned)
    const user = userEvent.setup()
    await user.click(await screen.findByRole('tab', { name: 'Overlays' }))
    await screen.findByRole('table', { name: 'Overlays' })
    expect(screen.queryByRole('button', { name: 'Add overlay' })).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Edit prod' })).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Delete prod' })).not.toBeInTheDocument()
  })

  it('shows the server reason in the dialog when the delete is refused', async () => {
    show(['admin'], { ...owned, versions: [version('0.5.0', 'missing')] })
    server.use(
      http.delete('/v1/addons/web/versions/0.5.0', () =>
        HttpResponse.json(
          { title: 'x', status: 409, detail: 'version web/0.5.0 has instances' },
          { status: 409 },
        ),
      ),
    )
    const user = userEvent.setup()
    await user.click(await screen.findByRole('button', { name: 'Delete 0.5.0' }))
    const dialog = await screen.findByRole('dialog')
    const del = within(dialog).getByRole('button', { name: 'Delete version' })
    await vi.waitFor(() => expect(del).toBeEnabled())
    await user.click(del)
    expect(await within(dialog).findByText('version web/0.5.0 has instances')).toBeInTheDocument()
  })
})

describe('Addon page, a released addon', () => {
  it('says it is released and may be edited', async () => {
    show(['admin'], { source: 'gone', sources: ['git-main'] })
    expect(
      await screen.findByText('Released: its catalog source is no longer configured.'),
    ).toBeInTheDocument()
    expect(await screen.findByRole('button', { name: 'Edit addon' })).toBeInTheDocument()
  })
})

describe('Addon page, other roles', () => {
  it.each<Role>(['viewer', 'operator'])('has no write button for a %s', async (role) => {
    show([role])
    await screen.findByRole('table', { name: 'Versions' })
    for (const name of [
      'Edit addon',
      'Delete addon',
      'Add version',
      'Edit 1.0.0',
      'Delete 1.0.0',
    ]) {
      expect(screen.queryByRole('button', { name })).not.toBeInTheDocument()
    }
    expect(screen.getByText('Read only. Only an admin can change the catalog.')).toBeInTheDocument()
  })

  it('shows the problem when the addon does not load', async () => {
    loginAs(['admin'])
    server.use(
      http.get('/v1/addons/web', () =>
        HttpResponse.json(
          { title: 'x', status: 404, detail: 'addon web not found' },
          { status: 404 },
        ),
      ),
      http.get('/v1/catalog-sources', () => HttpResponse.json({ items: [] })),
    )
    renderWithProviders(
      <Routes>
        <Route path="/admin/addons/:a" element={<Addon />} />
      </Routes>,
      '/admin/addons/web',
    )
    expect(await screen.findByText('addon web not found')).toBeInTheDocument()
  })
})
