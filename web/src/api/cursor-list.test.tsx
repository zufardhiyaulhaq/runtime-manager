import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, renderHook, waitFor } from '@testing-library/react'
import { http, HttpResponse } from 'msw'
import type { ReactNode } from 'react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { server } from '../test/msw'
import { useCursorList } from './cursor-list'

vi.mock('./redirect', () => ({ redirectToLogin: vi.fn() }))

type Item = { id: string }

function wrapper() {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={qc}>{children}</QueryClientProvider>
  )
}

function setHidden(hidden: boolean) {
  Object.defineProperty(document, 'hidden', { configurable: true, get: () => hidden })
  document.dispatchEvent(new Event('visibilitychange'))
}

afterEach(() => {
  vi.useRealTimers()
  setHidden(false)
})

describe('useCursorList', () => {
  it('follows next_cursor on loadMore and stops when it is empty', async () => {
    const seen: (string | null)[] = []
    server.use(
      http.get('/v1/operations', ({ request }) => {
        const url = new URL(request.url)
        const cursor = url.searchParams.get('cursor')
        seen.push(cursor)
        if (!cursor)
          return HttpResponse.json({ items: [{ id: 'a' }, { id: 'b' }], next_cursor: 'c1' })
        return HttpResponse.json({ items: [{ id: 'c' }], next_cursor: '' })
      }),
    )
    const { result } = renderHook(() => useCursorList<Item>('/v1/operations', { cluster: 'x' }), {
      wrapper: wrapper(),
    })
    await waitFor(() => expect(result.current.rows.map((r) => r.id)).toEqual(['a', 'b']))
    expect(result.current.hasMore).toBe(true)
    act(() => result.current.loadMore())
    await waitFor(() => expect(result.current.rows.map((r) => r.id)).toEqual(['a', 'b', 'c']))
    expect(result.current.hasMore).toBe(false)
    expect(seen).toEqual([null, 'c1'])
  })

  it('sends the filters and fills path parameters', async () => {
    let url = ''
    server.use(
      http.get('/v1/clusters/:c/instances', ({ request }) => {
        url = request.url
        return HttpResponse.json({ items: [], next_cursor: '' })
      }),
    )
    const { result } = renderHook(
      () => useCursorList<Item>('/v1/clusters/{cluster}/instances', { cluster: 'c1', limit: 5 }),
      { wrapper: wrapper() },
    )
    await waitFor(() => expect(result.current.isLoading).toBe(false))
    const u = new URL(url)
    expect(u.pathname).toBe('/v1/clusters/c1/instances')
    expect(u.searchParams.get('limit')).toBe('5')
    expect(u.searchParams.has('cluster')).toBe(false)
  })

  it('polls every 10 s and does not poll while the page is hidden', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true })
    let calls = 0
    server.use(
      http.get('/v1/operations', () => {
        calls++
        return HttpResponse.json({ items: [{ id: 'a' }], next_cursor: '' })
      }),
    )
    const { result } = renderHook(() => useCursorList<Item>('/v1/operations', {}), {
      wrapper: wrapper(),
    })
    await waitFor(() => expect(calls).toBe(1))
    await act(() => vi.advanceTimersByTimeAsync(10_000))
    await waitFor(() => expect(calls).toBe(2))

    act(() => setHidden(true))
    await act(() => vi.advanceTimersByTimeAsync(40_000))
    expect(calls).toBe(2)

    // Shown again: polling starts again.
    act(() => setHidden(false))
    await act(() => vi.advanceTimersByTimeAsync(10_000))
    await waitFor(() => expect(calls).toBe(3))
    expect(result.current.rows).toHaveLength(1)
  })

  it('polls at the interval it is given, and not while the page is hidden', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true })
    let calls = 0
    server.use(
      http.get('/v1/operations', () => {
        calls++
        return HttpResponse.json({ items: [{ id: 'a' }], next_cursor: '' })
      }),
    )
    renderHook(() => useCursorList<Item>('/v1/operations', {}, 60_000), { wrapper: wrapper() })
    await waitFor(() => expect(calls).toBe(1))
    await act(() => vi.advanceTimersByTimeAsync(50_000))
    expect(calls).toBe(1)
    await act(() => vi.advanceTimersByTimeAsync(10_000))
    await waitFor(() => expect(calls).toBe(2))

    act(() => setHidden(true))
    await act(() => vi.advanceTimersByTimeAsync(120_000))
    expect(calls).toBe(2)
  })

  it('returns the error', async () => {
    server.use(
      http.get('/v1/operations', () =>
        HttpResponse.json({ title: 'Boom', status: 500, detail: 'db down' }, { status: 500 }),
      ),
    )
    const { result } = renderHook(() => useCursorList<Item>('/v1/operations', {}), {
      wrapper: wrapper(),
    })
    await waitFor(() => expect(result.current.error).toBeTruthy())
    expect(result.current.error?.message).toBe('db down')
  })
})
beforeEach(() => setHidden(false))
