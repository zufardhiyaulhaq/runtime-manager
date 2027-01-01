import { screen, waitFor, within } from '@testing-library/react'
import { http, HttpResponse } from 'msw'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { App } from './app'
import { getCsrfToken } from './api/csrf'
import { redirectToLogin } from './api/redirect'
import { server } from './test/msw'
import { loggedIn, renderWithProviders } from './test/utils'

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
    loggedIn()
    overviewData()
    renderWithProviders(<App />)
    const nav = await screen.findByRole('navigation', { name: 'Main' })
    expect(within(nav).getByRole('link', { name: 'Overview' })).toBeInTheDocument()
    expect(screen.getAllByText('runtime-manager').length).toBeGreaterThan(0)
    expect(screen.getByRole('main')).toBeInTheDocument()
    expect(await screen.findByRole('heading', { name: 'Overview' })).toBeInTheDocument()
  })

  it('shows the version from the page config in the footer', async () => {
    setMeta('{"version":"v1.2.3"}')
    loggedIn()
    overviewData()
    renderWithProviders(<App />)
    expect(await screen.findByText('v1.2.3')).toBeInTheDocument()
  })

  it('goes to the login page on a 401, and shows no page', async () => {
    server.use(
      http.get('/v1/me', () =>
        HttpResponse.json({ title: 'Unauthorized', status: 401 }, { status: 401 }),
      ),
    )
    renderWithProviders(<App />)
    expect(await screen.findByText('Taking you to the login page…')).toBeInTheDocument()
    expect(redirectToLogin).toHaveBeenCalledWith('/')
    expect(screen.queryByRole('navigation', { name: 'Main' })).not.toBeInTheDocument()
  })

  // A page can send a change, and a change needs the CSRF token.
  it('opens no page before the CSRF token is in memory', async () => {
    let answer = () => {}
    let asked = false
    const tokens: (string | null)[] = []
    overviewData()
    server.use(
      http.get('/v1/me', async () => {
        asked = true
        await new Promise<void>((done) => (answer = done))
        return HttpResponse.json({ csrf_token: 'csrf-test' })
      }),
      // The Overview page reads this when it opens.
      http.get('/v1/summary', () => {
        tokens.push(getCsrfToken())
        return HttpResponse.json({})
      }),
    )
    renderWithProviders(<App />)
    await waitFor(() => expect(asked).toBe(true))
    expect(screen.queryByRole('main')).not.toBeInTheDocument()
    expect(tokens).toEqual([])
    answer()
    expect(await screen.findByRole('heading', { name: 'Overview' })).toBeInTheDocument()
    await waitFor(() => expect(tokens).toEqual(['csrf-test']))
  })

  it('shows the login page at /login and no navigation', async () => {
    renderWithProviders(<App />, '/login')
    expect(await screen.findByLabelText('Token')).toBeInTheDocument()
    expect(screen.queryByRole('navigation', { name: 'Main' })).not.toBeInTheDocument()
  })

  it('shows a Retry button when the server cannot be reached', async () => {
    server.use(http.get('/v1/me', () => HttpResponse.error()))
    renderWithProviders(<App />)
    expect(await screen.findByRole('button', { name: 'Retry' })).toBeInTheDocument()
  })
})

describe('hostile config', () => {
  it('keeps hostile text as plain text', async () => {
    setMeta(JSON.stringify({ version: '"><script>x</script>' }))
    loggedIn()
    overviewData()
    renderWithProviders(<App />)
    expect(await screen.findByText('"><script>x</script>')).toBeInTheDocument()
    expect(document.querySelector('script')).toBeNull()
  })
})
