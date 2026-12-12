import createClient, { type Middleware } from 'openapi-fetch'
import type { paths } from './schema'
import { getCsrfToken, setCsrfToken } from './csrf'
import { errorFromResponse } from './errors'
import { redirectToLogin } from './redirect'

const CSRF_DETAIL = 'missing or wrong X-CSRF-Token header'
const CHANGE_METHODS = new Set(['POST', 'PUT', 'PATCH', 'DELETE'])

type Fetch = (input: Request) => Promise<Response>

// A request body can be read once. For a change request we keep a clone,
// so we can send it again after a CSRF failure.
const spare = new WeakMap<Request, Request>()

// refreshCsrf loads /v1/me and keeps its token. It does not use the client,
// so it cannot call itself.
async function refreshCsrf(fetchFn: Fetch): Promise<void> {
  const res = await fetchFn(
    new Request(new URL('/v1/me', window.location.origin), { credentials: 'same-origin' }),
  )
  if (!res.ok) return
  const me = (await res.json()) as { csrf_token?: string | null }
  setCsrfToken(me.csrf_token)
}

function withToken(req: Request): Request {
  const headers = new Headers(req.headers)
  headers.set('X-CSRF-Token', getCsrfToken() ?? '')
  return new Request(req, { headers })
}

const middleware: Middleware = {
  async onRequest({ request, options }) {
    if (!CHANGE_METHODS.has(request.method)) return undefined
    if (getCsrfToken() === null) await refreshCsrf(options.fetch)
    const next = withToken(request)
    spare.set(next, next.clone())
    return next
  },

  async onResponse({ request, response, options }) {
    let res = response
    const copy = spare.get(request)
    if (res.status === 403 && copy) {
      const err = await errorFromResponse(res)
      if (err.detail === CSRF_DETAIL) {
        await refreshCsrf(options.fetch)
        // Only one retry. Whatever comes back now is the final answer.
        res = await options.fetch(withToken(copy))
      }
    }
    if (res.ok) return res === response ? undefined : res

    const url = new URL(request.url)
    if (res.status === 401) {
      // The session is gone. A 401 on logout means we are logged out.
      if (url.pathname === '/auth/logout') return new Response(null, { status: 204 })
      redirectToLogin(window.location.pathname + window.location.search)
    }
    throw await errorFromResponse(res)
  },
}

export const api = createClient<paths>({
  baseUrl: window.location.origin,
  credentials: 'same-origin',
  fetch: (req) => globalThis.fetch(req),
})
api.use(middleware)
