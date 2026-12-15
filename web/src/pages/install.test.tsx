import { act, screen, waitFor, within } from '@testing-library/react'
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
  vi.useRealTimers()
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
  // invalidAllowed has one entry for each preview: whether it sent allow_invalid=true.
  const invalidAllowed: boolean[] = []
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
      invalidAllowed.push(new URL(request.url).searchParams.get('allow_invalid') === 'true')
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
  return { previews, previewNames, invalidAllowed, puts }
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
      <Route
        path="/clusters/:c"
        element={<Link to="/clusters/c1/instances/podinfo">Open the instance</Link>}
      />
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
      screen.getByText(
        'Version 0.9.0 takes no changes. Update moves the instance from 0.9.0 to 1.1.0.',
      ),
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
      screen.getByText(
        'Version 1.0.0 takes no changes. Update moves the instance from 1.0.0 to 1.1.0.',
      ),
    ).toBeInTheDocument()

    const user = userEvent.setup()
    const replicas = await screen.findByLabelText('Replicas')
    expect(replicas).toHaveValue(3)
    expect(replicas).toBeEnabled()
    await user.click(screen.getByRole('button', { name: 'Update to 1.1.0' }))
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
    await user.click(screen.getByRole('button', { name: 'Update to 1.2.0' }))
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
    await user.click(screen.getByRole('button', { name: 'Update to 1.2.0' }))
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

