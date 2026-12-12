// Kept as its own small module so tests can replace it.
export function goToLogin(returnTo: string): void {
  window.location.assign('/auth/login?return_to=' + encodeURIComponent(returnTo))
}
