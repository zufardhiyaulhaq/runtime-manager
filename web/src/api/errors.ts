export type Problem = {
  type?: string
  title?: string
  status?: number
  detail?: string
  [key: string]: unknown
}

// CSRF_DETAIL is the problem detail of a 403 for a missing or old CSRF token.
export const CSRF_DETAIL = 'missing or wrong X-CSRF-Token header'

// ApiError is what every failed API call throws.
export class ApiError extends Error {
  readonly status: number
  readonly detail: string
  readonly problem: Problem | undefined

  constructor(status: number, detail: string, problem?: Problem) {
    super(detail)
    this.name = 'ApiError'
    this.status = status
    this.detail = detail
    this.problem = problem
  }
}

// errorFromResponse reads a failed response. It takes a clone, so the
// caller can still read the original body.
export async function errorFromResponse(res: Response): Promise<ApiError> {
  let problem: Problem | undefined
  try {
    const v: unknown = await res.clone().json()
    if (typeof v === 'object' && v !== null && !Array.isArray(v)) problem = v as Problem
  } catch {
    problem = undefined
  }
  const pick = (v: unknown) => (typeof v === 'string' && v !== '' ? v : undefined)
  const detail = pick(problem?.detail) ?? pick(problem?.title) ?? res.statusText
  return new ApiError(res.status, detail, problem)
}
