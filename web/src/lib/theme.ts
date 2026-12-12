export type Theme = 'light' | 'dark' | 'system'

export const THEME_KEY = 'rm-theme'
const THEMES: Theme[] = ['light', 'dark', 'system']
const QUERY = '(prefers-color-scheme: dark)'

export function getTheme(): Theme {
  try {
    const v = localStorage.getItem(THEME_KEY)
    if (THEMES.includes(v as Theme)) return v as Theme
  } catch {
    // Storage can be blocked. Use the default.
  }
  return 'system'
}

function systemIsDark(): boolean {
  return typeof window.matchMedia === 'function' && window.matchMedia(QUERY).matches
}

// applyTheme sets or clears the dark class on <html>.
export function applyTheme(theme: Theme = getTheme()): void {
  const dark = theme === 'dark' || (theme === 'system' && systemIsDark())
  document.documentElement.classList.toggle('dark', dark)
}

export function setTheme(theme: Theme): void {
  try {
    localStorage.setItem(THEME_KEY, theme)
  } catch {
    // The theme still applies for this visit.
  }
  applyTheme(theme)
}

// watchSystemTheme re-applies the theme when the browser colour scheme
// changes. It returns a function that stops watching.
export function watchSystemTheme(): () => void {
  if (typeof window.matchMedia !== 'function') return () => {}
  const mq = window.matchMedia(QUERY)
  const onChange = () => {
    if (getTheme() === 'system') applyTheme('system')
  }
  mq.addEventListener('change', onChange)
  return () => mq.removeEventListener('change', onChange)
}