describe('The state of the instance', () => {
  const route = '/clusters/c1/instances/podinfo'
  const CHANGED = /^The instance changed after you opened this page/

  // live serves the instance from a row that a test can change while the page is open.
  function live() {
    const row = { instance: instance as Record<string, unknown>, rv: 5, gets: 0, fail: false }
    server.use(
      http.get('/v1/clusters/c1/instances/podinfo', () => {
        row.gets++
        if (row.fail) {
          return HttpResponse.json(
            { title: 'x', status: 500, detail: 'no database' },
            { status: 500 },
          )
        }
        return HttpResponse.json(row.instance, { headers: { ETag: `"${row.rv}"` } })
      }),
    )
    return row
  }
  const nextPoll = () => act(() => vi.advanceTimersByTimeAsync(10_100))
  const clock = () => {
    vi.useFakeTimers({ shouldAdvanceTime: true })
    return userEvent.setup({ advanceTimers: vi.advanceTimersByTime })
  }

  it('shows no old health when the state is unknown', async () => {
    show(['viewer'], route, { instance: { ...instance, state: 'UNKNOWN', health: 'Healthy' } })
    await screen.findByLabelText('Replicas')
    expect(screen.queryByText('Healthy')).not.toBeInTheDocument()
    expect(screen.getAllByText('Unknown')).toHaveLength(2)
  })

  it('follows the state, health, last error and warnings, and leaves the form alone', async () => {
    const user = clock()
    const { puts } = show(['operator'], route)
    const row = live()
    await setReplicas(user, '7')
    const input = screen.getByLabelText('Replicas')
    expect(input).toHaveFocus()
    expect(screen.getByText('Healthy')).toBeInTheDocument()

    row.instance = {
      ...instance,
      state: 'APPLYING',
      health: 'Degraded',
      last_error: 'image not found',
      warnings: ['the chart is old'],
    }
    await nextPoll()
    expect(await screen.findByText('Degraded')).toBeInTheDocument()
    expect(screen.getByText('Applying')).toBeInTheDocument()
    expect(screen.getByText('image not found')).toBeInTheDocument()
    expect(screen.getByText('the chart is old')).toBeInTheDocument()
    expect(screen.queryByText('Healthy')).not.toBeInTheDocument()
    expect(screen.queryByText(CHANGED)).not.toBeInTheDocument()
    // The same input, not a new one, with what the user typed.
    expect(screen.getByLabelText('Replicas')).toBe(input)
    expect(input).toHaveFocus()
    expect(input).toHaveValue(7)

    await user.click(screen.getByRole('button', { name: 'Update' }))
    await screen.findByText('operation op-9')
    expect(puts[0]?.ifMatch).toBe('"5"')
    expect(puts[0]?.body.values).toEqual({ replicas: 7 })
  })

  it('keeps the form and says so when a poll fails', async () => {
    const user = clock()
    show(['operator'], route)
    const row = live()
    await setReplicas(user, '7')
    row.fail = true
    // The test client does not retry.
    await nextPoll()
    expect(await screen.findByText('no database')).toBeInTheDocument()
    expect(screen.getByLabelText('Replicas')).toHaveValue(7)
    row.fail = false
    await nextPoll()
    await waitFor(() => expect(screen.queryByText('no database')).not.toBeInTheDocument())
  })

  it('reloads a change of somebody else under what the user typed', async () => {
    const user = clock()
    const { puts } = show(['operator'], route)
    const row = live()
    row.instance = { ...instance, values: { replicas: 1, image: { tag: 'v5' } } }
    await setReplicas(user, '7')

    row.instance = { ...instance, values: { replicas: 1, debug: true, image: { tag: 'v9' } } }
    row.rv = 6
    await nextPoll()
    const note = await screen.findByText(CHANGED)
    expect(note.closest('[role="status"]')).not.toBeNull()
    // Nothing moved yet, and nothing can be sent.
    expect(screen.getByLabelText('Replicas')).toHaveValue(7)
    expect(screen.getByLabelText('Tag')).toHaveValue('v5')
    expect(screen.getByRole('button', { name: 'Update' })).toBeDisabled()

    await user.click(screen.getByRole('button', { name: 'Reload' }))
    await waitFor(() => expect(screen.getByLabelText('Tag')).toHaveValue('v9'))
    expect(screen.getByLabelText('Replicas')).toHaveValue(7)
    expect(screen.queryByText(CHANGED)).not.toBeInTheDocument()
    expect(screen.queryByRole('alert')).not.toBeInTheDocument()

    await user.click(screen.getByRole('button', { name: 'Update' }))
    await screen.findByText('operation op-9')
    expect(puts[0]?.ifMatch).toBe('"6"')
    expect(puts[0]?.body.values).toEqual({ replicas: 7, debug: true, image: { tag: 'v9' } })
  })

  it('offers the reload right after a 412', async () => {
    show(['operator'], route, {
      put: () => HttpResponse.json({ title: 'x', status: 412, detail: 'rv' }, { status: 412 }),
    })
    const row = live()
    const user = userEvent.setup()
    await setReplicas(user, '7')
    row.instance = { ...instance, values: { replicas: 1, debug: true } }
    row.rv = 6
    await user.click(screen.getByRole('button', { name: 'Update' }))
    expect(await screen.findByText('Someone else changed this. Reload.')).toBeInTheDocument()
    await user.click(await screen.findByRole('button', { name: 'Reload' }))
    await waitFor(() => expect(screen.getByRole('button', { name: 'Update' })).toBeEnabled())
    expect(screen.queryByText('Someone else changed this. Reload.')).not.toBeInTheDocument()
    expect(screen.getByLabelText('Replicas')).toHaveValue(7)
  })

  it('reloads the version too, unless the user picked one', async () => {
    const user = clock()
    show(['operator'], route)
    const row = live()
    await screen.findByLabelText('Replicas')
    row.instance = { ...instance, version: '1.2.0' }
    row.rv = 6
    await nextPoll()
    await user.click(await screen.findByRole('button', { name: 'Reload' }))
    await waitFor(() => expect(screen.getByRole('radio', { name: /^1\.2\.0/ })).toBeChecked())
    expect(screen.getByRole('button', { name: 'Update' })).toBeInTheDocument()

    await user.click(screen.getByRole('radio', { name: /^1\.1\.0/ }))
    row.instance = { ...instance, version: '1.2.0', values: { replicas: 4 } }
    row.rv = 7
    await nextPoll()
    await user.click(await screen.findByRole('button', { name: 'Reload' }))
    await waitFor(() => expect(screen.getByLabelText('Replicas')).toHaveValue(4))
    expect(screen.getByRole('radio', { name: /^1\.1\.0/ })).toBeChecked()
  })

  // change saves another row on the server, waits for the poll and reloads.
  async function change(
    user: ReturnType<typeof userEvent.setup>,
    row: ReturnType<typeof live>,
    next: Record<string, unknown>,
  ) {
    row.instance = { ...instance, ...next }
    row.rv++
    await nextPoll()
    await user.click(await screen.findByRole('button', { name: 'Reload' }))
  }
  const conflict = async () =>
    (await screen.findByText(/^This instance changed since you started/)).closest<HTMLElement>(
      '[role="alert"]',
    )!
  const HOSTS = {
    type: 'object',
    properties: {
      replicas: { type: 'integer', title: 'Replicas' },
      hosts: { type: 'array', title: 'Hosts', items: { type: 'string' } },
      key: { type: 'string', title: 'Key', format: 'password' },
    },
  }

  it('asks when somebody else changed the same list', async () => {
    const user = clock()
    const { puts } = show(['operator'], route, { versions: [version('1.1.0', 'default', HOSTS)] })
    const row = live()
    row.instance = { ...instance, values: { hosts: ['a', 'b'] } }
    await user.type(await screen.findByDisplayValue('a'), '2')
    await change(user, row, { values: { hosts: ['a', 'b', 'c-by-other'] } })

    const note = await conflict()
    expect(note).toHaveTextContent('This instance changed since you started editing')
    expect(note).toHaveTextContent(
      'hosts: yours is ["a2","b"], the other one is ["a","b","c-by-other"]',
    )
    const update = screen.getByRole('button', { name: 'Update' })
    expect(update).toBeDisabled()
    expect(update).toHaveAttribute('aria-describedby', note.id)
    expect(screen.getByRole('button', { name: 'Preview' })).toHaveAttribute(
      'aria-describedby',
      note.id,
    )
    expect(screen.getByDisplayValue('a2')).toBeInTheDocument()

    await user.click(screen.getByRole('button', { name: 'Keep my changes' }))
    expect(screen.queryByRole('alert')).not.toBeInTheDocument()
    expect(screen.getByRole('heading', { name: 'Values' })).toHaveFocus()
    await user.click(update)
    await screen.findByText('operation op-9')
    expect(puts[0]?.body.values).toEqual({ hosts: ['a2', 'b'] })
  })

  it('asks when somebody else changed the same field, and can take the other value', async () => {
    const user = clock()
    show(['operator'], route)
    const row = live()
    await setReplicas(user, '7')
    await change(user, row, { values: { replicas: 4, debug: true } })
    const note = await conflict()
    expect(note).toHaveTextContent('replicas: yours is 7, the other one is 4')
    // debug is in the list of changes, and it is no conflict.
    expect(note).toHaveTextContent('debug')
    expect(note).not.toHaveTextContent('debug: yours')
    expect(screen.getByLabelText('Replicas')).toHaveValue(7)
    expect(screen.getByRole('button', { name: 'Update' })).toBeDisabled()

    await user.click(screen.getByRole('button', { name: 'Discard draft' }))
    await waitFor(() => expect(screen.getByLabelText('Replicas')).toHaveValue(4))
    expect(screen.queryByRole('alert')).not.toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Update' })).toBeEnabled()
  })

  it('does not ask when both made the same change', async () => {
    const user = clock()
    show(['operator'], route)
    const row = live()
    await setReplicas(user, '7')
    await change(user, row, { values: { replicas: 7 } })
    expect(await screen.findByText(/^The page shows the instance as it is now/)).toBeInTheDocument()
    expect(screen.queryByRole('alert')).not.toBeInTheDocument()
  })

  it('asks after a change of a value that is inside the one of the user', async () => {
    const user = clock()
    show(['operator'], route)
    const row = live()
    row.instance = { ...instance, values: { image: { tag: 'v5' } } }
    await user.type(await screen.findByLabelText('Tag'), '-mine')
    // Somebody else took the whole image out, so the one of the catalog is back.
    await change(user, row, { values: {} })
    expect(await conflict()).toHaveTextContent(
      'image: yours is {"tag":"v5-mine"}, the other one is {"tag":"v1"}',
    )
  })

  it('asks when the free-form text has the same value', async () => {
    const user = clock()
    show(['admin'], route)
    const row = live()
    await screen.findByLabelText('Replicas')
    await user.click(screen.getByLabelText('Free-form values (YAML)'))
    await user.paste('replicas: 9 # mine\n')
    await change(user, row, { values: { replicas: 4 } })
    expect(await conflict()).toHaveTextContent('replicas: yours is 9, the other one is 4')
    expect(screen.getByLabelText('Free-form values (YAML)')).toHaveValue('replicas: 9 # mine\n')
  })

  it('does not show the value of a field that the form hides', async () => {
    const user = clock()
    show(['operator'], route, { versions: [version('1.1.0', 'default', HOSTS)] })
    const row = live()
    row.instance = { ...instance, values: { key: 'old' } }
    const key = await screen.findByLabelText('Key')
    expect(key).toHaveAttribute('type', 'password')
    await user.type(key, '-mine')
    await change(user, row, { values: { key: 'the-other-one' } })
    const note = await conflict()
    expect(note).toHaveTextContent('key: the values are different')
    expect(note).not.toHaveTextContent('the-other-one')
    expect(note).not.toHaveTextContent('old-mine')
  })

  it('asks when the user picked a version and somebody else moved it', async () => {
    const user = clock()
    show(['operator'], route, {
      versions: [...VERSIONS, version('1.3.0', 'available')],
    })
    const row = live()
    await user.click(await screen.findByRole('radio', { name: /^1\.2\.0/ }))
    await change(user, row, { version: '1.3.0' })
    const note = await conflict()
    expect(note).toHaveTextContent('You picked version 1.2.0, and the instance has 1.3.0 now.')
    expect(screen.getByRole('button', { name: 'Downgrade to 1.2.0' })).toBeDisabled()
  })

  it('asks before it installs an uninstalled instance again', async () => {
    const user = clock()
    const { puts } = show(['operator'], route)
    const row = live()
    await screen.findByLabelText('Replicas')
    await change(user, row, { desired: false, state: 'DISABLED', health: '' })
    const note = await conflict()
    expect(note).toHaveTextContent('Somebody uninstalled this instance')
    expect(screen.queryByRole('button', { name: /Update/ })).not.toBeInTheDocument()
    const again = screen.getByRole('button', { name: 'Install again' })
    expect(again).toBeDisabled()
    await user.click(screen.getByRole('button', { name: 'Keep my changes' }))
    expect(again).toBeEnabled()
    await user.click(again)
    await screen.findByText('operation op-9')
    expect(puts[0]?.ifMatch).toBe('"6"')
  })

  it('lists what changed when nothing is in conflict, and puts the focus there', async () => {
    const user = clock()
    show(['operator'], route)
    const row = live()
    await setReplicas(user, '7')
    row.instance = { ...instance, version: '1.2.0', values: { replicas: 1, image: { tag: 'v9' } } }
    row.rv = 6
    await nextPoll()
    const reload = await screen.findByRole('button', { name: 'Reload' })
    const before = screen.getByRole('button', { name: 'Update' })
    expect(before.getAttribute('aria-describedby')).toBe(reload.closest('[role="status"]')!.id)
    expect(screen.getByRole('button', { name: 'Preview' })).toHaveAttribute(
      'aria-describedby',
      reload.closest('[role="status"]')!.id,
    )
    await user.click(reload)
    const note = (await screen.findByText(/^The page shows the instance as it is now/)).closest(
      '[role="status"]',
    )!
    expect(note).toHaveTextContent('Version: from 1.1.0 to 1.2.0')
    expect(within(note as HTMLElement).getByText('image.tag')).toBeInTheDocument()
    expect(note).not.toHaveTextContent('replicas')
    expect(note).toHaveFocus()
    expect(screen.queryByRole('alert')).not.toBeInTheDocument()
    expect(screen.getByLabelText('Replicas')).toHaveValue(7)
    await waitFor(() => expect(screen.getByRole('button', { name: 'Update' })).toBeEnabled())
  })

  const TYPED = 'replicas: 7 # mine\nimage: [half'
  const boxed = (schema: unknown) => [
    version('1.1.0', 'default', {}),
    version('1.2.0', 'available', schema),
  ]
  it.each([
    ['no schema', {}],
    ['a form', schema],
  ])('keeps the text in the YAML box when the new version has %s', async (_, next) => {
    const user = clock()
    const { puts } = show(['operator'], route, { versions: boxed(next) })
    const row = live()
    await waitFor(() => expect(screen.getByLabelText('Values (YAML)')).toBeEnabled())
    await user.clear(screen.getByLabelText('Values (YAML)'))
    await user.paste(TYPED)
    await change(user, row, { version: '1.2.0', values: { replicas: 2 } })
    const note = await conflict()
    await act(() => vi.advanceTimersByTimeAsync(500))
    expect(screen.getByLabelText('Values (YAML)')).toHaveValue(TYPED)
    expect(screen.getByRole('radio', { name: /^1\.2\.0/ })).toBeChecked()
    expect(note).toHaveTextContent('Version: from 1.1.0 to 1.2.0')
    expect(note).toHaveTextContent('replicas')
    expect(note).toHaveTextContent(
      'The text in the box did not change. Update sends the values in it for version 1.2.0.',
    )

    // Text that cannot be read cannot be compared, so no old value is shown.
    expect(note).toHaveTextContent('The page compares your text when its YAML is correct.')
    expect(note).not.toHaveTextContent('yours is')
    const box = screen.getByLabelText('Values (YAML)')
    await user.clear(box)
    await user.paste('replicas: 7 # mine\n')
    expect(note).toHaveTextContent('replicas: yours is 7, the other one is 2')
    await user.click(screen.getByRole('button', { name: 'Keep my changes' }))
    expect(screen.getByLabelText('Values (YAML)')).toHaveValue('replicas: 7 # mine\n')
    // The box has no image and no debug: the values are exactly the ones in it.
    expect(screen.getByText('This removes 2 keys: image, debug')).toBeInTheDocument()
    await user.click(screen.getByRole('button', { name: 'Update' }))
    await screen.findByText('operation op-9')
    expect(puts[0]?.body).toMatchObject({
      version: '1.2.0',
      values: { replicas: 7, image: null, debug: null },
    })
  })

  it('asks about the text in the YAML box when only the version moved', async () => {
    const user = clock()
    show(['operator'], route, { versions: boxed({}) })
    const row = live()
    await waitFor(() => expect(screen.getByLabelText('Values (YAML)')).toBeEnabled())
    await user.clear(screen.getByLabelText('Values (YAML)'))
    await user.paste('replicas: 1\n')
    await change(user, row, { version: '1.2.0' })
    expect(await conflict()).toHaveTextContent('for version 1.2.0')
    expect(screen.getByRole('button', { name: 'Update' })).toBeDisabled()
  })

  it('shows the form of the new version when the user throws the text away', async () => {
    const user = clock()
    show(['operator'], route, { versions: boxed(schema) })
    const row = live()
    await waitFor(() => expect(screen.getByLabelText('Values (YAML)')).toBeEnabled())
    await user.clear(screen.getByLabelText('Values (YAML)'))
    await user.paste('replicas: 7\n')
    await change(user, row, { version: '1.2.0', values: { replicas: 2 } })
    await user.click(await screen.findByRole('button', { name: 'Keep my changes' }))
    await user.click(screen.getByRole('button', { name: 'Discard draft' }))
    expect(await screen.findByLabelText('Replicas')).toHaveValue(2)
    expect(screen.queryByLabelText('Values (YAML)')).not.toBeInTheDocument()
  })

  it('merges a restored draft too, and lists what changed', async () => {
    const user = clock()
    const first = show(['operator'], route)
    const row = live()
    await setReplicas(user, '7')
    await waitFor(() =>
      expect(sessionStorage.getItem(`rm-draft:${route}`)).toContain('"replicas":7'),
    )
    first.unmount()

    show(['operator'], route)
    const now = live()
    now.instance = { ...row.instance, values: { replicas: 1, debug: true } }
    now.rv = 6
    const note = await screen.findByText(/^The page shows the instance as it is now/)
    expect(note.closest('[role="status"]')).toHaveTextContent('debug')
    await waitFor(() => expect(screen.getByLabelText('Replicas')).toHaveValue(7))
    expect(screen.queryByRole('alert')).not.toBeInTheDocument()
    // The next change is in conflict with the draft.
    await change(user, now, { values: { replicas: 3, debug: true } })
    expect(await conflict()).toHaveTextContent('replicas: yours is 7, the other one is 3')
  })

  it('asks for a restored draft that is in conflict', async () => {
    const user = clock()
    const first = show(['operator'], route)
    live()
    await setReplicas(user, '7')
    await waitFor(() =>
      expect(sessionStorage.getItem(`rm-draft:${route}`)).toContain('"replicas":7'),
    )
    first.unmount()
    show(['operator'], route)
    const now = live()
    now.instance = { ...instance, values: { replicas: 4 } }
    now.rv = 6
    expect(await conflict()).toHaveTextContent('replicas: yours is 7, the other one is 4')
    await waitFor(() => expect(screen.getByLabelText('Replicas')).toHaveValue(7))
    expect(screen.getByRole('button', { name: 'Update' })).toBeDisabled()
  })

  it('counts the free-form text of a restored draft, before the addon is read', async () => {
    const copy = { values: { replicas: 1 }, version: '1.1.0', namespace: 'podinfo', desired: true }
    sessionStorage.setItem(
      `rm-draft:${route}`,
      JSON.stringify({
        addon: 'podinfo',
        version: '1.1.0',
        name: null,
        diff: { replicas: 1 },
        freeform: 'replicas: 9',
        etag: '"4"',
        seen: copy,
        pin: { etag: '"4"', copy },
      }),
    )
    show(['operator'], route, { instance: { ...instance, values: { replicas: 4 } } })
    server.use(http.get('/v1/addons/:a', () => HttpResponse.json(addon('podinfo', true))))
    expect(await conflict()).toHaveTextContent('replicas')
  })

  it('asks when the other change went back to the default of a new version', async () => {
    const user = clock()
    show(['operator'], route)
    const row = live()
    row.instance = { ...instance, values: { replicas: 5 } }
    await waitFor(() => expect(screen.getByLabelText('Replicas')).toHaveValue(5))
    // 1 is the default of 1.1.0, and 2 is the one of 1.2.0.
    await setReplicas(user, '1')
    await change(user, row, { version: '1.2.0', values: {} })
    await conflict()
    await waitFor(async () =>
      expect(await conflict()).toHaveTextContent('replicas: yours is 1, the other one is 2'),
    )
  })

  it('starts again when the name has another addon now, and says so first', async () => {
    const user = clock()
    const { puts } = show(['operator'], route)
    const row = live()
    await setReplicas(user, '7')
    row.instance = { ...instance, addon: 'demo', values: { replicas: 2 } }
    row.rv = 6
    await nextPoll()
    const reload = await screen.findByRole('button', { name: 'Reload' })
    const note = reload.closest('[role="status"]')
    expect(note).toHaveTextContent(
      'It has the addon demo now, so Reload throws away what you typed.',
    )
    expect(note).not.toHaveTextContent('What you typed stays')
    await user.click(reload)
    await waitFor(() => expect(screen.getByLabelText('Replicas')).toHaveValue(2))
    expect(screen.getByRole('heading', { name: 'Values' })).toHaveFocus()
    await user.click(screen.getByRole('button', { name: 'Update' }))
    await screen.findByText('operation op-9')
    expect(puts[0]?.body).toMatchObject({ addon: 'demo', values: { replicas: 2 } })
  })

  it('shows a viewer the note and the new values, with no write button', async () => {
    const user = clock()
    show(['viewer'], route)
    const row = live()
    expect(await screen.findByLabelText('Replicas')).toHaveValue(1)
    row.instance = { ...instance, values: { replicas: 4 } }
    row.rv = 6
    await nextPoll()
    await user.click(await screen.findByRole('button', { name: 'Reload' }))
    await waitFor(() => expect(screen.getByLabelText('Replicas')).toHaveValue(4))
    expect(screen.queryByRole('button')).not.toBeInTheDocument()
    expect(screen.queryByRole('alert')).not.toBeInTheDocument()
  })

  it('does not take the own save of the user for a change of somebody else', async () => {
    const user = clock()
    show(['operator'], route)
    const row = live()
    await setReplicas(user, '7')
    let answer = () => {}
    server.use(
      http.put('/v1/clusters/c1/instances/podinfo', async () => {
        // The server saved the change, and its answer takes longer than a poll.
        row.instance = { ...instance, values: { replicas: 7 }, state: 'APPLYING' }
        row.rv = 6
        await new Promise<void>((done) => (answer = done))
        return HttpResponse.json({ instance: row.instance, operation: { id: 'op-9' } })
      }),
    )
    await user.click(screen.getByRole('button', { name: 'Update' }))
    await nextPoll()
    expect(await screen.findByText('Applying')).toBeInTheDocument()
    expect(screen.queryByText(CHANGED)).not.toBeInTheDocument()
    answer()
    expect(await screen.findByText('operation op-9')).toBeInTheDocument()
  })

  it('reads the instance again on the next visit', async () => {
    const user = userEvent.setup()
    show(['operator'], route)
    const row = live()
    await screen.findByLabelText('Replicas')
    await user.click(screen.getByRole('button', { name: 'Update' }))
    await screen.findByText('operation op-9')
    await user.click(screen.getByRole('link', { name: 'Back to the instance' }))
    await screen.findByLabelText('Replicas')
    // This visit leaves the page without a write.
    await user.click(screen.getByRole('link', { name: 'c1' }))
    row.instance = { ...instance, values: { replicas: 4 }, health: 'Degraded' }
    row.rv = 6
    await user.click(await screen.findByRole('link', { name: 'Open the instance' }))
    expect(await screen.findByText('Degraded')).toBeInTheDocument()
    expect(await screen.findByLabelText('Replicas')).toHaveValue(4)
    expect(screen.queryByText(CHANGED)).not.toBeInTheDocument()
  })
})

