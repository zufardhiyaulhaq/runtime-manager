import { screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { http, HttpResponse } from 'msw'
import { Route, Routes } from 'react-router'
import { describe, expect, it, vi } from 'vitest'
import { server } from '../test/msw'
import { renderWithProviders, useUser, type Role } from '../test/utils'
import Cluster from './cluster'

vi.mock('../api/redirect', () => ({ redirectToLogin: vi.fn() }))

// useUser is a test helper, not a hook.
const loginAs = useUser

const cluster = {
  name: 'c1',
  state: 'READY',
  labels: { tier: 'one' },
  inventory: 'main',
  inventory_missing: true,
  inventory_note: 'endpoint differs',
  last_error: '',
}

const instance = (n: string) => ({
  cluster: 'c1',
  instance: n,
  addon: 'cert-manager',
  version: '1.2.0',
  state: 'READY',
  health: 'Healthy',
})

type Opts = {
  cluster?: Record<string, unknown>
  instances?: unknown[]
  next?: string
  policy?: string
}

function mock(o: Opts = {}) {
  server.use(
    http.get('/v1/clusters/c1', () =>
      HttpResponse.json(o.cluster ?? cluster, { headers: { ETag: '"7"' } }),
    ),
    http.get('/v1/clusters/c1/instances', ({ request }) => {
      const cursor = new URL(request.url).searchParams.get('cursor')
      if (cursor === 'p2') return HttpResponse.json({ items: [instance('late-one')] })
      return HttpResponse.json({
        items: o.instances ?? [instance('cm-a'), instance('cm-b')],
        next_cursor: o.next ?? '',
      })
    }),
    http.get('/v1/clusters/c1/instances/cm-a', () =>
      HttpResponse.json(instance('cm-a'), { headers: { ETag: '"3"' } }),
    ),
    http.get('/v1/addons/cert-manager', () =>
      HttpResponse.json({ name: 'cert-manager', uninstall_policy: o.policy ?? 'cascade' }),
    ),
    http.get('/v1/clusters/c1/namespaces', () =>
      HttpResponse.json({ items: [{ cluster: 'c1', name: 'ns-one', labels: { a: 'b' } }] }),
    ),
    http.get('/v1/clusters/c1/capabilities', () =>
      HttpResponse.json({
        cluster: 'c1',
        categories: { tls: [{ instance: 'cm-a', addon: 'cert-manager', version: '1.2.0' }] },
      }),
    ),
    http.get('/v1/operations', ({ request }) => {
      expect(new URL(request.url).searchParams.get('cluster')).toBe('c1')
      return HttpResponse.json({
        items: [{ id: 'op-1', kind: 'install', cluster: 'c1', instance: 'cm-a', state: 'FAILED' }],
      })
    }),
    http.get('/v1/audit', ({ request }) => {
      expect(new URL(request.url).searchParams.get('object')).toBe('cluster/c1')
      return HttpResponse.json({
        items: [
          {
            id: 1,
            at: '2026-12-01T10:00:00Z',
            actor: 'user:a@example.com',
            action: 'onboard',
            object_kind: 'cluster',
            object_key: 'c1',
          },
        ],
      })
    }),
    http.get('/v1/orphans', ({ request }) => {
      expect(new URL(request.url).searchParams.get('cluster')).toBe('c1')
      return HttpResponse.json({
        items: [
          {
            argocd_instance: 'main',
            cluster: 'c1',
            project: 'addons',
            name: 'stray-app',
            first_seen: '2026-12-01T10:00:00Z',
            last_seen: '2026-12-02T10:00:00Z',
          },
        ],
      })
    }),
  )
}

function show(roles: Role[], opts: Opts = {}, route = '/clusters/c1') {
  loginAs(roles)
  mock(opts)
  return renderWithProviders(
    <Routes>
      <Route path="/clusters/:c" element={<Cluster />} />
      <Route path="/operations/:id" element={<p>operation page</p>} />
    </Routes>,
    route,
  )
}

describe('Cluster header', () => {
  it('shows state, labels and inventory flags', async () => {
    show(['viewer'])
    expect(await screen.findByRole('heading', { name: 'c1' })).toBeInTheDocument()
    expect(await screen.findByText('Ready')).toBeInTheDocument()
    expect(screen.getByText('tier=one')).toBeInTheDocument()
    expect(screen.getByText('Missing from inventory')).toBeInTheDocument()
    expect(screen.getByText('endpoint differs')).toBeInTheDocument()
  })

  it('renders hostile text as text', async () => {
    const { container } = show(['viewer'], {
      cluster: {
        ...cluster,
        labels: { x: '<script>alert(1)</script>' },
        inventory_note: '<b>note</b>',
      },
    })
    expect(await screen.findByText('x=<script>alert(1)</script>')).toBeInTheDocument()
    expect(screen.getByText('<b>note</b>')).toBeInTheDocument()
    expect(container.querySelector('script, b')).toBeNull()
  })

  it('shows the problem detail when the cluster is not found', async () => {
    useUser(['viewer'])
    server.use(
      http.get('/v1/clusters/c1', () =>
        HttpResponse.json(
          { title: 'x', status: 404, detail: 'cluster c1 not found' },
          { status: 404 },
        ),
      ),
    )
    renderWithProviders(
      <Routes>
        <Route path="/clusters/:c" element={<Cluster />} />
      </Routes>,
      '/clusters/c1',
    )
    expect(await screen.findByText('cluster c1 not found')).toBeInTheDocument()
  })
})

describe('Cluster tabs', () => {
  it('shows the health as unknown when the state is unknown', async () => {
    show(['viewer'], { instances: [{ ...instance('cm-a'), state: 'UNKNOWN' }, instance('cm-b')] })
    const table = await screen.findByRole('table', { name: 'Instances' })
    const row = (n: string) => within(table).getByRole('link', { name: n }).closest('tr')!
    expect(within(row('cm-a')).getAllByText('Unknown')).toHaveLength(2)
    expect(within(row('cm-a')).queryByText('Healthy')).not.toBeInTheDocument()
    expect(within(row('cm-b')).getByText('Healthy')).toBeInTheDocument()
  })

  it('lists instances first and loads more', async () => {
    show(['viewer'], { next: 'p2' })
    const user = userEvent.setup()
    const table = await screen.findByRole('table', { name: 'Instances' })
    const link = within(table).getByRole('link', { name: 'cm-a' })
    expect(link).toHaveAttribute('href', '/clusters/c1/instances/cm-a')
    expect(within(table).getAllByText('cert-manager')).toHaveLength(2)
    await user.click(screen.getByRole('button', { name: 'Load more' }))
    expect(await screen.findByRole('link', { name: 'late-one' })).toBeInTheDocument()
  })

  it('shows each other tab and keeps the tab in the URL', async () => {
    show(['viewer'])
    const user = userEvent.setup()
    await screen.findByRole('table', { name: 'Instances' })

    await user.click(screen.getByRole('tab', { name: 'Namespaces' }))
    expect(await screen.findByText('ns-one')).toBeInTheDocument()
    expect(screen.getByText('a=b')).toBeInTheDocument()

    await user.click(screen.getByRole('tab', { name: 'Capabilities' }))
    expect(await screen.findByText('tls')).toBeInTheDocument()
    expect(screen.getByRole('link', { name: 'cm-a' })).toHaveAttribute(
      'href',
      '/clusters/c1/instances/cm-a',
    )

    await user.click(screen.getByRole('tab', { name: 'Operations' }))
    expect(await screen.findByRole('link', { name: 'install' })).toHaveAttribute(
      'href',
      '/operations/op-1',
    )
    expect(screen.getByText('Failed')).toBeInTheDocument()
    // created_at is when the Operation was made, not when it started.
    expect(screen.getByRole('columnheader', { name: 'Created' })).toBeInTheDocument()
    expect(screen.queryByRole('columnheader', { name: 'Started' })).not.toBeInTheDocument()

    await user.click(screen.getByRole('tab', { name: 'Activity' }))
    expect(await screen.findByText('onboard')).toBeInTheDocument()
    expect(screen.getByText('user:a@example.com')).toBeInTheDocument()

    await user.click(screen.getByRole('tab', { name: 'Orphans' }))
    expect(await screen.findByText('stray-app')).toBeInTheDocument()
  })

  it('opens the tab named in the URL', async () => {
    show(['viewer'], {}, '/clusters/c1?tab=orphans')
    expect(await screen.findByText('stray-app')).toBeInTheDocument()
    expect(screen.getByRole('tab', { name: 'Orphans' })).toHaveAttribute('aria-selected', 'true')
  })
})

describe('Cluster actions by role', () => {
  it('shows a viewer no actions', async () => {
    show(['viewer'])
    await screen.findByRole('table', { name: 'Instances' })
    expect(screen.queryByRole('link', { name: 'Install' })).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /Uninstall/ })).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Rotate token' })).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Offboard' })).not.toBeInTheDocument()
  })

  it('gives an operator Install and Uninstall only', async () => {
    show(['operator'])
    expect(await screen.findByRole('link', { name: 'Install' })).toHaveAttribute(
      'href',
      '/clusters/c1/install',
    )
    expect(await screen.findAllByRole('button', { name: /^Uninstall/ })).toHaveLength(2)
    expect(screen.queryByRole('button', { name: 'Rotate token' })).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Offboard' })).not.toBeInTheDocument()
  })

  it('gives an admin every action', async () => {
    show(['admin'])
    expect(await screen.findByRole('link', { name: 'Install' })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Rotate token' })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Offboard' })).toBeInTheDocument()
  })
})

