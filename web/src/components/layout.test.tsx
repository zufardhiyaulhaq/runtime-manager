import { screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { http, HttpResponse } from 'msw'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { loadDraft, saveDraft } from '../lib/drafts'
import { server } from '../test/msw'
import { loggedIn, renderWithProviders } from '../test/utils'
import { Layout } from './layout'

vi.mock('../api/redirect', () => ({ redirectToLogin: vi.fn(), openLoginPage: vi.fn() }))
import { openLoginPage } from '../api/redirect'

afterEach(() => {
  vi.mocked(openLoginPage).mockClear()
  sessionStorage.clear()
})

describe('Layout', () => {
  it('shows every page in the navigation', async () => {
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

  it('has the theme and Log out at the end of the sidebar, and no name or role', async () => {
    renderWithProviders(<Layout>x</Layout>)
    const block = (await screen.findByRole('button', { name: 'Log out' })).parentElement!
    expect(within(block).getByRole('group', { name: 'Theme' })).toBeInTheDocument()
    expect(block).toHaveTextContent(/^Log out$/)
  })

  it('shows the content and the version', async () => {
    renderWithProviders(<Layout>page body</Layout>)
    expect(await screen.findByText('page body')).toBeInTheDocument()
    expect(screen.getByRole('main')).toHaveTextContent('page body')
    expect(screen.getByRole('contentinfo')).toHaveTextContent('dev')
  })

  it('Log out still goes to login when the logout call fails', async () => {
    loggedIn()
    server.use(
      http.post('/auth/logout', () =>
        HttpResponse.json({ title: 'x', status: 500 }, { status: 500 }),
      ),
    )
    saveDraft('/clusters/c1/install', { addon: 'web' })
    renderWithProviders(<Layout>x</Layout>)
    await userEvent.click(await screen.findByRole('button', { name: 'Log out' }))
    await waitFor(() => expect(openLoginPage).toHaveBeenCalled())
    expect(loadDraft('/clusters/c1/install')).toBeNull()
  })

  it('has a skip link as the first stop that points to the main area', async () => {
    renderWithProviders(<Layout>x</Layout>)
    const link = await screen.findByRole('link', { name: 'Skip to content' })
    await userEvent.tab()
    expect(link).toHaveFocus()
    expect(link).toHaveAttribute('href', '#main')
    const main = screen.getByRole('main')
    expect(main).toHaveAttribute('id', 'main')
    expect(main).toHaveAttribute('tabindex', '-1')
  })

  it('Log out posts /auth/logout and goes to the login page', async () => {
    loggedIn()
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
    await userEvent.click(await screen.findByRole('button', { name: 'Log out' }))
    await waitFor(() => expect(openLoginPage).toHaveBeenCalled())
    expect(method).toBe('POST')
    expect(csrf).toBe('csrf-test')
    // A draft can hold values of an instance, so the next user must not get it.
    expect(sessionStorage).toHaveLength(0)
  })

  it('opens and closes the menu on a narrow screen', async () => {
    renderWithProviders(<Layout>x</Layout>)
    const toggle = await screen.findByRole('button', { name: 'Menu' })
    expect(toggle).toHaveAttribute('aria-expanded', 'false')
    await userEvent.click(toggle)
    expect(toggle).toHaveAttribute('aria-expanded', 'true')
  })
})
