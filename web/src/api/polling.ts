import { useSyncExternalStore } from 'react'

export const POLL_MS = 10_000

function subscribe(cb: () => void) {
  document.addEventListener('visibilitychange', cb)
  return () => document.removeEventListener('visibilitychange', cb)
}

// useHidden is true while the tab is in the background.
export function useHidden(): boolean {
  return useSyncExternalStore(subscribe, () => document.hidden)
}

// usePollInterval is the refetch interval for lists: ms (10 s by default), and
// off while the page is hidden. It comes back by itself when the page is shown
// again.
export function usePollInterval(ms: number = POLL_MS): number | false {
  return useHidden() ? false : ms
}