describe('The version of an existing instance', () => {
  const route = '/clusters/c1/instances/podinfo'
  const on = (v: string) => ({ instance: { ...instance, version: v } })
  const noDefault = [
    version('v1.13.0', 'available'),
    version('v1.14.0', 'deprecated'),
    version('v1.15.0', 'available'),
    version('v1.9.0', 'available'),
  ]
  const order = async () =>
    within(await screen.findByRole('radiogroup', { name: 'Version' }))
      .getAllByRole('radio')
      .map((r) => r.getAttribute('value'))

  it('picks nothing when the version takes no changes and there is no default', async () => {
    const { previews } = show(['operator'], route, { versions: noDefault, ...on('v1.14.0') })
    expect(await order()).toEqual(['v1.15.0', 'v1.14.0', 'v1.13.0', 'v1.9.0'])
    for (const r of screen.getAllByRole('radio')) expect(r).not.toBeChecked()
    expect(
      screen.getByText('Version v1.14.0 takes no changes. Pick a version to change values.'),
    ).toBeInTheDocument()
    const replicas = await screen.findByLabelText('Replicas')
    expect(replicas).toHaveValue(1)
    expect(replicas).toBeDisabled()
    expect(screen.getByRole('button', { name: 'Update' })).toBeDisabled()
    expect(screen.getByRole('button', { name: 'Preview' })).toBeDisabled()
    expect(previews).toHaveLength(0)
    // The user typed nothing yet.
    expect(screen.queryByText(KEPT)).not.toBeInTheDocument()
  })

  const KEPT =
    'These are the values of the instance. What you typed is kept, and it comes back when you pick a version.'

  it('says that the edits come back after a reload to a version that takes no changes', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true })
    const user = userEvent.setup({ advanceTimers: vi.advanceTimersByTime })
    show(['operator'], route, { versions: noDefault, ...on('v1.13.0') })
    let row = { ...instance, version: 'v1.13.0' }
    let rv = 5
    server.use(
      http.get('/v1/clusters/c1/instances/podinfo', () =>
        HttpResponse.json(row, { headers: { ETag: `"${rv}"` } }),
      ),
    )
    await setReplicas(user, '7')
    row = { ...instance, version: 'v1.14.0' }
    rv = 6
    await act(() => vi.advanceTimersByTimeAsync(10_100))
    await user.click(await screen.findByRole('button', { name: 'Reload' }))

    expect(await screen.findByText(KEPT)).toHaveAttribute('role', 'status')
    expect(screen.getByLabelText('Replicas')).toHaveValue(1)
    await user.click(screen.getByRole('radio', { name: /^v1\.15\.0/ }))
    await waitFor(() => expect(screen.getByLabelText('Replicas')).toHaveValue(7))
    expect(screen.queryByText(KEPT)).not.toBeInTheDocument()
  })

  it('keeps the edits of a draft when no version takes changes', async () => {
    sessionStorage.setItem(
      `rm-draft:${route}`,
      JSON.stringify({
        addon: 'podinfo',
        version: 'v1.14.0',
        name: null,
        diff: { replicas: 7 },
        freeform: '',
        etag: '"5"',
      }),
    )
    show(['operator'], route, {
      versions: [version('v1.14.0', 'deprecated')],
      ...on('v1.14.0'),
    })
    expect(
      await screen.findByText(
        'These are the values of the instance. What you typed is kept, and it comes back when a version takes changes.',
      ),
    ).toBeInTheDocument()
  })

  it('names the move on the button and in the note', async () => {
    const { puts } = show(['operator'], route, { versions: noDefault, ...on('v1.14.0') })
    const user = userEvent.setup()
    await user.click(await screen.findByRole('radio', { name: /^v1\.15\.0/ }))
    const up = await screen.findByRole('button', { name: 'Update to v1.15.0' })
    expect(
      screen.getByText(
        'Version v1.14.0 takes no changes. Update moves the instance from v1.14.0 to v1.15.0.',
      ),
    ).toBeInTheDocument()
    await waitFor(() => expect(up).toBeEnabled())

    await user.click(screen.getByRole('radio', { name: /^v1\.9\.0/ }))
    const down = await screen.findByRole('button', { name: 'Downgrade to v1.9.0' })
    expect(
      screen.getByText(
        'Version v1.14.0 takes no changes. Downgrade moves the instance from v1.14.0 to v1.9.0, an older version.',
      ),
    ).toHaveAttribute('role', 'status')
    await waitFor(() => expect(down).toBeEnabled())
    await user.click(down)
    await screen.findByText('operation op-9')
    expect(puts[0]?.body.version).toBe('v1.9.0')
  })

  it('says Update with no version when the version stays', async () => {
    show(['operator'], route, { versions: noDefault, ...on('v1.13.0') })
    expect(await screen.findByRole('radio', { name: /^v1\.13\.0/ })).toBeChecked()
    expect(screen.getByRole('button', { name: 'Update' })).toBeInTheDocument()
    expect(screen.queryByText(/moves the instance/)).not.toBeInTheDocument()
  })

  it('stays on its version when the version of a draft is gone', async () => {
    sessionStorage.setItem(
      `rm-draft:${route}`,
      JSON.stringify({
        addon: 'podinfo',
        version: '0.5.0',
        name: null,
        diff: { replicas: 7 },
        freeform: '',
        etag: '"5"',
      }),
    )
    show(['operator'], route, on('1.2.0'))
    await waitFor(() => expect(screen.getByLabelText('Replicas')).toHaveValue(7))
    expect(screen.getByRole('radio', { name: /^1\.2\.0/ })).toBeChecked()
  })
})

