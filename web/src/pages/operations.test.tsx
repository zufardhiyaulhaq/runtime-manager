import { screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { http, HttpResponse } from 'msw'
import { Route, Routes, useLocation } from 'react-router'
import { describe, expect, it, vi } from 'vitest'
import { server } from '../test/msw'
import { renderWithProviders, useUser } from '../test/utils'
import Operations from './operations'

// useUser is a test helper, not a hook.
const loginAs = useUser

vi.mock('../api/redirect', () => ({ redirectToLogin: vi.fn() }))

const op = (id: string, over: Record<string, unknown> = {}) => ({
  id,
  kind: 'install',
  cluster: 'c1',
  instance: 'cm-a',
  state: 'SUCCEEDED',
  message: `message ${id}`,
  created_at: '2026-12-01T10:00:00Z',
  ...over,
})

function Where() {
  const l = useLocation()
  return <p data-testid="where">{l.pathname + l.search}</p>
}

function show(route = '/operations') {
  loginAs(['viewer'])
  return renderWithProviders(
    <>
      <Routes>
        <Route path="/operations" element={<Operations />} />
        <Route path="/operations/:id" element={<p>operation page</p>} />
      </Routes>
      <Where />
    </>,
    route,
  )
}

describe('Operations list', () => {
  it('lists operations with links to the detail page', async () => {
    server.use(http.get('/v1/operations', () => HttpResponse.json({ items: [op('op-1')] })))
    show()
    const link = await screen.findByRole('link', { name: 'install' })
    expect(link).toHaveAttribute('href', '/operations/op-1')
    expect(screen.getByText('Succeeded')).toBeInTheDocument()
    expect(screen.getByText('message op-1')).toBeInTheDocument()
    expect(screen.getByRole('link', { name: 'c1' })).toHaveAttribute('href', '/clusters/c1')
  })

  it('sends the filters from the URL to the server', async () => {
    const seen: string[] = []
    server.use(
      http.get('/v1/operations', ({ request }) => {
        seen.push(new URL(request.url).search)
        return HttpResponse.json({ items: [] })
      }),
    )
    show('/operations?cluster=c9&state=FAILED')
    expect(await screen.findByText('No operations match')).toBeInTheDocument()
    expect(seen[0]).toContain('cluster=c9')
    expect(seen[0]).toContain('state=FAILED')
    expect(screen.getByLabelText('Cluster')).toHaveValue('c9')
    expect(screen.getByLabelText('State')).toHaveValue('FAILED')
  })

  it('ignores an unknown state in the URL', async () => {
    const seen: URLSearchParams[] = []
    server.use(
      http.get('/v1/operations', ({ request }) => {
        seen.push(new URL(request.url).searchParams)
        return HttpResponse.json({ items: [op('op-1')] })
      }),
    )
    show('/operations?state=bogus')
    await screen.findByRole('link', { name: 'install' })
    expect(seen[0].has('state')).toBe(false)
    expect(screen.getByLabelText('State')).toHaveValue('')
    expect(screen.getByRole('columnheader', { name: 'Created' })).toBeInTheDocument()
  })

  it('puts a changed filter in the URL and asks the server again', async () => {
    const seen: URLSearchParams[] = []
    server.use(
      http.get('/v1/operations', ({ request }) => {
        seen.push(new URL(request.url).searchParams)
        return HttpResponse.json({ items: [op('op-1')] })
      }),
    )
    show()
    await screen.findByRole('link', { name: 'install' })
    const user = userEvent.setup()
    await user.selectOptions(screen.getByLabelText('State'), 'RUNNING')
    await waitFor(() => expect(screen.getByTestId('where')).toHaveTextContent('state=RUNNING'))
    await waitFor(() => expect(seen.at(-1)?.get('state')).toBe('RUNNING'))
    await user.type(screen.getByLabelText('Cluster'), 'ab')
    await waitFor(() => expect(screen.getByTestId('where')).toHaveTextContent('cluster=ab'))
    await waitFor(() => expect(seen.at(-1)?.get('cluster')).toBe('ab'))
  })

  it('loads more with the cursor', async () => {
    server.use(
      http.get('/v1/operations', ({ request }) => {
        if (new URL(request.url).searchParams.get('cursor') === 'p2') {
          return HttpResponse.json({ items: [op('op-2', { kind: 'update' })] })
        }
        return HttpResponse.json({ items: [op('op-1')], next_cursor: 'p2' })
      }),
    )
    show()
    await screen.findByRole('link', { name: 'install' })
    await userEvent.setup().click(screen.getByRole('button', { name: 'Load more' }))
    expect(await screen.findByRole('link', { name: 'update' })).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Load more' })).toBeNull()
  })

  it('renders hostile text as text', async () => {
    server.use(
      http.get('/v1/operations', () =>
        HttpResponse.json({ items: [op('op-1', { message: '<img src=x onerror=alert(1)>' })] }),
      ),
    )
    const { container } = show()
    expect(await screen.findByText('<img src=x onerror=alert(1)>')).toBeInTheDocument()
    expect(container.querySelector('img')).toBeNull()
  })

  it('shows a problem when the list fails', async () => {
    server.use(
      http.get('/v1/operations', () =>
        HttpResponse.json({ title: 'bad', detail: 'store is down' }, { status: 500 }),
      ),
    )
    show()
    const alert = await screen.findByRole('alert')
    expect(within(alert).getByText('store is down')).toBeInTheDocument()
  })
})
