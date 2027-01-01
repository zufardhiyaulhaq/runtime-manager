import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { render } from '@testing-library/react'
import { http, HttpResponse } from 'msw'
import type { ReactElement } from 'react'
import { MemoryRouter } from 'react-router'
import { server } from './msw'

// loggedIn answers /v1/me as for a browser with a session.
export function loggedIn() {
  server.use(http.get('/v1/me', () => HttpResponse.json({ csrf_token: 'csrf-test' })))
}

// renderWithProviders renders in a fresh query cache and a memory router. It
// returns the client too, so a test can look into the caches.
export function renderWithProviders(ui: ReactElement, route = '/') {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const view = render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={[route]}>{ui}</MemoryRouter>
    </QueryClientProvider>,
  )
  return { ...view, client }
}