describe('Uninstall', () => {
  it.each([
    ['cascade', /deletes the objects on the cluster/i],
    ['orphan', /leaves the objects on the cluster/i],
  ])('names the %s policy and sends DELETE with If-Match', async (policy, text) => {
    show(['operator'], { policy })
    let ifMatch: string | null = null
    server.use(
      http.delete('/v1/clusters/c1/instances/cm-a', ({ request }) => {
        ifMatch = request.headers.get('If-Match')
        return HttpResponse.json(
          { id: 'op-9', state: 'RUNNING', kind: 'uninstall' },
          { status: 202 },
        )
      }),
    )
    const user = userEvent.setup()
    await user.click(await screen.findByRole('button', { name: 'Uninstall cm-a' }))
    const dialog = await screen.findByRole('dialog')
    expect(await within(dialog).findByText(text)).toBeInTheDocument()
    await user.click(within(dialog).getByRole('button', { name: 'Uninstall' }))
    expect(await screen.findByText('operation page')).toBeInTheDocument()
    expect(ifMatch).toBe('"3"')
  })

  it('goes to the waiting Operation when the answer holds the instance and the Operation', async () => {
    show(['operator'])
    server.use(
      http.delete('/v1/clusters/c1/instances/cm-a', () =>
        HttpResponse.json(
          { instance: instance('cm-a'), operation: { id: 'op-w', state: 'WAITING_APPROVAL' } },
          { status: 202 },
        ),
      ),
    )
    const user = userEvent.setup()
    await user.click(await screen.findByRole('button', { name: 'Uninstall cm-a' }))
    const dialog = await screen.findByRole('dialog')
    await within(dialog).findByText(/deletes the objects/i)
    await user.click(within(dialog).getByRole('button', { name: 'Uninstall' }))
    expect(await screen.findByText('operation page')).toBeInTheDocument()
  })

  it('says someone else changed it on a 412', async () => {
    show(['operator'])
    server.use(
      http.delete('/v1/clusters/c1/instances/cm-a', () =>
        HttpResponse.json({ title: 'x', status: 412, detail: 'rv differs' }, { status: 412 }),
      ),
    )
    const user = userEvent.setup()
    await user.click(await screen.findByRole('button', { name: 'Uninstall cm-a' }))
    const dialog = await screen.findByRole('dialog')
    await within(dialog).findByText(/deletes the objects/i)
    await user.click(within(dialog).getByRole('button', { name: 'Uninstall' }))
    expect(
      await within(dialog).findByText('Someone else changed this. Reload.'),
    ).toBeInTheDocument()
  })

  it('shows the problem detail on another error', async () => {
    show(['operator'])
    server.use(
      http.delete('/v1/clusters/c1/instances/cm-a', () =>
        HttpResponse.json({ title: 'x', status: 409, detail: 'dependents exist' }, { status: 409 }),
      ),
    )
    const user = userEvent.setup()
    await user.click(await screen.findByRole('button', { name: 'Uninstall cm-a' }))
    const dialog = await screen.findByRole('dialog')
    await within(dialog).findByText(/deletes the objects/i)
    await user.click(within(dialog).getByRole('button', { name: 'Uninstall' }))
    expect(await within(dialog).findByText('dependents exist')).toBeInTheDocument()
  })
})

