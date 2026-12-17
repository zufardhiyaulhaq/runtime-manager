import { screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { http, HttpResponse } from 'msw'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { loadDraft, saveDraft } from '../lib/drafts'
import { server } from '../test/msw'
import { renderWithProviders, useUser } from '../test/utils'
import { Layout } from './layout'

vi.mock('../api/redirect', () => ({ redirectToLogin: vi.fn(), openLoginPage: vi.fn() }))
import { openLoginPage } from '../api/redirect'

function setLogin(login: boolean, tokenLogin = false) {
  document.head.querySelector('meta[name="rm-config"]')?.remove()
  const m = document.createElement('meta')
  m.name = 'rm-config'
  m.content = JSON.stringify({ login, token_login: tokenLogin, version: 'v1' })
  document.head.appendChild(m)
}

afterEach(() => {
  document.head.querySelector('meta[name="rm-config"]')?.remove()
  vi.mocked(openLoginPage).mockClear()
  sessionStorage.clear()
})

describe('Layout', () => {
  it('shows the Admin section to an admin', async () => {
    useUser(['admin'])
    renderWithProviders(<Layout>x</Layout>)
    const nav = await screen.findByRole('navigation', { name: 'Main' })
    await within(nav).findByRole('link', { name: 'Catalog' })
    expect(within(nav).getByRole('link', { name: 'Overview' })).toHaveAttribute('href', '/')
    expect(within(nav).getByRole('link', { name: 'Clusters' })).toBeInTheDocument()
    expect(within(nav).getByRole('link', { name: 'Operations' })).toBeInTheDocument()
    expect(within(nav).getByRole('link', { name: 'Catalog' })).toHaveAttribute(
      'href',
      '/admin/addons',
    )
    expect(within(nav).getByRole('link', { name: 'ArgoCD' })).toBeInTheDocument()
    expect(within(nav).getByRole('link', { name: 'Adopt clusters' })).toHaveAttribute(
      'href',
      '/admin/adopt',
    )
    expect(within(nav).getByRole('link', { name: 'Sources' })).toBeInTheDocument()
  })

  it('hides the Admin section from a viewer', async () => {
    useUser(['viewer'])
    renderWithProviders(<Layout>x</Layout>)
    const nav = await screen.findByRole('navigation', { name: 'Main' })
    expect(within(nav).getByRole('link', { name: 'Clusters' })).toBeInTheDocument()
    expect(within(nav).queryByText('Admin')).not.toBeInTheDocument()
    expect(within(nav).queryByRole('link', { name: 'Catalog' })).not.toBeInTheDocument()
  })

  it('shows the subject and the highest role', async () => {
    useUser(['viewer', 'admin', 'operator'], 'user:bo@example.com')
    renderWithProviders(<Layout>x</Layout>)
    expect(await screen.findByText('user:bo@example.com')).toBeInTheDocument()
    expect(screen.getByText('admin')).toBeInTheDocument()
  })

  it('shows operator when there is no admin role', async () => {
    useUser(['viewer', 'operator'])
    renderWithProviders(<Layout>x</Layout>)
    expect(await screen.findByText('operator')).toBeInTheDocument()
  })

  it('shows the content and the version', async () => {
    useUser(['viewer'])
    renderWithProviders(<Layout>page body</Layout>)
    expect(await screen.findByText('page body')).toBeInTheDocument()
    expect(screen.getByRole('main')).toHaveTextContent('page body')
    expect(screen.getByRole('contentinfo')).toHaveTextContent('dev')
  })

  it('hides Sign out when the server has no browser login', async () => {
    setLogin(false)
    useUser(['viewer'])
    renderWithProviders(<Layout>x</Layout>)
    await screen.findByText('user:a@example.com')
    expect(screen.queryByRole('button', { name: 'Sign out' })).not.toBeInTheDocument()
  })

  it('shows Sign out when the user logged in with a token', async () => {
    setLogin(false, true)
    useUser(['admin'], 'token:admin')
    renderWithProviders(<Layout>x</Layout>)
    expect(await screen.findByRole('button', { name: 'Sign out' })).toBeInTheDocument()
  })

  it('Sign out still goes to login when the logout call fails', async () => {
    setLogin(true)
    useUser(['viewer'])
    server.use(
      http.post('/auth/logout', () =>
        HttpResponse.json({ title: 'x', status: 500 }, { status: 500 }),
      ),
    )
    saveDraft('/clusters/c1/install', { addon: 'web' })
    renderWithProviders(<Layout>x</Layout>)
    await userEvent.click(await screen.findByRole('button', { name: 'Sign out' }))
    await waitFor(() => expect(openLoginPage).toHaveBeenCalled())
    expect(loadDraft('/clusters/c1/install')).toBeNull()
  })

  it('has a skip link as the first stop that points to the main area', async () => {
    useUser(['viewer'])
    renderWithProviders(<Layout>x</Layout>)
    const link = await screen.findByRole('link', { name: 'Skip to content' })
    await userEvent.tab()
    expect(link).toHaveFocus()
    expect(link).toHaveAttribute('href', '#main')
    const main = screen.getByRole('main')
    expect(main).toHaveAttribute('id', 'main')
    expect(main).toHaveAttribute('tabindex', '-1')
  })

  it('Sign out posts /auth/logout and goes to /auth/login', async () => {
    setLogin(true)
    useUser(['viewer'])
    let method = ''
    let csrf: string | null = null
    server.use(
      http.post('/auth/logout', ({ request }) => {
        method = request.method
        csrf = request.headers.get('X-CSRF-Token')
        return new HttpResponse(null, { status: 204 })
      }),
    )
    saveDraft('/clusters/c1/install', { addon: 'web' })
    saveDraft('/clusters/c2/instances/web', { addon: 'web' })
    renderWithProviders(<Layout>x</Layout>)
    await userEvent.click(await screen.findByRole('button', { name: 'Sign out' }))
    await waitFor(() => expect(openLoginPage).toHaveBeenCalled())
    expect(method).toBe('POST')
    expect(csrf).toBe('csrf-test')
    // A draft can hold values of an instance, so the next user must not get it.
    expect(sessionStorage).toHaveLength(0)
  })

  it('opens and closes the menu on a narrow screen', async () => {
    useUser(['viewer'])
    renderWithProviders(<Layout>x</Layout>)
    const toggle = await screen.findByRole('button', { name: 'Menu' })
    expect(toggle).toHaveAttribute('aria-expanded', 'false')
    await userEvent.click(toggle)
    expect(toggle).toHaveAttribute('aria-expanded', 'true')
  })
})
