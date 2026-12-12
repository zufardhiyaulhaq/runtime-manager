import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { renderHook, waitFor } from '@testing-library/react'
import { http, HttpResponse } from 'msw'
import type { ReactNode } from 'react'
import { describe, expect, it, vi } from 'vitest'
import { server } from '../test/msw'
import { getCsrfToken } from './csrf'
import { useMe } from './session'

vi.mock('./redirect', () => ({ redirectToLogin: vi.fn() }))

function wrapper() {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={qc}>{children}</QueryClientProvider>
  )
}

describe('useMe', () => {
  it('loads the user once and keeps the CSRF token in memory only', async () => {
    let calls = 0
    server.use(
      http.get('/v1/me', () => {
        calls++
        return HttpResponse.json({
          subject: 'user:a@example.com',
          groups: ['g'],
          roles: ['viewer'],
          csrf_token: 'csrf-sentinel-7f3a9',
        })
      }),
    )
    const { result } = renderHook(() => useMe(), { wrapper: wrapper() })
    await waitFor(() => expect(result.current.data?.subject).toBe('user:a@example.com'))
    expect(getCsrfToken()).toBe('csrf-sentinel-7f3a9')
    expect(calls).toBe(1)
    for (const store of [localStorage, sessionStorage]) {
      for (const key of Object.keys(store)) {
        expect(key).not.toContain('csrf-sentinel-7f3a9')
        expect(store.getItem(key) ?? '').not.toContain('csrf-sentinel-7f3a9')
      }
    }
  })
})