describe('Offboard', () => {
  async function open(user: ReturnType<typeof userEvent.setup>) {
    await user.click(await screen.findByRole('button', { name: 'Offboard' }))
    return screen.findByRole('dialog')
  }

  it('defaults to orphan, waits for the name and sends the mode', async () => {
    show(['admin'])
    let url: URL | undefined
    let ifMatch: string | null = null
    server.use(
      http.delete('/v1/clusters/c1', ({ request }) => {
        url = new URL(request.url)
        ifMatch = request.headers.get('If-Match')
        return HttpResponse.json(
          { id: 'op-off', state: 'RUNNING', kind: 'offboard' },
          { status: 202 },
        )
      }),
    )
    const user = userEvent.setup()
    const dialog = await open(user)
    expect(within(dialog).getByRole('radio', { name: /orphan/i })).toBeChecked()
    const button = within(dialog).getByRole('button', { name: 'Offboard cluster' })
    expect(button).toBeDisabled()
    await user.type(within(dialog).getByLabelText(/to confirm/), 'c')
    expect(button).toBeDisabled()
    await user.type(within(dialog).getByLabelText(/to confirm/), '1')
    expect(button).toBeEnabled()
    await user.click(button)
    expect(await screen.findByText('operation page')).toBeInTheDocument()
    expect(url?.searchParams.get('mode')).toBe('orphan')
    expect(ifMatch).toBe('"7"')
  })

  it('sends mode uninstall when chosen', async () => {
    show(['admin'])
    let mode: string | null = null
    server.use(
      http.delete('/v1/clusters/c1', ({ request }) => {
        mode = new URL(request.url).searchParams.get('mode')
        return HttpResponse.json({ id: 'op-off', state: 'WAITING_APPROVAL' }, { status: 202 })
      }),
    )
    const user = userEvent.setup()
    const dialog = await open(user)
    await user.click(within(dialog).getByRole('radio', { name: /uninstall/i }))
    await user.type(within(dialog).getByLabelText(/to confirm/), 'c1')
    await user.click(within(dialog).getByRole('button', { name: 'Offboard cluster' }))
    await screen.findByText('operation page')
    expect(mode).toBe('uninstall')
  })

  it('says someone else changed it on a 412', async () => {
    show(['admin'])
    server.use(
      http.delete('/v1/clusters/c1', () =>
        HttpResponse.json({ title: 'x', status: 412, detail: 'rv' }, { status: 412 }),
      ),
    )
    const user = userEvent.setup()
    const dialog = await open(user)
    await user.type(within(dialog).getByLabelText(/to confirm/), 'c1')
    await user.click(within(dialog).getByRole('button', { name: 'Offboard cluster' }))
    expect(
      await within(dialog).findByText('Someone else changed this. Reload.'),
    ).toBeInTheDocument()
  })
})

describe('An adopted cluster', () => {
  const adopted = { ...cluster, origin: 'adopted' }

  it('shows the badge', async () => {
    show(['viewer'], { cluster: adopted })
    expect(await screen.findByText('Adopted')).toBeInTheDocument()
  })

  it('has Release, and no Rotate token or Offboard', async () => {
    show(['admin'], { cluster: adopted })
    expect(await screen.findByRole('button', { name: 'Release' })).toBeInTheDocument()
    expect(screen.getByRole('link', { name: 'Install' })).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Rotate token' })).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Offboard' })).not.toBeInTheDocument()
  })

  it('hides Release from an operator', async () => {
    show(['operator'], { cluster: adopted })
    await screen.findByRole('link', { name: 'Install' })
    expect(screen.queryByRole('button', { name: 'Release' })).not.toBeInTheDocument()
  })

  it('says what a release removes and keeps, and sends the mode', async () => {
    show(['admin'], { cluster: adopted })
    let url: URL | undefined
    server.use(
      http.delete('/v1/clusters/c1', ({ request }) => {
        url = new URL(request.url)
        return HttpResponse.json({ id: 'op-off', state: 'RUNNING' }, { status: 202 })
      }),
    )
    const user = userEvent.setup()
    await user.click(await screen.findByRole('button', { name: 'Release' }))
    const dialog = await screen.findByRole('dialog', { name: 'Release cluster' })
    expect(dialog).toHaveTextContent(/removes the addons .* and the ArgoCD project addons-c1/)
    expect(dialog).toHaveTextContent('The ArgoCD cluster record and its login stay as they are.')
    expect(dialog).not.toHaveTextContent(/offboard/i)
    await user.click(within(dialog).getByRole('radio', { name: /uninstall/i }))
    await user.type(within(dialog).getByLabelText(/to confirm/), 'c1')
    await user.click(within(dialog).getByRole('button', { name: 'Release cluster' }))
    expect(await screen.findByText('operation page')).toBeInTheDocument()
    expect(url?.searchParams.get('mode')).toBe('uninstall')
  })

  it('can be released while its adopt is not finished, and says so', async () => {
    show(['admin'], { cluster: { ...adopted, state: 'ONBOARDING' } })
    expect(await screen.findByText(/The adopt of this cluster is not finished/)).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Release' })).toBeEnabled()
  })
})

