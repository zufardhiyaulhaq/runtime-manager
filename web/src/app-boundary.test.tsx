import { screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { http, HttpResponse } from 'msw'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { App } from './app'
import { server } from './test/msw'
import { renderWithProviders, useUser } from './test/utils'

vi.mock('./api/redirect', async (original) => ({
  ...(await original<typeof import('./api/redirect')>()),
  redirectToLogin: vi.fn(),
  openLoginPage: vi.fn(),
}))
vi.mock('@/pages/clusters', () => ({
  default: () => {
    throw new Error('page broke')
  },
}))

beforeEach(() => vi.spyOn(console, 'error').mockImplementation(() => {}))
afterEach(() => vi.restoreAllMocks())

describe('error boundary', () => {
  it('clears when the user goes to another page by the sidebar', async () => {
    useUser(['viewer'])
    server.use(http.get('/v1/operations', () => HttpResponse.json({ items: [] })))
    renderWithProviders(<App />, '/clusters')
    expect(await screen.findByText('This page could not load')).toBeInTheDocument()
    await userEvent.click(screen.getByRole('link', { name: 'Operations' }))
    expect(await screen.findByRole('heading', { name: 'Operations' })).toBeInTheDocument()
    expect(screen.queryByText('This page could not load')).not.toBeInTheDocument()
  })
})
