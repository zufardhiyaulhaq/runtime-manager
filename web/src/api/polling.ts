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

// usePollInterval is the refetch interval for lists: 10 s, and off while the
// page is hidden. It comes back by itself when the page is shown again.
export function usePollInterval(): number | false {
  return useHidden() ? false : POLL_MS
}