describe('Automatic installs that failed', () => {
  const failed = {
    ...cluster,
    auto_install_errors: [
      { addon: 'cert-manager', error: "the cluster's Kubernetes version is not known yet" },
      { addon: 'web', error: '<b>depends</b> on "dns"' },
    ],
  }

  it('lists each addon with its error, and links to its install page', async () => {
    show(['operator'], { cluster: failed })
    const alert = await screen.findByRole('alert')
    expect(alert).toHaveTextContent('These addons were not installed when the cluster became ready')
    const items = within(alert).getAllByRole('listitem')
    expect(items).toHaveLength(2)
    expect(items[0]).toHaveTextContent(
      "cert-manager: the cluster's Kubernetes version is not known yet",
    )
    expect(items[1]).toHaveTextContent('<b>depends</b> on "dns"')
    expect(within(alert).getByRole('link', { name: 'Install cert-manager' })).toHaveAttribute(
      'href',
      '/clusters/c1/install?addon=cert-manager',
    )
  })

  it('shows a viewer the errors, without a link', async () => {
    show(['viewer'], { cluster: failed })
    const alert = await screen.findByRole('alert')
    expect(alert).toHaveTextContent('cert-manager')
    expect(alert).not.toHaveTextContent('Install each one')
    expect(within(alert).queryByRole('link')).not.toBeInTheDocument()
  })

  it('shows nothing when none failed', async () => {
    show(['operator'], { cluster: { ...cluster, auto_install_errors: [] } })
    expect(await screen.findByText('Ready')).toBeInTheDocument()
    expect(screen.queryByRole('alert')).not.toBeInTheDocument()
  })
})

describe('An onboarded cluster that is ONBOARDING', () => {
  const onboarding = { ...cluster, origin: 'onboarded', state: 'ONBOARDING' }

  it('can be offboarded, and says so', async () => {
    show(['admin'], { cluster: onboarding })
    server.use(
      http.delete('/v1/clusters/c1', () =>
        HttpResponse.json({ id: 'op-off', state: 'SUCCEEDED', kind: 'offboard' }, { status: 202 }),
      ),
    )
    const user = userEvent.setup()
    expect(
      await screen.findByText(/The onboarding of this cluster is not finished/),
    ).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Release' })).not.toBeInTheDocument()
    expect(screen.queryByText(/adopt/i)).not.toBeInTheDocument()
    await user.click(screen.getByRole('button', { name: 'Offboard' }))
    const dialog = await screen.findByRole('dialog', { name: 'Offboard cluster' })
    await user.type(within(dialog).getByLabelText(/to confirm/), 'c1')
    await user.click(within(dialog).getByRole('button', { name: 'Offboard cluster' }))
    expect(await screen.findByText('operation page')).toBeInTheDocument()
  })

  it.each<Role>(['viewer', 'operator'])('has no Offboard for a %s', async (role) => {
    show([role], { cluster: onboarding })
    expect(await screen.findByText('Onboarding')).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Offboard' })).not.toBeInTheDocument()
  })
})

describe('last_error', () => {
  const note = 'token rotated; the old token Secret kube-system/x was kept'
  const withError = (last_error: string) => {
    show(['admin'])
    server.use(
      http.get('/v1/clusters/c1', () =>
        HttpResponse.json({ ...cluster, last_error }, { headers: { ETag: '"7"' } }),
      ),
    )
  }

  it('shows an error as an alert', async () => {
    withError('project: not ours')
    expect(await screen.findByRole('alert')).toHaveTextContent('project: not ours')
  })

  it('shows a note as text, not as an error', async () => {
    withError(`note: ${note}`)
    expect(await screen.findByText(note)).toBeInTheDocument()
    expect(screen.queryByRole('alert')).not.toBeInTheDocument()
  })
})

