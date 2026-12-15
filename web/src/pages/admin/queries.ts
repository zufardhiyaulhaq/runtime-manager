import { useQuery } from '@tanstack/react-query'
import { api } from '@/api/client'
import type { components } from '@/api/schema'

type Addon = components['schemas']['Addon']

// useCatalogSources reads the configured catalog sources. An addon is owned
// by a catalog source when its source is one of these names.
export function useCatalogSources() {
  return useQuery({
    queryKey: ['catalog-sources'],
    queryFn: async () => {
      const { data } = await api.GET('/v1/catalog-sources')
      return data?.items ?? []
    },
  })
}

// api: the API owns it and an admin may edit it.
// owned: a configured catalog source owns it, so it is read only.
// released: its source is no longer configured, so the API may edit it.
export type Ownership = 'api' | 'owned' | 'released'

// ownershipOf follows the server rule (catalog.CheckOwner). While the source
// list is unknown we answer 'owned', so we never show a write that fails.
export function ownershipOf(addon: Addon, sources: string[] | undefined): Ownership {
  const s = addon.source ?? ''
  if (s === '' || s === 'api') return 'api'
  if (sources === undefined) return 'owned'
  return sources.includes(s) ? 'owned' : 'released'
}

export const ownedNote = (source: string) =>
  `Owned by catalog source ${source}; change it in the source.`
export const RELEASED_NOTE = 'Released: its catalog source is no longer configured.'

type Page<T> = { items?: T[]; next_cursor?: string } | undefined

const MAX_PAGES = 20

// readAll reads every page of a short list, such as the versions of an addon.
export async function readAll<T>(get: (cursor?: string) => Promise<Page<T>>): Promise<T[]> {
  const out: T[] = []
  let cursor: string | undefined
  for (let i = 0; i < MAX_PAGES; i++) {
    const page = await get(cursor)
    out.push(...(page?.items ?? []))
    cursor = page?.next_cursor || undefined
    if (!cursor) break
  }
  return out
}
