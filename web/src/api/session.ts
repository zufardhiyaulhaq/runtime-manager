import { useQuery } from '@tanstack/react-query'
import { api } from './client'
import { setCsrfToken } from './csrf'
import type { Me } from '../lib/roles'

// useMe loads who the user is, once. The CSRF token goes to memory.
export function useMe() {
  return useQuery<Me>({
    queryKey: ['me'],
    queryFn: async () => {
      const { data } = await api.GET('/v1/me')
      if (!data) throw new Error('empty answer from /v1/me')
      setCsrfToken(data.csrf_token)
      return data
    },
    staleTime: Infinity,
    retry: false,
  })
}