describe('Rotate token', () => {
  it('asks to confirm and sends POST with If-Match', async () => {
    show(['admin'])
    let ifMatch: string | null = null
    server.use(
      http.post('/v1/clusters/c1\\:rotate-token', ({ request }) => {
        ifMatch = request.headers.get('If-Match')
        return HttpResponse.json(cluster, { headers: { ETag: '"8"' } })
      }),
    )
    const user = userEvent.setup()
    await user.click(await screen.findByRole('button', { name: 'Rotate token' }))
    const dialog = await screen.findByRole('dialog')
    await user.click(within(dialog).getByRole('button', { name: 'Rotate' }))
    expect(await screen.findByText('Token rotated.')).toBeInTheDocument()
    expect(ifMatch).toBe('"7"')
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
  })

  it('goes to the Operation page when the answer carries an Operation', async () => {
    show(['admin'])
    server.use(
      http.post('/v1/clusters/c1\\:rotate-token', () =>
        HttpResponse.json({ operation: { id: 'op-r', state: 'RUNNING' } }),
      ),
    )
    const user = userEvent.setup()
    await user.click(await screen.findByRole('button', { name: 'Rotate token' }))
    const dialog = await screen.findByRole('dialog')
    await user.click(within(dialog).getByRole('button', { name: 'Rotate' }))
    expect(await screen.findByText('operation page')).toBeInTheDocument()
  })

  it('shows the problem detail on an error', async () => {
    show(['admin'])
    server.use(
      http.post('/v1/clusters/c1\\:rotate-token', () =>
        HttpResponse.json(
          { title: 'x', status: 502, detail: 'ArgoCD refused the token' },
          { status: 502 },
        ),
      ),
    )
    const user = userEvent.setup()
    await user.click(await screen.findByRole('button', { name: 'Rotate token' }))
    const dialog = await screen.findByRole('dialog')
    await user.click(within(dialog).getByRole('button', { name: 'Rotate' }))
    expect(await within(dialog).findByText('ArgoCD refused the token')).toBeInTheDocument()
  })
})

