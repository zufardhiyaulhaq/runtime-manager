import { screen, within } from '@testing-library/react'
import { http, HttpResponse } from 'msw'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { App } from './app'
import { redirectToLogin } from './api/redirect'
import { server } from './test/msw'
import { renderWithProviders, useUser } from './test/utils'

vi.mock('./api/redirect', async (original) => ({
  ...(await original<typeof import('./api/redirect')>()),
  redirectToLogin: vi.fn(),
  openLoginPage: vi.fn(),
}))

function setMeta(content: string | null) {
  document.head.querySelector('meta[name="rm-config"]')?.remove()
  if (content === null) return
  const m = document.createElement('meta')
  m.name = 'rm-config'
  m.content = content
  document.head.appendChild(m)
}

function overviewData() {
  server.use(
    http.get('/v1/summary', () =>
      HttpResponse.json({
        clusters: {},
        instances: {},
        operations: { running: 0, waiting_approval: 0, failed_24h: 0 },
      }),
    ),
    http.get('/v1/operations', () => HttpResponse.json({ items: [], next_cursor: '' })),
    http.get('/v1/audit', () => HttpResponse.json({ items: [], next_cursor: '' })),
  )
}

afterEach(() => setMeta(null))

describe('App shell', () => {
  it('renders the brand, the main navigation and a main area', async () => {
    useUser(['viewer'])
    overviewData()
    renderWithProviders(<App />)
    const nav = await screen.findByRole('navigation', { name: 'Main' })
    expect(within(nav).getByRole('link', { name: 'Overview' })).toBeInTheDocument()
    expect(screen.getAllByText('runtime-manager').length).toBeGreaterThan(0)
    expect(screen.getByRole('main')).toBeInTheDocument()
    expect(await screen.findByRole('heading', { name: 'Overview' })).toBeInTheDocument()
  })

  it('shows the version from the page config in the footer', async () => {
    setMeta('{"login":true,"version":"v1.2.3"}')
    useUser(['viewer'])
    overviewData()
    renderWithProviders(<App />)
    expect(await screen.findByText('v1.2.3')).toBeInTheDocument()
  })

  it('says browser login is off on a 401 when the server has no login', async () => {
    setMeta('{"login":false,"version":"v1"}')
    server.use(
      http.get('/v1/me', () =>
        HttpResponse.json({ title: 'Unauthorized', status: 401 }, { status: 401 }),
      ),
    )
    renderWithProviders(<App />)
    expect(
      await screen.findByText('Browser login is not configured on this server'),
    ).toBeInTheDocument()
  })

  it('waits for the redirect on a 401 when the server has a login', async () => {
    setMeta('{"login":true,"version":"v1"}')
    server.use(
      http.get('/v1/me', () =>
        HttpResponse.json({ title: 'Unauthorized', status: 401 }, { status: 401 }),
      ),
    )
    renderWithProviders(<App />)
    expect(await screen.findByText(/Taking you to sign in/)).toBeInTheDocument()
    expect(redirectToLogin).toHaveBeenCalled()
  })

  it('waits for the login page on a 401 when only a token works', async () => {
    setMeta('{"login":false,"token_login":true,"version":"v1"}')
    server.use(
      http.get('/v1/me', () =>
        HttpResponse.json({ title: 'Unauthorized', status: 401 }, { status: 401 }),
      ),
    )
    renderWithProviders(<App />)
    expect(await screen.findByText(/Taking you to sign in/)).toBeInTheDocument()
  })

  it('shows the login page at /login and no navigation', async () => {
    setMeta('{"login":false,"token_login":true,"version":"v1"}')
    renderWithProviders(<App />, '/login')
    expect(await screen.findByLabelText('Token')).toBeInTheDocument()
    expect(screen.queryByRole('navigation', { name: 'Main' })).not.toBeInTheDocument()
  })

  it('says login is off at /login when the server has no login', async () => {
    setMeta('{"login":false,"token_login":false,"version":"v1"}')
    renderWithProviders(<App />, '/login')
    expect(
      await screen.findByText('Browser login is not configured on this server'),
    ).toBeInTheDocument()
  })

  it('shows a Retry button when the server cannot be reached', async () => {
    server.use(http.get('/v1/me', () => HttpResponse.error()))
    renderWithProviders(<App />)
    expect(await screen.findByRole('button', { name: 'Retry' })).toBeInTheDocument()
  })
})

describe('hostile config', () => {
  it('keeps hostile text as plain text', async () => {
    setMeta(JSON.stringify({ login: true, version: '"><script>x</script>' }))
    useUser(['viewer'])
    overviewData()
    renderWithProviders(<App />)
    expect(await screen.findByText('"><script>x</script>')).toBeInTheDocument()
    expect(document.querySelector('script')).toBeNull()
  })
})
