// Kept as its own small module so tests can replace it.
import { readConfig } from './config'

// LOGIN_PATH is the login page of the UI, with the token form.
export const LOGIN_PATH = '/login'

// redirectToLogin sends the browser to a login: to the provider when the
// server has one, else to the login page of the UI. When the server has no
// browser login, there is no such page, so we stay and the app says so.
// In dev (Vite) the config is not replaced, so we always redirect there.
export function redirectToLogin(returnTo: string): void {
  // The login page also calls the API, and a 401 there is no reason to leave.
  if (window.location.pathname === LOGIN_PATH) return
  const { login, tokenLogin } = readConfig()
  const query = '?return_to=' + encodeURIComponent(returnTo)
  if (login || import.meta.env.DEV) window.location.assign('/auth/login' + query)
  else if (tokenLogin) window.location.assign(LOGIN_PATH + query)
}

// openLoginPage is used after sign out. It is a full page load.
export function openLoginPage(): void {
  const { login, tokenLogin } = readConfig()
  window.location.assign(tokenLogin && !login ? LOGIN_PATH : '/auth/login')
}

// openPath is a full page load of a path that localPath returned.
export function openPath(path: string): void {
  window.location.assign(path)
}

// localPath keeps a path of this site, as the server does for its return_to:
// one leading "/", no "\" and no control character. Anything else, and the
// login page itself, is "/".
export function localPath(p: string | null): string {
  if (!p || !p.startsWith('/') || p.startsWith('//') || p.includes('\\')) return '/'
  for (let i = 0; i < p.length; i++) {
    const c = p.charCodeAt(i)
    if (c < 0x20 || c === 0x7f) return '/'
  }
  return p.split(/[?#]/)[0] === LOGIN_PATH ? '/' : p
}
