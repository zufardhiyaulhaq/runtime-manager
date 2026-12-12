import { screen } from '@testing-library/react'
import { http, HttpResponse } from 'msw'
import { describe, expect, it, vi } from 'vitest'
import { server } from './test/msw'
import { renderWithProviders, useUser } from './test/utils'
import { AppRoutes } from './routes'

vi.mock('./api/redirect', () => ({ redirectToLogin: vi.fn(), openLoginPage: vi.fn() }))

const empty = () => HttpResponse.json({ items: [], next_cursor: '' })

describe('routes', () => {
  it('viewer deep links: install says the role does not allow it', async () => {
    useUser(['viewer'])
    renderWithProviders(<AppRoutes />, '/clusters/c/install')
    expect(await screen.findByText('Your role does not allow this.')).toBeInTheDocument()
  })

  it('viewer deep links: admin pages open read-only', async () => {
    useUser(['viewer'])
    renderWithProviders(<AppRoutes />, '/admin/addons')
    expect(await screen.findByText('Read only')).toBeInTheDocument()
  })

  it('an operator can open install', async () => {
    useUser(['operator'])
    renderWithProviders(<AppRoutes />, '/clusters/c/install')
    expect(await screen.findByRole('heading', { name: 'Install' })).toBeInTheDocument()
    expect(screen.queryByText('Your role does not allow this.')).not.toBeInTheDocument()
  })

  it('a user with no role sees the message on every page', async () => {
    useUser([])
    server.use(
      http.get('/v1/summary', () => HttpResponse.json({})),
      http.get('/v1/operations', empty),
      http.get('/v1/audit', empty),
    )
    renderWithProviders(<AppRoutes />, '/')
    expect(await screen.findByText('Your role does not allow this.')).toBeInTheDocument()
  })

  it.each(['/clusters', '/clusters/c', '/clusters/c/instances/n', '/operations', '/operations/1'])(
    'opens %s',
    async (path) => {
      useUser(['viewer'])
      renderWithProviders(<AppRoutes />, path)
      expect(await screen.findByRole('heading', { level: 1 })).toBeInTheDocument()
    },
  )

  it.each(['/admin/addons/x', '/admin/argocd', '/admin/sources'])('opens %s', async (path) => {
    useUser(['admin'])
    renderWithProviders(<AppRoutes />, path)
    expect(await screen.findByRole('heading', { level: 1 })).toBeInTheDocument()
    expect(screen.queryByText('Read only')).not.toBeInTheDocument()
  })

  it('unknown path shows not found', async () => {
    useUser(['viewer'])
    renderWithProviders(<AppRoutes />, '/no/such/page')
    expect(await screen.findByRole('heading', { name: 'Page not found' })).toBeInTheDocument()
    expect(screen.getByRole('link', { name: 'Go to Overview' })).toHaveAttribute('href', '/')
  })
})
