import { lazy, type ComponentType } from 'react'
import { reloadPage } from './reload'

export const CHUNK_RELOAD_KEY = 'rm-chunk-reload'

// loadWithReload runs a dynamic import. A new release changes the file names,
// so an old page can fail to load a chunk. We reload the page once to get the
// new files. The flag in sessionStorage stops a second reload.
export async function loadWithReload<T>(load: () => Promise<T>): Promise<T> {
  try {
    const mod = await load()
    sessionStorage.removeItem(CHUNK_RELOAD_KEY)
    return mod
  } catch (err) {
    if (sessionStorage.getItem(CHUNK_RELOAD_KEY) === null) {
      sessionStorage.setItem(CHUNK_RELOAD_KEY, '1')
      reloadPage()
      // Wait here while the page reloads.
      return new Promise<T>(() => {})
    }
    throw err
  }
}

// lazyPage is React.lazy with the reload guard.
export function lazyPage<P extends object>(load: () => Promise<{ default: ComponentType<P> }>) {
  return lazy(() => loadWithReload(load))
}
