import { useInfiniteQuery } from '@tanstack/react-query'
import { api } from './client'
import type { ApiError } from './errors'
import { usePollInterval } from './polling'

type Params = Record<string, string | number | undefined>
type Page<T> = { items: T[]; next_cursor?: string }
type Get = (
  path: string,
  init: { params: { path: Record<string, string>; query: Params } },
) => Promise<{ data?: unknown }>

// splitParams puts the keys named in {braces} of the path into params.path
// and the rest into the query.
function splitParams(path: string, params: Params) {
  const names = new Set([...path.matchAll(/\{(\w+)\}/g)].map((m) => m[1]))
  const pathParams: Record<string, string> = {}
  const query: Params = {}
  for (const [k, v] of Object.entries(params)) {
    if (v === undefined) continue
    if (names.has(k)) pathParams[k] = String(v)
    else query[k] = v
  }
  return { pathParams, query }
}

// useCursorList reads a list that pages with next_cursor. It polls every
// pollMs, 10 s by default (not while the page is hidden). Filters go in params;
// keys that match a {name} in the path fill the path.
export function useCursorList<T>(path: string, params: Params = {}, pollMs?: number) {
  const interval = usePollInterval(pollMs)
  const { pathParams, query } = splitParams(path, params)
  const q = useInfiniteQuery({
    queryKey: ['list', path, pathParams, query],
    initialPageParam: '',
    queryFn: async ({ pageParam }) => {
      const get = api.GET as unknown as Get
      const { data } = await get(path, {
        params: {
          path: pathParams,
          query: { ...query, ...(pageParam ? { cursor: pageParam } : {}) },
        },
      })
      return (data ?? { items: [] }) as Page<T>
    },
    getNextPageParam: (last) => last.next_cursor || undefined,
    refetchInterval: interval,
    refetchIntervalInBackground: false,
  })
  return {
    rows: q.data?.pages.flatMap((p) => p.items) ?? [],
    hasMore: q.hasNextPage,
    loadMore: () => {
      if (q.hasNextPage && !q.isFetchingNextPage) void q.fetchNextPage()
    },
    isLoading: q.isPending,
    isLoadingMore: q.isFetchingNextPage,
    error: (q.error as ApiError | null) ?? null,
    refetch: () => void q.refetch(),
  }
}