describe('The version of a new install', () => {
  it('is the newest release when there is no default', async () => {
    show(['operator'], '/clusters/c1/install', {
      versions: [
        version('1.10.0', 'available'),
        version('1.9.0', 'available'),
        version('2.0.0-rc.1', 'available'),
      ],
    })
    await pickAddon(userEvent.setup())
    const versions = await screen.findByRole('radiogroup', { name: 'Version' })
    expect(
      within(versions)
        .getAllByRole('radio')
        .map((r) => r.getAttribute('value')),
    ).toEqual(['2.0.0-rc.1', '1.10.0', '1.9.0'])
    expect(within(versions).getByRole('radio', { name: /^1\.10\.0/ })).toBeChecked()
  })
})

describe('A schema with a required key and no default', () => {
  const needs = {
    type: 'object',
    required: ['clusterID'],
    properties: {
      clusterID: { type: 'string', title: 'Cluster ID' },
      replicas: { type: 'integer', title: 'Replicas' },
    },
  }
  const missing = "values: values do not match the schema: at '': missing property 'clusterID'"
  const MARK = 'This value is missing.'

  // It answers as the API does: 422 for values without the key, and 200 with
  // values_error when allow_invalid is on.
  const needsKey = (o: Opts = {}) => {
    const calls: { allowed: boolean[] } = { allowed: [] }
    return {
      calls,
      opts: {
        versions: [version('1.1.0', 'default', needs)],
        ...o,
      } as Opts,
      use() {
        server.use(
          http.post('/v1/clusters/c1/instances/:n\\:preview', async ({ request }) => {
            const allowed = new URL(request.url).searchParams.get('allow_invalid') === 'true'
            calls.allowed.push(allowed)
            const values = ((await request.json()) as Body).values ?? {}
            const bad = typeof values.clusterID !== 'string'
            if (bad && !allowed) {
              return HttpResponse.json(
                { title: 'x', status: 422, detail: missing },
                { status: 422 },
              )
            }
            return HttpResponse.json({
              values: { replicas: 1, ...values },
              application: {},
              ...(bad ? { values_error: missing } : {}),
            })
          }),
        )
      },
    }
  }

  it('opens the form, marks the field, and installs after a valid preview', async () => {
    const s = needsKey()
    const { puts } = show(['operator'], '/clusters/c1/install', s.opts)
    s.use()
    const user = userEvent.setup()
    await pickAddon(user)
    const field = await screen.findByLabelText(/^Cluster ID/)
    expect(field).toBeEnabled()
    expect(s.calls.allowed).toEqual([true])
    expect(screen.getByText(MARK)).toBeInTheDocument()
    expect(field.getAttribute('aria-describedby')).toContain(
      screen.getByText(MARK).parentElement!.id,
    )
    expect(screen.getByText(/missing property 'clusterID'/)).toBeInTheDocument()
    expect(screen.getByText(/^Some values are missing/)).toBeInTheDocument()
    const install = screen.getByRole('button', { name: 'Install' })
    expect(install).toBeDisabled()

    // A preview that is not valid does not open Install.
    await user.click(screen.getByRole('button', { name: 'Preview' }))
    expect(await screen.findByRole('alert')).toHaveTextContent(missing)
    expect(install).toBeDisabled()

    await user.type(field, 'abc')
    expect(screen.queryByText(MARK)).not.toBeInTheDocument()
    expect(install).toBeDisabled()
    // The field has a value, so nothing says that it is missing.
    const why = screen.getByText(/^This version needs values from you/)
    expect(install).toHaveAttribute('aria-describedby', why.closest('[role="status"]')!.id)
    // Preview is the way out of this one, so the note does not say why it is off.
    expect(screen.getByRole('button', { name: 'Preview' })).not.toHaveAttribute('aria-describedby')
    expect(screen.queryByText(/^Some values are missing/)).not.toBeInTheDocument()
    expect(screen.queryByText(/before yours/)).not.toBeInTheDocument()
    await user.click(screen.getByRole('button', { name: 'Preview' }))
    await waitFor(() => expect(install).toBeEnabled())
    expect(s.calls.allowed).toEqual([true, false, false])
    expect(screen.queryByText(/missing property 'clusterID'/)).not.toBeInTheDocument()

    // Other values need a new preview.
    await user.type(field, 'd')
    expect(install).toBeDisabled()
    await user.click(screen.getByRole('button', { name: 'Preview' }))
    await waitFor(() => expect(install).toBeEnabled())
    await user.click(install)
    await screen.findByText('operation op-9')
    expect(puts[0]?.body.values).toEqual({ clusterID: 'abcd' })
  })

  it('needs a new preview when the name changes', async () => {
    const s = needsKey()
    show(['operator'], '/clusters/c1/install', s.opts)
    s.use()
    const user = userEvent.setup()
    await pickAddon(user)
    await user.type(await screen.findByLabelText(/^Cluster ID/), 'abc')
    await user.click(screen.getByRole('button', { name: 'Preview' }))
    const install = screen.getByRole('button', { name: 'Install' })
    await waitFor(() => expect(install).toBeEnabled())
    await user.type(screen.getByLabelText('Name'), '-two')
    expect(install).toBeDisabled()
  })

  it('changes an instance that has the key', async () => {
    const s = needsKey({ instance: { ...instance, values: { clusterID: 'abc' } } })
    const { puts } = show(['operator'], '/clusters/c1/instances/podinfo', s.opts)
    s.use()
    const user = userEvent.setup()
    expect(await screen.findByLabelText(/^Cluster ID/)).toHaveValue('abc')
    expect(screen.queryByText(MARK)).not.toBeInTheDocument()
    await setReplicas(user, '3')
    expect(screen.getByRole('button', { name: 'Update' })).toBeDisabled()
    expect(screen.getByText(/^This version needs values from you/)).toBeInTheDocument()
    expect(screen.queryByText(/missing/)).not.toBeInTheDocument()
    await user.click(screen.getByRole('button', { name: 'Preview' }))
    await waitFor(() => expect(screen.getByRole('button', { name: 'Update' })).toBeEnabled())
    await user.click(screen.getByRole('button', { name: 'Update' }))
    await screen.findByText('operation op-9')
    expect(puts[0]?.body.values).toEqual({ clusterID: 'abc', replicas: 3 })
  })

  it('asks for no preview when the base is valid', async () => {
    const { invalidAllowed } = show(['operator'])
    await pickAddon(userEvent.setup())
    await screen.findByLabelText('Replicas')
    expect(invalidAllowed).toEqual([true])
    expect(screen.getByRole('button', { name: 'Install' })).toBeEnabled()
  })
})
