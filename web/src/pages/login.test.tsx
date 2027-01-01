import { screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { http, HttpResponse } from 'msw'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { server } from '../test/msw'
import { renderWithProviders } from '../test/utils'
import Login from './login'

vi.mock('../api/redirect', async (original) => ({
  ...(await original<typeof import('../api/redirect')>()),
  openPath: vi.fn(),
}))
import { openPath } from '../api/redirect'

function answer(status: number, detail = '') {
  const seen: { body: unknown; auth: string | null }[] = []
  server.use(
    http.post('/auth/token-login', async ({ request }) => {
      seen.push({ body: await request.json(), auth: request.headers.get('Authorization') })
      return status === 204
        ? new HttpResponse(null, { status })
        : HttpResponse.json({ title: 'x', status, detail }, { status })
    }),
  )
  return seen
}

beforeEach(() => {
  vi.mocked(openPath).mockClear()
  server.use(http.get('/v1/me', () => HttpResponse.json({ status: 401 }, { status: 401 })))
})
afterEach(() => {
  localStorage.clear()
  sessionStorage.clear()
})

describe('Login', () => {
  it('has the token form only', () => {
    renderWithProviders(<Login />, '/login')
    expect(screen.getByLabelText('Token')).toBeInTheDocument()
    expect(screen.getByText('Use the admin token of this server.')).toBeInTheDocument()
    expect(screen.getAllByRole('button')).toHaveLength(1)
    expect(screen.queryByRole('link')).not.toBeInTheDocument()
  })

  it('logs in with a token and opens the page the user wanted', async () => {
    const seen = answer(204)
    renderWithProviders(<Login />, '/login?return_to=%2Fclusters%3Fx%3D1')
    // A copied token often has a newline or a space at its end.
    await userEvent.type(screen.getByLabelText('Token'), ' s3cret ')
    await userEvent.click(screen.getByRole('button', { name: 'Log in' }))
    await waitFor(() => expect(openPath).toHaveBeenCalledWith('/clusters?x=1'))
    expect(seen).toEqual([{ body: { token: 's3cret' }, auth: null }])
  })

  it('logs in with the Enter key', async () => {
    answer(204)
    renderWithProviders(<Login />, '/login')
    await userEvent.type(screen.getByLabelText('Token'), 's3cret{Enter}')
    await waitFor(() => expect(openPath).toHaveBeenCalledWith('/'))
  })

  it('does not open another site', async () => {
    answer(204)
    renderWithProviders(<Login />, '/login?return_to=%2F%2Fevil.example.com')
    await userEvent.type(screen.getByLabelText('Token'), 's3cret{Enter}')
    await waitFor(() => expect(openPath).toHaveBeenCalledWith('/'))
  })

  it('shows why the login failed and keeps the form', async () => {
    answer(401, 'the token is not valid')
    renderWithProviders(<Login />, '/login')
    await userEvent.type(screen.getByLabelText('Token'), 'wrong{Enter}')
    expect(await screen.findByRole('alert')).toHaveTextContent('This token is not valid.')
    expect(openPath).not.toHaveBeenCalled()
    expect(screen.getByLabelText('Token')).toHaveFocus()
  })

  it('explains a refused address', async () => {
    answer(403, 'cross-origin request refused')
    renderWithProviders(<Login />, '/login')
    await userEvent.type(screen.getByLabelText('Token'), 's3cret{Enter}')
    expect(await screen.findByRole('alert')).toHaveTextContent('external_url')
  })

  it('hides the token and stores it nowhere', async () => {
    answer(401, 'the token is not valid')
    renderWithProviders(<Login />, '/login')
    const input = screen.getByLabelText('Token')
    expect(input).toHaveAttribute('type', 'password')
    expect(screen.getByRole('button', { name: 'Log in' })).toBeDisabled()
    await userEvent.type(input, 's3cret{Enter}')
    await screen.findByRole('alert')
    expect(localStorage).toHaveLength(0)
    expect(sessionStorage).toHaveLength(0)
  })
})
