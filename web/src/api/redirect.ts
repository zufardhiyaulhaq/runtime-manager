// Kept as its own small module so tests can replace it.
import { readConfig } from './config'

// redirectToLogin sends the browser to the login page. When the server has no
// browser login, there is no such page, so we stay and the app says so.
// In dev (Vite) the config is not replaced, so we always redirect there.
export function redirectToLogin(returnTo: string): void {
  if (!readConfig().login && !import.meta.env.DEV) return
  window.location.assign('/auth/login?return_to=' + encodeURIComponent(returnTo))
}

// openLoginPage is used after sign out. It is a full page load.
export function openLoginPage(): void {
  window.location.assign('/auth/login')
}