describe('Failed reads and the rv', () => {
  async function openUninstall(user: ReturnType<typeof userEvent.setup>) {
    await user.click(await screen.findByRole('button', { name: 'Uninstall cm-a' }))
    return screen.findByRole('dialog')
  }

  it('keeps Uninstall enabled when the addon read fails, and still sends If-Match', async () => {
    show(['operator'])
    let ifMatch: string | null = null
    server.use(
      http.get('/v1/addons/cert-manager', () =>
        HttpResponse.json({ title: 'x', status: 500, detail: 'boom' }, { status: 500 }),
      ),
      http.delete('/v1/clusters/c1/instances/cm-a', ({ request }) => {
        ifMatch = request.headers.get('If-Match')
        return HttpResponse.json({ id: 'op-9', state: 'RUNNING' }, { status: 202 })
      }),
    )
    const user = userEvent.setup()
    const dialog = await openUninstall(user)
    expect(await within(dialog).findByText(/Uninstall policy unknown/)).toBeInTheDocument()
    const button = within(dialog).getByRole('button', { name: 'Uninstall' })
    expect(button).toBeEnabled()
    await user.click(button)
    await screen.findByText('operation page')
    expect(ifMatch).toBe('"3"')
  })

  it('disables Uninstall when the instance read fails', async () => {
    show(['operator'])
    server.use(
      http.get('/v1/clusters/c1/instances/cm-a', () =>
        HttpResponse.json({ title: 'x', status: 500, detail: 'instance down' }, { status: 500 }),
      ),
    )
    const user = userEvent.setup()
    const dialog = await openUninstall(user)
    expect(await within(dialog).findByText('instance down')).toBeInTheDocument()
    expect(within(dialog).getByRole('button', { name: 'Uninstall' })).toBeDisabled()
  })

  it('disables Uninstall when the instance answer has no ETag', async () => {
    show(['operator'])
    server.use(
      http.get('/v1/clusters/c1/instances/cm-a', () => HttpResponse.json(instance('cm-a'))),
    )
    const user = userEvent.setup()
    const dialog = await openUninstall(user)
    expect(await within(dialog).findByText('Reload the page to continue.')).toBeInTheDocument()
    expect(within(dialog).getByRole('button', { name: 'Uninstall' })).toBeDisabled()
  })

  it('disables Offboard and Rotate when the cluster answer has no ETag', async () => {
    show(['admin'])
    server.use(http.get('/v1/clusters/c1', () => HttpResponse.json(cluster)))
    expect(await screen.findByText('Reload the page to continue.')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Offboard' })).toBeDisabled()
    expect(screen.getByRole('button', { name: 'Rotate token' })).toBeDisabled()
  })

  it.each(['offboard', 'rotate'])(
    'sends the ETag seen when the %s dialog opened',
    async (which) => {
      show(['admin'])
      const seen: (string | null)[] = []
      server.use(
        http.delete('/v1/clusters/c1', ({ request }) => {
          seen.push(request.headers.get('If-Match'))
          return HttpResponse.json({ id: 'op-off', state: 'RUNNING' }, { status: 202 })
        }),
        http.post('/v1/clusters/c1\\:rotate-token', ({ request }) => {
          seen.push(request.headers.get('If-Match'))
          return HttpResponse.json(cluster)
        }),
      )
      const user = userEvent.setup()
      await user.click(
        await screen.findByRole('button', {
          name: which === 'offboard' ? 'Offboard' : 'Rotate token',
        }),
      )
      const dialog = await screen.findByRole('dialog')
      // The cluster changes while the dialog is open.
      let refetched = false
      server.use(
        http.get('/v1/clusters/c1', () => {
          refetched = true
          return HttpResponse.json(cluster, { headers: { ETag: '"9"' } })
        }),
      )
      window.dispatchEvent(new Event('visibilitychange'))
      await waitFor(() => expect(refetched).toBe(true))
      if (which === 'offboard') {
        await user.type(within(dialog).getByLabelText(/to confirm/), 'c1')
        await user.click(within(dialog).getByRole('button', { name: 'Offboard cluster' }))
      } else {
        await user.click(within(dialog).getByRole('button', { name: 'Rotate' }))
      }
      await waitFor(() => expect(seen).toHaveLength(1))
      expect(seen[0]).toBe('"7"')
    },
  )
})

const KUBECONFIG = JSON.stringify({
  'current-context': 'a',
  contexts: [{ name: 'a', context: { cluster: 'a', user: 'admin' } }],
  clusters: [
    {
      name: 'a',
      cluster: {
        server: 'https://new.example.com:6443',
        'certificate-authority-data': btoa('PEM-NEW'),
      },
    },
  ],
  users: [{ name: 'admin', user: { token: 'MARK-TOKEN' } }],
})

type Json = Record<string, unknown>
type Sent = { method: string; path: string; ifMatch: string | null; body: Json }

// record answers the login calls and keeps what the page sent.
function record(answer?: () => Response) {
  const sent: Sent[] = []
  const handle = async ({ request }: { request: Request }) => {
    const raw = await request.text()
    sent.push({
      method: request.method,
      path: new URL(request.url).pathname,
      ifMatch: request.headers.get('If-Match'),
      body: (raw === '' ? null : JSON.parse(raw)) as Json,
    })
    if (answer) return answer()
    return request.method === 'PATCH'
      ? HttpResponse.json({ cluster, operation: { id: 'op-ep', state: 'SUCCEEDED' } })
      : HttpResponse.json(cluster, { headers: { ETag: '"8"' } })
  }
  server.use(
    http.post('/v1/clusters/c1\\:rotate-token', handle),
    http.patch('/v1/clusters/c1/argocd-endpoint', handle),
    http.put('/v1/clusters/c1/argocd-auth', handle),
  )
  return sent
}

const withLogin = (auth_strategy: string, argocd_endpoint: Json = {}) => ({
  ...cluster,
  origin: 'onboarded',
  auth_strategy,
  argocd_endpoint: { server: 'https://old.example.com', ...argocd_endpoint },
})

async function openDialog(button: string) {
  const user = userEvent.setup()
  await user.click(await screen.findByRole('button', { name: button }))
  const dialog = within(await screen.findByRole('dialog'))
  const paste = async (label: string, text: string) => {
    await user.click(dialog.getByLabelText(label))
    await user.paste(text)
  }
  const click = (name: string) => user.click(dialog.getByRole('button', { name }))
  return { user, dialog, paste, click }
}

describe('Rotate token with a pasted kubeconfig', () => {
  it('sends no body without one', async () => {
    show(['admin'], { cluster: withLogin('serviceaccount-token') })
    const sent = record()
    const t = await openDialog('Rotate token')
    await t.click('Rotate')
    await screen.findByText('Token rotated.')
    expect(sent[0]!.body).toBeNull()
  })

  it('sends it, and keeps it in no cache', async () => {
    const { client } = show(['admin'], { cluster: withLogin('serviceaccount-token') })
    const sent = record()
    const t = await openDialog('Rotate token')
    await t.paste('Kubeconfig', KUBECONFIG)
    await t.click('Rotate')
    await screen.findByText('Token rotated.')
    const { access } = sent[0]!.body as { access: { kubeconfig: string } }
    expect(sent[0]!.body).toEqual({ access })
    expect(atob(access.kubeconfig)).toContain('MARK-TOKEN')
    const states = client
      .getMutationCache()
      .getAll()
      .map((m) => m.state)
    expect(JSON.stringify(states)).not.toContain(access.kubeconfig)
  })

  it('does not send a kubeconfig that it cannot use', async () => {
    show(['admin'], { cluster: withLogin('serviceaccount-token') })
    const t = await openDialog('Rotate token')
    await t.paste('Kubeconfig', 'nonsense')
    expect(t.dialog.getByRole('button', { name: 'Rotate' })).toBeDisabled()
  })
})

describe('Change address', () => {
  it('sends only what changed, and opens the Operation', async () => {
    show(['admin'], {
      cluster: withLogin('serviceaccount-token', { server_name: 'keep', ca_data: btoa('PEM') }),
    })
    const sent = record()
    const t = await openDialog('Change address')
    const box = t.dialog.getByLabelText('Server for ArgoCD')
    expect(box).toHaveValue('https://old.example.com')
    expect(t.dialog.getByLabelText('CA certificate (PEM)')).toHaveValue('PEM')
    await t.user.clear(box)
    await t.user.type(box, 'https://moved.example.com')
    await t.click('Change address')
    await screen.findByText('operation page')
    expect(sent).toEqual([
      {
        method: 'PATCH',
        path: '/v1/clusters/c1/argocd-endpoint',
        ifMatch: '"7"',
        body: { argocd_endpoint: { server: 'https://moved.example.com' } },
      },
    ])
  })

  it('fills the fields from a pasted kubeconfig, and clears the CA ref', async () => {
    show(['admin'], {
      cluster: withLogin('serviceaccount-token', { ca_ref: 'k8s-secret://n/ca/ca.crt' }),
    })
    const sent = record()
    const t = await openDialog('Change address')
    expect(t.dialog.getByLabelText('CA ref')).toHaveValue('k8s-secret://n/ca/ca.crt')
    await t.paste('Kubeconfig', KUBECONFIG)
    expect(t.dialog.getByLabelText('CA ref')).toHaveValue('')
    await t.click('Change address')
    await screen.findByText('operation page')
    const { access } = sent[0]!.body as { access: { kubeconfig: string } }
    expect(sent[0]!.body).toEqual({
      argocd_endpoint: {
        server: 'https://new.example.com:6443',
        ca_data: btoa('PEM-NEW'),
        ca_ref: '',
      },
      access,
    })
    expect(atob(access.kubeconfig)).toContain('MARK-TOKEN')
  })

  it('clears the CA when a CA ref takes its place', async () => {
    show(['admin'], { cluster: withLogin('exec', { ca_data: btoa('PEM') }) })
    const sent = record()
    const t = await openDialog('Change address')
    expect(t.dialog.queryByLabelText('Kubeconfig')).not.toBeInTheDocument()
    await t.user.type(t.dialog.getByLabelText('CA ref'), 'k8s-secret://n/ca/ca.crt')
    await t.click('Change address')
    await screen.findByText('operation page')
    expect(sent[0]!.body).toEqual({
      argocd_endpoint: { ca_data: '', ca_ref: 'k8s-secret://n/ca/ca.crt' },
    })
  })

  it('sends a token, or a certificate and key, for these logins', async () => {
    show(['admin'], { cluster: withLogin('provided-token') })
    const sent = record()
    const t = await openDialog('Change address')
    await t.user.type(t.dialog.getByLabelText('Token'), 'PASTED')
    await t.click('Change address')
    await screen.findByText('operation page')
    expect(sent[0]!.body).toEqual({ argocd_endpoint: {}, material: { token: 'PASTED' } })
  })

  it('asks a client-cert cluster for its certificate only when it has no ref', async () => {
    show(['admin'], { cluster: withLogin('client-cert', { client_cert_ref: 'k8s-secret://a/b' }) })
    const t = await openDialog('Change address')
    expect(t.dialog.queryByLabelText('Client certificate (PEM)')).not.toBeInTheDocument()
  })

  it('says so when nothing changed', async () => {
    show(['admin'], { cluster: withLogin('exec') })
    const t = await openDialog('Change address')
    expect(t.dialog.getByText(/Nothing changed yet/)).toBeInTheDocument()
  })

  it('names refs when the server refuses pasted login text', async () => {
    show(['admin'], { cluster: withLogin('serviceaccount-token') })
    record(() =>
      HttpResponse.json(
        {
          title: 'x',
          status: 422,
          detail: 'a gated endpoint change needs a login built from refs',
        },
        { status: 422 },
      ),
    )
    const t = await openDialog('Change address')
    await t.paste('Kubeconfig', KUBECONFIG)
    await t.click('Change address')
    expect(await t.dialog.findByText(/needs a login built from refs/)).toBeInTheDocument()
    expect(
      t.dialog.getByText('Use refs when an approval rule holds this change.'),
    ).toBeInTheDocument()
  })
})

describe('Change login', () => {
  it('replaces a token ref with a pasted token', async () => {
    show(['admin'], { cluster: withLogin('provided-token') })
    const sent = record()
    const t = await openDialog('Change login')
    expect(t.dialog.getByRole('button', { name: 'Change login' })).toBeDisabled()
    await t.user.type(t.dialog.getByLabelText('Token'), ' PASTED ')
    await t.click('Change login')
    await screen.findByText('Login changed.')
    expect(sent).toEqual([
      {
        method: 'PUT',
        path: '/v1/clusters/c1/argocd-auth',
        ifMatch: '"7"',
        body: { config: {}, material: { token: 'PASTED' } },
      },
    ])
  })

  it('sends a token ref', async () => {
    show(['admin'], { cluster: withLogin('provided-token') })
    const sent = record()
    const t = await openDialog('Change login')
    await t.user.type(t.dialog.getByLabelText('Token ref'), 'k8s-secret://a/b/c')
    await t.click('Change login')
    await screen.findByText('Login changed.')
    expect(sent[0]!.body).toEqual({ config: { token_ref: 'k8s-secret://a/b/c' } })
  })

  it('refuses a token and a ref together', async () => {
    show(['admin'], { cluster: withLogin('provided-token') })
    const t = await openDialog('Change login')
    await t.user.type(t.dialog.getByLabelText('Token'), 'x')
    await t.user.type(t.dialog.getByLabelText('Token ref'), 'k8s-secret://a/b/c')
    expect(t.dialog.getByText('Use the pasted text or the ref, not both.')).toBeInTheDocument()
    expect(t.dialog.getByRole('button', { name: 'Change login' })).toBeDisabled()
  })

  const material = { cert_data: btoa('CERT'), key_data: btoa('KEY') }

  it('sends a certificate and key', async () => {
    show(['admin'], { cluster: withLogin('client-cert') })
    const sent = record()
    const t = await openDialog('Change login')
    await t.paste('Client certificate (PEM)', 'CERT')
    expect(t.dialog.getByRole('button', { name: 'Change login' })).toBeDisabled()
    await t.paste('Client key (PEM)', 'KEY')
    await t.click('Change login')
    await screen.findByText('Login changed.')
    expect(sent[0]).toMatchObject({ method: 'PUT', body: { material } })
    expect(sent[0]!.body).toEqual({ material })
  })

  it('clears the client cert ref in the same call', async () => {
    show(['admin'], { cluster: withLogin('client-cert', { client_cert_ref: 'k8s-secret://a/b' }) })
    const sent = record()
    const t = await openDialog('Change login')
    await t.paste('Client certificate (PEM)', 'CERT')
    await t.paste('Client key (PEM)', 'KEY')
    await t.click('Change login')
    await screen.findByText('operation page')
    expect(sent).toHaveLength(1)
    expect(sent[0]).toEqual({
      method: 'PATCH',
      path: '/v1/clusters/c1/argocd-endpoint',
      ifMatch: '"7"',
      body: { argocd_endpoint: { client_cert_ref: '' }, material },
    })
  })
})

describe('Who can change the address and the login', () => {
  const gone = (name: string) =>
    expect(screen.queryByRole('button', { name })).not.toBeInTheDocument()

  it.each([
    ['an operator', ['operator'], {}],
    ['an adopted cluster', ['admin'], { origin: 'adopted' }],
    ['a cluster that is not READY', ['admin'], { state: 'ONBOARDING' }],
  ] as [string, Role[], Json][])('hides both for %s', async (_n, roles, patch) => {
    show(roles, { cluster: { ...withLogin('provided-token'), ...patch } })
    await screen.findByRole('heading', { name: 'c1' })
    await screen.findByRole('link', { name: 'Install' })
    gone('Change address')
    gone('Change login')
  })

  it.each(['serviceaccount-token', 'exec'])('has no Change login for %s', async (strategy) => {
    show(['admin'], { cluster: withLogin(strategy) })
    await screen.findByRole('button', { name: 'Change address' })
    gone('Change login')
  })
})

describe('What an offboard leaves on the cluster', () => {
  it('warns about the ServiceAccount and links to the cleanup', async () => {
    show(['admin'], { cluster: withLogin('serviceaccount-token') })
    const t = await openDialog('Offboard')
    expect(t.dialog.getByText(/its token keep working|token keeps working/)).toBeInTheDocument()
    expect(t.dialog.getByText(/cluster-admin, unless you chose another role/)).toBeInTheDocument()
    expect(t.dialog.getByRole('link', { name: /remove them/ })).toHaveAttribute(
      'href',
      'https://github.com/zufardhiyaulhaq/runtime-manager/blob/main/docs/concepts/clusters.md#the-serviceaccount-on-the-cluster',
    )
  })

  it.each([
    ['provided-token', 'onboarded', 'Offboard'],
    ['serviceaccount-token', 'adopted', 'Release'],
  ])('does not warn for %s, %s', async (strategy, origin, button) => {
    show(['admin'], { cluster: { ...withLogin(strategy), origin } })
    const t = await openDialog(button)
    expect(t.dialog.queryByRole('link', { name: /remove them/ })).not.toBeInTheDocument()
  })
})

// A 502 can come after the server saved a part of the change. The row then has
// a new version, and it was this call that made it.
describe('A second try after a 502', () => {
  it.each(['Rotate token', 'Change address'])('%s uses the new version', async (button) => {
    show(['admin'], { cluster: withLogin('serviceaccount-token') })
    let etag = '"7"'
    let calls = 0
    const sent = record(() => {
      calls++
      if (calls === 1) {
        etag = '"8"'
        return HttpResponse.json(
          { title: 'x', status: 502, detail: 'old tokens were not deleted' },
          { status: 502 },
        )
      }
      return HttpResponse.json(
        button === 'Rotate token' ? cluster : { cluster, operation: { id: 'op-2' } },
      )
    })
    server.use(
      http.get('/v1/clusters/c1', () =>
        HttpResponse.json(withLogin('serviceaccount-token'), { headers: { ETag: etag } }),
      ),
    )
    const t = await openDialog(button)
    await t.paste('Kubeconfig', KUBECONFIG)
    const confirm = button === 'Rotate token' ? 'Rotate' : button
    await t.click(confirm)
    expect(await t.dialog.findByText('old tokens were not deleted')).toBeInTheDocument()
    expect(t.dialog.getByLabelText('Kubeconfig')).toHaveValue(KUBECONFIG)
    await waitFor(() => expect(t.dialog.getByRole('button', { name: confirm })).toBeEnabled())
    await t.click(confirm)
    await screen.findByText(button === 'Rotate token' ? 'Token rotated.' : 'operation page')
    expect(sent.map((s) => s.ifMatch)).toEqual(['"7"', '"8"'])
  })

  it('keeps the version after any other error', async () => {
    show(['admin'], { cluster: withLogin('serviceaccount-token') })
    let etag = '"7"'
    const sent = record(() => {
      etag = '"9"'
      return HttpResponse.json({ title: 'x', status: 422, detail: 'refused' }, { status: 422 })
    })
    server.use(
      http.get('/v1/clusters/c1', () =>
        HttpResponse.json(withLogin('serviceaccount-token'), { headers: { ETag: etag } }),
      ),
    )
    const t = await openDialog('Rotate token')
    await t.click('Rotate')
    await t.dialog.findByText('refused')
    await t.click('Rotate')
    await waitFor(() => expect(sent).toHaveLength(2))
    expect(sent.map((s) => s.ifMatch)).toEqual(['"7"', '"7"'])
  })
})

describe('A cluster of an inventory', () => {
  const of = (inventory: string) => ({ ...withLogin('serviceaccount-token'), inventory })

  it.each(['Rotate token', 'Change address'])('needs no kubeconfig for %s', async (action) => {
    show(['admin'], { cluster: of('cmdb') })
    const t = await openDialog(action)
    expect(t.dialog.getByText(/Leave it empty to get it from cmdb/)).toBeInTheDocument()
  })

  it.each(['Rotate token', 'Change address'])('says when %s needs one', async (action) => {
    show(['admin'], { cluster: of('builtin') })
    const t = await openDialog(action)
    expect(
      t.dialog.getByText(/Needed when the cluster was onboarded with a pasted kubeconfig/),
    ).toBeInTheDocument()
  })

  it('says what an offboard does with the ServiceAccount', async () => {
    show(['admin'], { cluster: of('cmdb') })
    const user = userEvent.setup()
    await user.click(await screen.findByRole('button', { name: 'Offboard' }))
    const dialog = await screen.findByRole('dialog', { name: 'Offboard cluster' })
    expect(dialog).toHaveTextContent(/asks cmdb for a kubeconfig/)
    expect(dialog).toHaveTextContent(
      /When cmdb has none or does not answer, the ServiceAccount stays/,
    )
    expect(dialog).not.toHaveTextContent(/onboarded with a pasted kubeconfig/)
    expect(within(dialog).getByRole('link', { name: 'How to remove them' })).toBeInTheDocument()
  })
})
