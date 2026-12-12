import { http, HttpResponse } from 'msw'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { server } from '../test/msw'
import { api } from './client'
import { ApiError } from './errors'
import { getCsrfToken } from './csrf'
import { redirectToLogin } from './redirect'

vi.mock('./redirect', () => ({ redirectToLogin: vi.fn() }))

const CSRF_DETAIL = 'missing or wrong X-CSRF-Token header'
const csrfProblem = () =>
  HttpResponse.json(
    { type: 'about:blank', title: 'Forbidden', status: 403, detail: CSRF_DETAIL },
    { status: 403, headers: { 'Content-Type': 'application/problem+json' } },
  )
const me = (token: string) => ({
  subject: 'user:a@example.com',
  groups: [],
  roles: ['admin'],
  csrf_token: token,
})

type Result = { data?: unknown; error?: unknown; response: Response }
// For routes that are not in the API schema.
const call = (method: string, url: string, init?: object) =>
  (api as unknown as { request: (m: string, u: string, i?: object) => Promise<Result> }).request(
    method,
    url,
    init,
  )

beforeEach(() => {
  vi.mocked(redirectToLogin).mockClear()
})

describe('api client', () => {
  it('uses the same-origin cookie and never sends Authorization', async () => {
    let seen: Request | undefined
    server.use(
      http.get('/v1/clusters', ({ request }) => {
        seen = request
        return HttpResponse.json({ items: [] })
      }),
    )
    await api.GET('/v1/clusters', {})
    expect(seen?.credentials).toBe('same-origin')
    expect(seen?.headers.get('Authorization')).toBeNull()
    expect(seen?.headers.get('X-CSRF-Token')).toBeNull()
  })

  it('resolves relative paths against the page origin', async () => {
    server.use(http.get('/v1/me', () => HttpResponse.json(me('t1'))))
    const { data } = await api.GET('/v1/me')
    expect(data?.subject).toBe('user:a@example.com')
  })

  it('adds X-CSRF-Token on POST, PUT, PATCH and DELETE only', async () => {
    const seen: Record<string, string | null> = {}
    server.use(
      http.get('/v1/me', () => HttpResponse.json(me('tok-1'))),
      http.all('/v1/probe', ({ request }) => {
        seen[request.method] = request.headers.get('X-CSRF-Token')
        return new HttpResponse(null, { status: 204 })
      }),
    )
    await call('GET', '/v1/probe', {})
    await call('POST', '/v1/probe', {})
    await call('PUT', '/v1/probe', {})
    await call('PATCH', '/v1/probe', {})
    await call('DELETE', '/v1/probe', {})
    expect(seen).toEqual({
      GET: null,
      POST: 'tok-1',
      PUT: 'tok-1',
      PATCH: 'tok-1',
      DELETE: 'tok-1',
    })
    expect(getCsrfToken()).toBe('tok-1')
  })

  it('retries a CSRF 403 once', async () => {
    let routeCalls = 0
    let meCalls = 0
    const bodies: string[] = []
    server.use(
      http.get('/v1/me', () => {
        meCalls++
        return HttpResponse.json(me(`tok-${meCalls}`))
      }),
      http.post('/v1/probe', async ({ request }) => {
        routeCalls++
        bodies.push(await request.text())
        return csrfProblem()
      }),
    )
    const err = await call('POST', '/v1/probe', { body: { a: 1 } }).catch((e) => e)
    expect(err).toBeInstanceOf(ApiError)
    expect((err as ApiError).status).toBe(403)
    expect((err as ApiError).detail).toBe(CSRF_DETAIL)
    expect(routeCalls).toBe(2)
    expect(meCalls).toBe(2)
    expect(bodies).toEqual(['{"a":1}', '{"a":1}'])
  })

  it('succeeds when the retry has a fresh token', async () => {
    let meCalls = 0
    server.use(
      http.get('/v1/me', () => HttpResponse.json(me(meCalls++ === 0 ? 'old' : 'new'))),
      http.post('/v1/probe', ({ request }) =>
        request.headers.get('X-CSRF-Token') === 'new'
          ? HttpResponse.json({ ok: true })
          : csrfProblem(),
      ),
    )
    const { data } = await call('POST', '/v1/probe', {})
    expect(data).toEqual({ ok: true })
    expect(meCalls).toBe(2)
  })

  it('does not retry a 403 that is not a CSRF failure', async () => {
    let routeCalls = 0
    server.use(
      http.get('/v1/me', () => HttpResponse.json(me('t'))),
      http.post('/v1/probe', () => {
        routeCalls++
        return HttpResponse.json(
          { title: 'Forbidden', status: 403, detail: 'no role' },
          { status: 403 },
        )
      }),
    )
    const err = await call('POST', '/v1/probe', {}).catch((e) => e)
    expect(err).toBeInstanceOf(ApiError)
    expect((err as ApiError).detail).toBe('no role')
    expect(routeCalls).toBe(1)
  })

  it('turns a problem body into an ApiError and falls back to title, then status text', async () => {
    server.use(
      http.get('/v1/a', () =>
        HttpResponse.json({ title: 'Bad thing', status: 500 }, { status: 500 }),
      ),
      http.get('/v1/b', () => new HttpResponse('oops', { status: 502, statusText: 'Bad Gateway' })),
    )
    const a = await call('GET', '/v1/a', {}).catch((e) => e)
    expect(a.detail).toBe('Bad thing')
    expect(a.problem).toMatchObject({ title: 'Bad thing' })
    const b = await call('GET', '/v1/b', {}).catch((e) => e)
    expect(b.status).toBe(502)
    expect(b.detail).toBe('Bad Gateway')
    expect(b.problem).toBeUndefined()
  })

  it('sends the user to login with the current path on 401', async () => {
    window.history.pushState({}, '', '/clusters?x=1')
    server.use(
      http.get('/v1/clusters', () =>
        HttpResponse.json({ title: 'Unauthorized', status: 401 }, { status: 401 }),
      ),
    )
    const err = await api.GET('/v1/clusters', {}).catch((e) => e)
    expect(err).toBeInstanceOf(ApiError)
    expect(redirectToLogin).toHaveBeenCalledWith('/clusters?x=1')
    window.history.pushState({}, '', '/')
  })

  it('treats a 401 from logout as success', async () => {
    server.use(
      http.get('/v1/me', () => HttpResponse.json(me('t'))),
      http.post('/auth/logout', () => HttpResponse.json({ status: 401 }, { status: 401 })),
    )
    const res = await api.POST('/auth/logout')
    expect(res.error).toBeUndefined()
    expect(res.response.status).toBe(204)
    expect(redirectToLogin).not.toHaveBeenCalled()
  })
})
