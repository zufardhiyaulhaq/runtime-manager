// The CSRF token lives in this variable only. It is never written to
// localStorage, sessionStorage or a cookie.
let token: string | null = null

export function getCsrfToken(): string | null {
  return token
}

export function setCsrfToken(t: string | null | undefined): void {
  token = t ?? null
}
