// Kept as its own small module so tests can replace it.

// LOGIN_PATH is the login page, with the token form.
export const LOGIN_PATH = '/login'

// redirectToLogin sends the browser to the login page, which opens returnTo
// after the login.
export function redirectToLogin(returnTo: string): void {
  // The login page also calls the API, and a 401 there is no reason to leave.
  if (window.location.pathname === LOGIN_PATH) return
  window.location.assign(LOGIN_PATH + '?return_to=' + encodeURIComponent(returnTo))
}

// openLoginPage is used after a log out. It is a full page load.
export function openLoginPage(): void {
  window.location.assign(LOGIN_PATH)
}

// openPath is a full page load of a path that localPath returned.
export function openPath(path: string): void {
  window.location.assign(path)
}

// localPath keeps a path of this site: one leading "/", no "\" and no control
// character. Anything else, and the login page itself, is "/". So a link to the
// login page cannot send the user to another site.
export function localPath(p: string | null): string {
  if (!p || !p.startsWith('/') || p.startsWith('//') || p.includes('\\')) return '/'
  for (let i = 0; i < p.length; i++) {
    const c = p.charCodeAt(i)
    if (c < 0x20 || c === 0x7f) return '/'
  }
  return p.split(/[?#]/)[0] === LOGIN_PATH ? '/' : p
}
