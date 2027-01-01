import { screen } from '@testing-library/react'
import { http, HttpResponse } from 'msw'
import { describe, expect, it, vi } from 'vitest'
import { server } from './test/msw'
import { renderWithProviders } from './test/utils'
import { AppRoutes } from './routes'

vi.mock('./api/redirect', () => ({ redirectToLogin: vi.fn(), openLoginPage: vi.fn() }))

// Each page loads its own code first, and that is slow on a busy machine.
const LOADS = { timeout: 4000 }

const empty = () => HttpResponse.json({ items: [], next_cursor: '' })

describe('routes', () => {
  it.each([
    ['/clusters/c/install', 'Install'],
    ['/admin/addons', 'Catalog'],
    ['/admin/adopt', 'Adopt clusters'],
  ])('opens %s', async (path, title) => {
    server.use(
      http.get('/v1/addons', empty),
      http.get('/v1/catalog-sources', () => HttpResponse.json({ items: [] })),
      http.get('/v1/argocd-instances', empty),
    )
    renderWithProviders(<AppRoutes />, path)
    expect(await screen.findByRole('heading', { level: 1, name: title }, LOADS)).toBeInTheDocument()
  })

  it.each(['/clusters', '/clusters/c', '/clusters/c/instances/n', '/operations', '/operations/1'])(
    'opens %s',
    async (path) => {
      renderWithProviders(<AppRoutes />, path)
      expect(await screen.findByRole('heading', { level: 1 }, LOADS)).toBeInTheDocument()
    },
  )

  it.each(['/admin/addons/x', '/admin/argocd', '/admin/sources', '/admin/events'])(
    'opens %s',
    async (path) => {
      server.use(
        http.get('/v1/addons/x', () =>
          HttpResponse.json({ name: 'x' }, { headers: { ETag: '"1"' } }),
        ),
        http.get('/v1/addons/x/versions', empty),
        http.get('/v1/addons/x/overlays', empty),
        http.get('/v1/catalog-sources', () => HttpResponse.json({ items: [] })),
        http.get('/v1/inventories', () => HttpResponse.json({ items: [] })),
        http.get('/v1/event-sinks', () => HttpResponse.json({ items: [] })),
        http.get('/v1/argocd-instances', empty),
      )
      renderWithProviders(<AppRoutes />, path)
      expect(await screen.findByRole('heading', { level: 1 }, LOADS)).toBeInTheDocument()
    },
  )

  it('unknown path shows not found', async () => {
    renderWithProviders(<AppRoutes />, '/no/such/page')
    expect(await screen.findByRole('heading', { name: 'Page not found' })).toBeInTheDocument()
    expect(screen.getByRole('link', { name: 'Go to Overview' })).toHaveAttribute('href', '/')
  })
})
