import { screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { http, HttpResponse } from 'msw'
import { Link, Route, Routes, useLocation, useParams } from 'react-router'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { redirectToLogin } from '../api/redirect'
import { server } from '../test/msw'
import { renderWithProviders, useUser, type Role } from '../test/utils'
import Install from './install'

vi.mock('../api/redirect', () => ({ redirectToLogin: vi.fn() }))

// useUser is a test helper, not a hook.
const loginAs = useUser

afterEach(() => {
  sessionStorage.clear()
  vi.mocked(redirectToLogin).mockClear()
})

const schema = {
  type: 'object',
  properties: {
    replicas: { type: 'integer', title: 'Replicas', minimum: 1 },
    image: {
      type: 'object',
      title: 'Image',
      properties: { tag: { type: 'string', title: 'Tag' } },
    },
    debug: { type: 'boolean', title: 'Debug' },
  },
}
const BASE = { replicas: 1, image: { tag: 'v1' }, debug: false }
const NEW_BASE = { replicas: 2, image: { tag: 'v2' }, debug: false }

const artifact = { repo_url: 'https://charts.example.com', chart: 'podinfo', target_revision: 'x' }
const version = (v: string, status: string, values_schema: unknown = schema) => ({
  addon: 'podinfo',
  version: v,
  status,
  artifact,
  default_values: {},
  values_schema,
})
const VERSIONS = [
  version('1.2.0', 'available'),
  version('1.1.0', 'default'),
  version('1.0.0', 'deprecated'),
  version('0.9.0', 'blocked'),
  version('0.8.0', 'missing'),
]

const addon = (name: string, freeform = false) => ({
  name,
  category: 'web',
  type: 'argocd-helm',
  target_namespace: name,
  allow_freeform_values: freeform,
  uninstall_policy: 'cascade',
  source: 'api',
})

const instance = {
  cluster: 'c1',
  instance: 'podinfo',
  addon: 'podinfo',
  namespace: 'podinfo',
  version: '1.1.0',
  values: { replicas: 1 },
  state: 'READY',
  health: 'Healthy',
  last_error: '',
  warnings: [],
}

type Body = {
  addon?: string
  version?: string
  namespace?: string
  values?: Record<string, unknown>
}
type Put = { url: string; ifMatch: string | null; body: Body }

type Opts = {
  versions?: unknown[]
  instance?: Record<string, unknown>
  put?: () => Response
  preview?: (body: Body, name: string) => Response | undefined
}

function merged(base: Record<string, unknown>, values: Record<string, unknown>) {
  const out: Record<string, unknown> = structuredClone(base)
  for (const [k, v] of Object.entries(values)) {
    if (v === null) delete out[k]
    else out[k] = v
  }
  return out
}

// refuse answers like the server: a write needs an available or default
// version, for a new instance and for an existing one.
function refuse(list: unknown[], body: Body): Response | undefined {
  const v = (list as { version: string; status: string }[]).find((x) => x.version === body.version)
  if (v?.status === 'available' || v?.status === 'default') return undefined
  const detail = `version ${body.version} of ${body.addon} is ${v?.status ?? 'missing'}; it takes no new installs`
  return HttpResponse.json({ title: 'x', status: 422, detail }, { status: 422 })
}

function mock(o: Opts = {}) {
  const previews: Body[] = []
  const previewNames: string[] = []
  const puts: Put[] = []
  const list = o.versions ?? VERSIONS
  server.use(
    http.get('/v1/addons', () =>
      HttpResponse.json({ items: [addon('podinfo'), addon('demo', true)], next_cursor: '' }),
    ),
    http.get('/v1/addons/:a', ({ params }) => HttpResponse.json(addon(String(params.a)))),
    http.get('/v1/addons/:a/versions', () => HttpResponse.json({ items: list, next_cursor: '' })),
    http.get('/v1/clusters/c1/instances/podinfo', () =>
      HttpResponse.json(o.instance ?? instance, { headers: { ETag: '"5"' } }),
    ),
    // No other instance exists.
    http.get('/v1/clusters/c1/instances/:n', () =>
      HttpResponse.json({ title: 'x', status: 404, detail: 'not found' }, { status: 404 }),
    ),
    http.post('/v1/clusters/c1/instances/:n\\:preview', async ({ request, params }) => {
      const body = (await request.json()) as Body
      previews.push(body)
      previewNames.push(String(params.n))
      const refused = refuse(list, body)
      if (refused) return refused
      const custom = o.preview?.(body, String(params.n))
      if (custom) return custom
      const base = body.version === '1.2.0' ? NEW_BASE : BASE
      const values = body.values ?? {}
      if (Object.keys(values).length === 0) return HttpResponse.json({ values: base })
      return HttpResponse.json({
        values: merged(base, values),
        application: { kind: 'Application', metadata: { name: 'podinfo' } },
        required_secrets: [
          { name: 'podinfo-tls', namespace: 'podinfo', keys: ['tls.crt', 'tls.key'] },
        ],
        warnings: ['<b>chart is old</b>'],
      })
    }),
    http.put('/v1/clusters/c1/instances/:n', async ({ request }) => {
      const body = (await request.json()) as Body
      puts.push({
        url: new URL(request.url).pathname,
        ifMatch: request.headers.get('If-Match'),
        body,
      })
      const refused = refuse(list, body)
      if (refused) return refused
      if (o.put) return o.put()
      return HttpResponse.json(
        { instance, operation: { id: 'op-9', state: 'RUNNING', kind: 'install' } },
        { status: 201 },
      )
    }),
  )
  return { previews, previewNames, puts }
}

function OperationPage() {
  const { id } = useParams()
  return (
    <>
      <p>operation {id}</p>
      <Link to="/clusters/c1/instances/podinfo">Back to the instance</Link>
    </>
  )
}

function show(roles: Role[], route = '/clusters/c1/install', opts: Opts = {}) {
  loginAs(roles)
  const calls = mock(opts)
  const view = renderWithProviders(
    <Routes>
      <Route path="/clusters/:c/install" element={<Install />} />
      <Route path="/clusters/:c/instances/:n" element={<Install />} />
      <Route path="/operations/:id" element={<OperationPage />} />
    </Routes>,
    route,
  )
  return { ...calls, ...view }
}

async function pickAddon(user: ReturnType<typeof userEvent.setup>, name = 'podinfo') {
  await user.selectOptions(await screen.findByLabelText('Addon'), name)
}

async function setReplicas(user: ReturnType<typeof userEvent.setup>, value: string) {
  const input = await screen.findByLabelText('Replicas')
  await user.clear(input)
  await user.type(input, value)
}

describe('Install a new addon', () => {
  it('picks the addon, then the version, with badges', async () => {
    const { previews } = show(['operator'])
    const user = userEvent.setup()
    expect(await screen.findByRole('heading', { name: 'Install' })).toBeInTheDocument()
    await pickAddon(user)

    const versions = await screen.findByRole('radiogroup', { name: 'Version' })
    expect(within(versions).getByRole('radio', { name: /^1\.1\.0/ })).toBeChecked()
    expect(within(versions).getByRole('radio', { name: /^1\.2\.0/ })).not.toBeChecked()
    expect(within(versions).getByText('Default')).toBeInTheDocument()
    expect(screen.getByLabelText('Name')).toHaveValue('podinfo')
    expect(await screen.findByLabelText('Replicas')).toHaveValue(1)
    expect(previews.every((p) => p.version === '1.1.0')).toBe(true)
  })

  it('offers only the versions the server takes for a new install', async () => {
    show(['operator'])
    const user = userEvent.setup()
    await pickAddon(user)
    const versions = await screen.findByRole('radiogroup', { name: 'Version' })
    expect(
      within(versions)
        .getAllByRole('radio')
        .map((r) => r.getAttribute('value')),
    ).toEqual(['1.2.0', '1.1.0'])
    expect(within(versions).queryByText('Deprecated')).not.toBeInTheDocument()
    expect(within(versions).queryByText('Blocked')).not.toBeInTheDocument()
    expect(within(versions).queryByText('Missing')).not.toBeInTheDocument()
  })

  it('gets the base from :preview with empty values, again when the version changes', async () => {
    const { previews } = show(['operator'])
    const user = userEvent.setup()
    await pickAddon(user)
    expect(await screen.findByLabelText('Replicas')).toHaveValue(1)
    expect(previews[0]).toEqual({
      addon: 'podinfo',
      version: '1.1.0',
      namespace: 'podinfo',
      values: {},
    })

    await user.click(screen.getByRole('radio', { name: /^1\.2\.0/ }))
    await waitFor(() => expect(screen.getByLabelText('Replicas')).toHaveValue(2))
    expect(previews.at(-1)).toEqual({
      addon: 'podinfo',
      version: '1.2.0',
      namespace: 'podinfo',
      values: {},
    })
  })

  it('renders the form from values_schema', async () => {
    show(['operator'])
    const user = userEvent.setup()
    await pickAddon(user)
    expect(await screen.findByLabelText('Replicas')).toBeInTheDocument()
    expect(screen.getByLabelText('Tag')).toHaveValue('v1')
    expect(screen.getByText('Debug')).toBeInTheDocument()
  })

  it('shows schema errors as hints and keeps Preview and Install on', async () => {
    show(['operator'])
    const user = userEvent.setup()
    await pickAddon(user)
    await setReplicas(user, '0')
    expect(await screen.findByText('replicas: 0 is less than 1.')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Preview' })).toBeEnabled()
    expect(screen.getByRole('button', { name: 'Install' })).toBeEnabled()
  })

  it('sends PUT with the diff and no If-Match, then opens the Operation', async () => {
    const { puts } = show(['operator'])
    const user = userEvent.setup()
    await pickAddon(user)
    await setReplicas(user, '3')
    await user.click(screen.getByRole('button', { name: 'Install' }))
    expect(await screen.findByText('operation op-9')).toBeInTheDocument()
    expect(puts).toHaveLength(1)
    expect(puts[0]?.url).toBe('/v1/clusters/c1/instances/podinfo')
    expect(puts[0]?.ifMatch).toBeNull()
    expect(puts[0]?.body).toEqual({
      addon: 'podinfo',
      version: '1.1.0',
      namespace: 'podinfo',
      values: { replicas: 3 },
    })
  })

  it('sends no If-Match when no instance has the name', async () => {
    const { puts } = show(['operator'])
    server.use(
      http.get('/v1/clusters/c1/instances/podinfo', () =>
        HttpResponse.json({ title: 'x', status: 404, detail: 'not found' }, { status: 404 }),
      ),
    )
    const user = userEvent.setup()
    await pickAddon(user)
    await setReplicas(user, '3')
    await user.click(screen.getByRole('button', { name: 'Install' }))
    expect(await screen.findByText('operation op-9')).toBeInTheDocument()
    expect(puts[0]?.ifMatch).toBeNull()
  })

  it('installs over an uninstalled instance with its rv', async () => {
    const { puts } = show(['operator'], '/clusters/c1/install', {
      instance: { ...instance, desired: false, state: 'DISABLED', health: '' },
    })
    const user = userEvent.setup()
    await pickAddon(user)
    await setReplicas(user, '3')
    await user.click(screen.getByRole('button', { name: 'Install' }))
    expect(await screen.findByText('operation op-9')).toBeInTheDocument()
    expect(puts).toHaveLength(1)
    expect(puts[0]?.ifMatch).toBe('"5"')
    expect(puts[0]?.body.values).toEqual({ replicas: 3 })
  })

  it('does not install over a live instance with the same name', async () => {
    const { puts } = show(['operator'], '/clusters/c1/install', {
      instance: { ...instance, desired: true },
    })
    const user = userEvent.setup()
    await pickAddon(user)
    await setReplicas(user, '3')
    await user.click(screen.getByRole('button', { name: 'Install' }))
    expect(
      await screen.findByText(
        'An instance named podinfo already exists on this cluster. Open it to change it.',
      ),
    ).toBeInTheDocument()
    expect(puts).toHaveLength(0)
  })

  it('uses the name the user typed', async () => {
    const { puts } = show(['operator'])
    const user = userEvent.setup()
    await pickAddon(user)
    const name = screen.getByLabelText('Name')
    await user.clear(name)
    await user.type(name, 'Bad_Name')
    expect(screen.getByText(/Use lowercase letters, digits and dashes/)).toBeInTheDocument()
    await user.clear(name)
    await user.type(name, 'podinfo-two')
    await screen.findByLabelText('Replicas')
    await user.click(screen.getByRole('button', { name: 'Install' }))
    expect(await screen.findByText('operation op-9')).toBeInTheDocument()
    expect(puts[0]?.url).toBe('/v1/clusters/c1/instances/podinfo-two')
  })

  it('gets the base under the typed name when an instance has the addon name', async () => {
    const { previewNames, puts } = show(['operator'], '/clusters/c1/install', {
      preview: (_body, name) =>
        name === 'podinfo'
          ? HttpResponse.json(
              { title: 'x', status: 409, detail: 'instance podinfo is IMPORTED; adopt first' },
              { status: 409 },
            )
          : undefined,
    })
    const user = userEvent.setup()
    await pickAddon(user)
    expect(await screen.findByText('instance podinfo is IMPORTED; adopt first')).toBeInTheDocument()
    expect(screen.queryByLabelText('Replicas')).not.toBeInTheDocument()

    const name = screen.getByLabelText('Name')
    await user.clear(name)
    await user.type(name, 'podinfo-two')
    expect(await screen.findByLabelText('Replicas', {}, { timeout: 2000 })).toHaveValue(1)
    expect(screen.queryByText(/adopt first/)).not.toBeInTheDocument()
    // One base per settled name, not one per key press.
    expect(previewNames).toEqual(['podinfo', 'podinfo-two'])

    await setReplicas(user, '3')
    await user.click(screen.getByRole('button', { name: 'Install' }))
    expect(await screen.findByText('operation op-9')).toBeInTheDocument()
    expect(puts[0]?.url).toBe('/v1/clusters/c1/instances/podinfo-two')
    expect(puts[0]?.body.values).toEqual({ replicas: 3 })
  })

  it('shows the conflict of the typed name, and gets no base for a bad name', async () => {
    const { previewNames } = show(['operator'], '/clusters/c1/install', {
      preview: (_body, name) =>
        name === 'taken'
          ? HttpResponse.json(
              {
                title: 'x',
                status: 409,
                detail: 'instance taken runs addon demo in namespace demo; uninstall first',
              },
              { status: 409 },
            )
          : undefined,
    })
    const user = userEvent.setup()
    await pickAddon(user)
    await screen.findByLabelText('Replicas')

    const name = screen.getByLabelText('Name')
    await user.clear(name)
    await user.type(name, 'Bad_Name')
    await new Promise((r) => setTimeout(r, 600))
    expect(previewNames).toEqual(['podinfo'])

    await user.clear(name)
    await user.type(name, 'taken')
    expect(
      await screen.findByText(
        'instance taken runs addon demo in namespace demo; uninstall first',
        {},
        { timeout: 2000 },
      ),
    ).toBeInTheDocument()
    expect(previewNames).toEqual(['podinfo', 'taken'])
    expect(screen.getByRole('button', { name: 'Install' })).toBeDisabled()
  })

  it('goes to the waiting Operation on a 202', async () => {
    show(['operator'], '/clusters/c1/install', {
      put: () =>
        HttpResponse.json(
          { operation: { id: 'op-w', state: 'WAITING_APPROVAL', kind: 'install' } },
          { status: 202 },
        ),
    })
    const user = userEvent.setup()
    await pickAddon(user)
    await screen.findByLabelText('Replicas')
    await user.click(screen.getByRole('button', { name: 'Install' }))
    expect(await screen.findByText('operation op-w')).toBeInTheDocument()
  })

  it('stays and says so when nothing changed', async () => {
    show(['operator'], '/clusters/c1/install', {
      put: () => HttpResponse.json({ instance, operation: null }, { status: 200 }),
    })
    const user = userEvent.setup()
    await pickAddon(user)
    await screen.findByLabelText('Replicas')
    await user.click(screen.getByRole('button', { name: 'Install' }))
    expect(await screen.findByText('Nothing changed.')).toBeInTheDocument()
  })

  it('shows a 422 next to the form', async () => {
    show(['operator'], '/clusters/c1/install', {
      put: () =>
        HttpResponse.json(
          { title: 'x', status: 422, detail: 'values: replicas must be 1 or more' },
          { status: 422 },
        ),
    })
    const user = userEvent.setup()
    await pickAddon(user)
    await screen.findByLabelText('Replicas')
    await user.click(screen.getByRole('button', { name: 'Install' }))
    expect(await screen.findByText('values: replicas must be 1 or more')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Install' })).toBeEnabled()
  })
})

describe('Preview', () => {
  it('shows merged values, the Application, the Secrets checklist and warnings', async () => {
    const { previews, container } = show(['operator'])
    const user = userEvent.setup()
    await pickAddon(user)
    await setReplicas(user, '3')
    await user.click(screen.getByRole('button', { name: 'Preview' }))

    const panel = await screen.findByRole('region', { name: 'Preview' })
    expect(previews.at(-1)?.values).toEqual({ replicas: 3 })
    expect(within(panel).getByLabelText('Merged values')).toHaveTextContent('replicas: 3')
    expect(within(panel).getByLabelText('Application')).toHaveTextContent('kind: Application')
    expect(within(panel).getByRole('button', { name: 'Copy the Application' })).toBeInTheDocument()
    const secret = within(panel).getByRole('checkbox', { name: /podinfo\/podinfo-tls/ })
    expect(secret).not.toBeChecked()
    await user.click(secret)
    expect(secret).toBeChecked()
    expect(within(panel).getByText('tls.crt, tls.key')).toBeInTheDocument()
    expect(within(panel).getByText('<b>chart is old</b>')).toBeInTheDocument()
    expect(container.querySelector('b')).toBeNull()
  })

  it('shows a 422 from the preview next to the form', async () => {
    show(['operator'], '/clusters/c1/install', {
      preview: (body) =>
        body.values && Object.keys(body.values).length > 0
          ? HttpResponse.json(
              { title: 'x', status: 422, detail: 'values.replicas: must be >= 1' },
              { status: 422 },
            )
          : undefined,
    })
    const user = userEvent.setup()
    await pickAddon(user)
    await setReplicas(user, '0')
    await user.click(screen.getByRole('button', { name: 'Preview' }))
    expect(await screen.findByText('values.replicas: must be >= 1')).toBeInTheDocument()
  })
})

describe('Free-form values', () => {
  it('is hidden when the addon does not allow it and the user is not admin', async () => {
    show(['operator'])
    const user = userEvent.setup()
    await pickAddon(user)
    await screen.findByLabelText('Replicas')
    expect(screen.queryByLabelText('Free-form values (YAML)')).not.toBeInTheDocument()
  })

  it('shows for an addon that allows it', async () => {
    show(['operator'])
    const user = userEvent.setup()
    await pickAddon(user, 'demo')
    expect(await screen.findByLabelText('Free-form values (YAML)')).toBeInTheDocument()
  })

  it('shows for an admin, merges on top of the diff and blocks on bad YAML', async () => {
    const { puts } = show(['admin'])
    const user = userEvent.setup()
    await pickAddon(user)
    await setReplicas(user, '3')
    const box = await screen.findByLabelText('Free-form values (YAML)')

    await user.click(box)
    await user.paste('extra: [')
    expect(await screen.findByText(/YAML error/)).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Install' })).toBeDisabled()
    expect(screen.getByRole('button', { name: 'Preview' })).toBeDisabled()

    await user.clear(box)
    await user.paste('extra:\n  on: true\nreplicas: 4\n')
    await waitFor(() => expect(screen.queryByText(/YAML error/)).not.toBeInTheDocument())
    await user.click(screen.getByRole('button', { name: 'Install' }))
    expect(await screen.findByText('operation op-9')).toBeInTheDocument()
    expect(puts[0]?.body.values).toEqual({ replicas: 4, extra: { on: true } })
  })
})

describe('Schema that cannot be a form', () => {
  const broken = {
    type: 'object',
    properties: {
      replicas: { type: 'integer', minimum: 1 },
      other: { $ref: '#/definitions/missing' },
    },
  }

  it('falls back to a YAML box with a note and still shows hints', async () => {
    const { puts } = show(['operator'], '/clusters/c1/install', {
      versions: [version('1.1.0', 'default', broken)],
    })
    const user = userEvent.setup()
    await pickAddon(user)
    expect(await screen.findByText('This schema cannot be shown as a form.')).toBeInTheDocument()
    const box = await screen.findByLabelText('Values (YAML)')
    await waitFor(() => expect(box).toHaveValue('replicas: 1\nimage:\n  tag: v1\ndebug: false\n'))

    await user.clear(box)
    await user.paste('replicas: 0\nimage:\n  tag: v1\ndebug: false\n')
    expect(await screen.findByText('replicas: 0 is less than 1.')).toBeInTheDocument()
    await user.click(screen.getByRole('button', { name: 'Install' }))
    expect(await screen.findByText('operation op-9')).toBeInTheDocument()
    expect(puts[0]?.body.values).toEqual({ replicas: 0 })
  })
})

describe('Update an existing instance', () => {
  const route = '/clusters/c1/instances/podinfo'

  it('shows the instance with a fixed name and addon', async () => {
    show(['operator'], route)
    expect(await screen.findByRole('heading', { name: 'podinfo' })).toBeInTheDocument()
    expect(screen.queryByLabelText('Addon')).not.toBeInTheDocument()
    expect(screen.queryByLabelText('Name')).not.toBeInTheDocument()
    expect(await screen.findByLabelText('Replicas')).toHaveValue(1)
    expect(screen.getByRole('radio', { name: /^1\.1\.0/ })).toBeChecked()
  })

  it('shows a blocked version only as the current one', async () => {
    const { previews } = show(['operator'], route, { instance: { ...instance, version: '0.9.0' } })
    const versions = await screen.findByRole('radiogroup', { name: 'Version' })
    const current = await within(versions).findByRole('radio', { name: /^0\.9\.0/ })
    expect(current).not.toBeChecked()
    expect(current).toBeDisabled()
    expect(within(versions).getByText('Current')).toBeInTheDocument()
    expect(within(versions).getByText('Blocked')).toBeInTheDocument()
    expect(within(versions).queryByRole('radio', { name: /^0\.8\.0/ })).not.toBeInTheDocument()
    expect(within(versions).queryByRole('radio', { name: /^1\.0\.0/ })).not.toBeInTheDocument()
    expect(within(versions).getByRole('radio', { name: /^1\.1\.0/ })).toBeChecked()
    expect(
      screen.getByText('Version 0.9.0 takes no changes. Pick a version to change values.'),
    ).toBeInTheDocument()
    expect(await screen.findByLabelText('Replicas')).toHaveValue(1)
    expect(previews.every((p) => p.version === '1.1.0')).toBe(true)
  })

  it('moves an instance on a deprecated version to the default when it changes', async () => {
    const { puts, previews } = show(['operator'], route, {
      instance: { ...instance, version: '1.0.0', values: { replicas: 3 } },
    })
    const versions = await screen.findByRole('radiogroup', { name: 'Version' })
    const current = within(versions).getByRole('radio', { name: /^1\.0\.0/ })
    expect(current).toBeDisabled()
    expect(current.closest('label')).toHaveTextContent('Current')
    expect(within(versions).getByText('Deprecated')).toBeInTheDocument()
    expect(within(versions).getByRole('radio', { name: /^1\.1\.0/ })).toBeChecked()
    expect(
      screen.getByText('Version 1.0.0 takes no changes. Pick a version to change values.'),
    ).toBeInTheDocument()

    const user = userEvent.setup()
    const replicas = await screen.findByLabelText('Replicas')
    expect(replicas).toHaveValue(3)
    expect(replicas).toBeEnabled()
    await user.click(screen.getByRole('button', { name: 'Update' }))
    expect(await screen.findByText('operation op-9')).toBeInTheDocument()
    expect(previews.some((p) => p.version === '1.0.0')).toBe(false)
    expect(puts[0]?.ifMatch).toBe('"5"')
    expect(puts[0]?.body).toEqual({
      addon: 'podinfo',
      version: '1.1.0',
      namespace: 'podinfo',
      values: { replicas: 3 },
    })
  })

  it('shows the instance values read-only when the base fails', async () => {
    show(['operator'], route, {
      instance: { ...instance, values: { replicas: 4 } },
      preview: (body) =>
        body.values && Object.keys(body.values).length === 0
          ? HttpResponse.json(
              { title: 'x', status: 422, detail: 'overlay prod: bad selector' },
              { status: 422 },
            )
          : undefined,
    })
    expect(await screen.findByText('overlay prod: bad selector')).toBeInTheDocument()
    const replicas = await screen.findByLabelText('Replicas')
    expect(replicas).toHaveValue(4)
    expect(replicas).toBeDisabled()
    expect(screen.getByRole('button', { name: 'Update' })).toBeDisabled()
  })

  it('upgrades with If-Match and keeps the pinned value', async () => {
    const { puts } = show(['operator'], route)
    const user = userEvent.setup()
    await screen.findByLabelText('Replicas')
    await user.click(screen.getByRole('radio', { name: /^1\.2\.0/ }))
    await waitFor(() => expect(screen.getByLabelText('Tag')).toHaveValue('v2'))
    expect(screen.getByLabelText('Replicas')).toHaveValue(1)
    await user.click(screen.getByRole('button', { name: 'Update' }))
    expect(await screen.findByText('operation op-9')).toBeInTheDocument()
    expect(puts[0]?.ifMatch).toBe('"5"')
    expect(puts[0]?.body).toEqual({
      addon: 'podinfo',
      version: '1.2.0',
      namespace: 'podinfo',
      values: { replicas: 1 },
    })
  })

  it('says someone else changed it on a 412', async () => {
    show(['operator'], route, {
      put: () => HttpResponse.json({ title: 'x', status: 412, detail: 'rv' }, { status: 412 }),
    })
    const user = userEvent.setup()
    await screen.findByLabelText('Replicas')
    await user.click(screen.getByRole('button', { name: 'Update' }))
    expect(await screen.findByText('Someone else changed this. Reload.')).toBeInTheDocument()
  })

  it('gives a viewer a read-only view', async () => {
    const { previews } = show(['viewer'], route)
    expect(await screen.findByLabelText('Replicas')).toHaveValue(1)
    expect(screen.getByLabelText('Replicas')).toBeDisabled()
    expect(screen.queryByRole('button', { name: 'Update' })).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Preview' })).not.toBeInTheDocument()
    expect(screen.queryByRole('radiogroup', { name: 'Version' })).not.toBeInTheDocument()
    expect(screen.getByText('1.1.0')).toBeInTheDocument()
    expect(previews).toHaveLength(0)
  })

  it('renders hostile text as text', async () => {
    const { container } = show(['viewer'], route, {
      instance: {
        ...instance,
        last_error: '<script>alert(1)</script>',
        warnings: ['<b>careful</b>'],
      },
    })
    expect(await screen.findByText('<script>alert(1)</script>')).toBeInTheDocument()
    expect(screen.getByText('<b>careful</b>')).toBeInTheDocument()
    expect(container.querySelector('script, b')).toBeNull()
  })
})

describe('Drafts', () => {
  it('restores the draft after login', async () => {
    const first = show(['operator'], '/clusters/c1/install', {
      preview: (body) =>
        body.values && Object.keys(body.values).length > 0
          ? HttpResponse.json({ title: 'x', status: 401 }, { status: 401 })
          : undefined,
    })
    const user = userEvent.setup()
    await pickAddon(user)
    await user.click(await screen.findByRole('radio', { name: /^1\.2\.0/ }))
    await waitFor(() => expect(screen.getByLabelText('Replicas')).toHaveValue(2))
    await setReplicas(user, '5')
    await waitFor(() =>
      expect(sessionStorage.getItem('rm-draft:/clusters/c1/install')).not.toBeNull(),
    )
    const draft = sessionStorage.getItem('rm-draft:/clusters/c1/install') ?? ''
    expect(draft).not.toMatch(/csrf|token/i)

    // The session ends: the next call is a 401 and the app goes to login.
    await user.click(screen.getByRole('button', { name: 'Preview' }))
    await waitFor(() => expect(redirectToLogin).toHaveBeenCalled())
    first.unmount()

    // After login the page loads again, fresh.
    const { puts } = show(['operator'])
    expect(await screen.findByLabelText('Addon')).toHaveValue('podinfo')
    expect(await screen.findByRole('radio', { name: /^1\.2\.0/ })).toBeChecked()
    await waitFor(() => expect(screen.getByLabelText('Replicas')).toHaveValue(5))
    expect(screen.getByLabelText('Tag')).toHaveValue('v2')

    await user.click(screen.getByRole('button', { name: 'Install' }))
    expect(await screen.findByText('operation op-9')).toBeInTheDocument()
    expect(puts[0]?.body.values).toEqual({ replicas: 5 })
    expect(sessionStorage.getItem('rm-draft:/clusters/c1/install')).toBeNull()
  })

  it('does not save a draft before the user changes something', async () => {
    show(['operator'], '/clusters/c1/instances/podinfo')
    await screen.findByLabelText('Replicas')
    expect(sessionStorage.length).toBe(0)
  })
})

describe('The addon in the link', () => {
  const route = '/clusters/c1/install?addon=podinfo'
  const key = 'rm-draft:/clusters/c1/install'
  const draft = (addon: string) =>
    JSON.stringify({ addon, version: '', name: null, diff: { replicas: 7 }, freeform: '' })

  it('is chosen already', async () => {
    show(['operator'], route)
    await waitFor(() => expect(screen.getByLabelText('Addon')).toHaveValue('podinfo'))
    expect(await screen.findByLabelText('Replicas')).toHaveValue(1)
  })

  it('wins over a draft of another addon', async () => {
    sessionStorage.setItem(key, draft('other'))
    show(['operator'], route)
    await waitFor(() => expect(screen.getByLabelText('Addon')).toHaveValue('podinfo'))
    expect(await screen.findByLabelText('Replicas')).toHaveValue(1)
  })

  it('keeps a draft of the same addon', async () => {
    sessionStorage.setItem(key, draft('podinfo'))
    show(['operator'], route)
    expect(await screen.findByLabelText('Replicas')).toHaveValue(7)
  })

  it('leaves the address when the user picks another addon, so the draft of that one counts', async () => {
    function Search() {
      return <p>search {useLocation().search || 'none'}</p>
    }
    loginAs(['operator'])
    mock({})
    renderWithProviders(
      <Routes>
        <Route
          path="/clusters/:c/install"
          element={
            <>
              <Install />
              <Search />
            </>
          }
        />
      </Routes>,
      route,
    )
    await screen.findByLabelText('Replicas')
    expect(screen.getByText('search ?addon=podinfo')).toBeInTheDocument()
    await userEvent.setup().selectOptions(screen.getByLabelText('Addon'), '')
    expect(await screen.findByText('search none')).toBeInTheDocument()
  })
})

describe('Fix round 1', () => {
  const route = '/clusters/c1/instances/podinfo'
  const draftKey = `rm-draft:${route}`

  it('reads the instance again after a write, so the next write uses the new rv', async () => {
    const { puts } = show(['operator'], route)
    // The server state: the write moves the instance to 1.2.0 and rv 6.
    let gets = 0
    let current: Record<string, unknown> = instance
    let rv = '"5"'
    server.use(
      http.get('/v1/clusters/c1/instances/podinfo', () => {
        gets++
        return HttpResponse.json(current, { headers: { ETag: rv } })
      }),
      http.put('/v1/clusters/c1/instances/:n', async ({ request }) => {
        puts.push({
          url: new URL(request.url).pathname,
          ifMatch: request.headers.get('If-Match'),
          body: (await request.json()) as Body,
        })
        current = { ...instance, version: '1.2.0' }
        rv = '"6"'
        return HttpResponse.json(
          { instance: current, operation: { id: 'op-9', state: 'RUNNING' } },
          { status: 201 },
        )
      }),
    )
    const user = userEvent.setup()
    await screen.findByLabelText('Replicas')
    await user.click(screen.getByRole('radio', { name: /^1\.2\.0/ }))
    await waitFor(() => expect(screen.getByLabelText('Tag')).toHaveValue('v2'))
    await user.click(screen.getByRole('button', { name: 'Update' }))
    expect(await screen.findByText('operation op-9')).toBeInTheDocument()
    expect(puts[0]?.ifMatch).toBe('"5"')
    const before = gets

    await user.click(screen.getByRole('link', { name: 'Back to the instance' }))
    const now = await screen.findByRole('radio', { name: /^1\.2\.0/ })
    expect(now).toBeChecked()
    expect(now.closest('label')).toHaveTextContent('Current')
    expect(gets).toBeGreaterThan(before)
    await waitFor(() => expect(screen.getByLabelText('Replicas')).toHaveValue(1))
    await user.click(screen.getByRole('button', { name: 'Update' }))
    await screen.findByText('operation op-9')
    expect(puts[1]?.ifMatch).toBe('"6"')
  })

  it('does not let an empty fallback box remove every value', async () => {
    show(['operator'], '/clusters/c1/install', {
      versions: [
        version('1.1.0', 'default', {
          type: 'object',
          properties: { other: { $ref: '#/definitions/missing' } },
        }),
      ],
    })
    const user = userEvent.setup()
    await pickAddon(user)
    const box = await screen.findByLabelText('Values (YAML)')
    await waitFor(() => expect(box).not.toHaveValue(''))
    await user.clear(box)
    expect(
      await screen.findByText('YAML error: Write {} to remove every value.'),
    ).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Install' })).toBeDisabled()

    await user.click(box)
    await user.paste('{}')
    await waitFor(() => expect(screen.getByRole('button', { name: 'Install' })).toBeEnabled())
    expect(screen.getByText('This removes 3 keys: replicas, image, debug')).toBeInTheDocument()
  })

  it('warns when the values remove a key', async () => {
    show(['operator'])
    const user = userEvent.setup()
    await pickAddon(user)
    expect(await screen.findByLabelText('Tag')).toHaveValue('v1')
    expect(screen.queryByText(/This removes/)).not.toBeInTheDocument()
    await user.clear(screen.getByLabelText('Tag'))
    expect(await screen.findByText('This removes 1 key: image.tag')).toBeInTheDocument()
  })

  it('stops a draft made on an older rv until the user checks it', async () => {
    sessionStorage.setItem(
      draftKey,
      JSON.stringify({
        addon: 'podinfo',
        version: '1.1.0',
        name: null,
        diff: { replicas: 7 },
        freeform: '',
        etag: '"4"',
      }),
    )
    const { puts } = show(['operator'], route)
    const user = userEvent.setup()
    await waitFor(() => expect(screen.getByLabelText('Replicas')).toHaveValue(7))
    expect(
      screen.getByText(
        'This instance changed since you started editing. Check your changes, or discard the draft.',
      ),
    ).toBeInTheDocument()
    const update = screen.getByRole('button', { name: 'Update' })
    expect(update).toBeDisabled()
    await user.click(update)
    expect(puts).toHaveLength(0)

    await user.click(screen.getByRole('button', { name: 'Keep my changes' }))
    expect(screen.queryByText(/This instance changed/)).not.toBeInTheDocument()
    await user.click(screen.getByRole('button', { name: 'Update' }))
    expect(await screen.findByText('operation op-9')).toBeInTheDocument()
    expect(puts).toHaveLength(1)
    expect(puts[0]?.ifMatch).toBe('"5"')
    expect(puts[0]?.body.values).toEqual({ replicas: 7 })
  })

  it('discards a draft made on an older rv', async () => {
    sessionStorage.setItem(
      draftKey,
      JSON.stringify({
        addon: 'podinfo',
        version: '1.2.0',
        name: null,
        diff: { replicas: 7 },
        freeform: '',
        etag: '"4"',
      }),
    )
    show(['operator'], route)
    const user = userEvent.setup()
    await waitFor(() => expect(screen.getByLabelText('Replicas')).toHaveValue(7))
    await user.click(screen.getByRole('button', { name: 'Discard draft' }))
    await waitFor(() => expect(screen.getByLabelText('Replicas')).toHaveValue(1))
    expect(screen.getByRole('radio', { name: /^1\.1\.0/ })).toBeChecked()
    expect(screen.queryByText(/This instance changed/)).not.toBeInTheDocument()
    expect(sessionStorage.getItem(draftKey)).toBeNull()
  })

  it('keeps a draft made on the same rv without a notice', async () => {
    sessionStorage.setItem(
      draftKey,
      JSON.stringify({
        addon: 'podinfo',
        version: '1.1.0',
        name: null,
        diff: { replicas: 7 },
        freeform: '',
        etag: '"5"',
      }),
    )
    show(['operator'], route)
    await waitFor(() => expect(screen.getByLabelText('Replicas')).toHaveValue(7))
    expect(screen.queryByText(/This instance changed/)).not.toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Update' })).toBeEnabled()
  })

  it('blocks sending and shows the error when the base of a new version fails', async () => {
    show(['operator'], '/clusters/c1/install', {
      preview: (body) =>
        body.version === '1.2.0'
          ? HttpResponse.json(
              { title: 'x', status: 422, detail: 'version 1.2.0 cannot be read' },
              { status: 422 },
            )
          : undefined,
    })
    const user = userEvent.setup()
    await pickAddon(user)
    await screen.findByLabelText('Replicas')
    expect(screen.getByRole('button', { name: 'Install' })).toBeEnabled()
    await user.click(screen.getByRole('radio', { name: /^1\.2\.0/ }))
    expect(await screen.findByText('version 1.2.0 cannot be read')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Install' })).toBeDisabled()
    expect(screen.getByRole('button', { name: 'Preview' })).toBeDisabled()
  })
})
