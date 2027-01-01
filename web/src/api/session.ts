import { useQuery } from '@tanstack/react-query'
import { api } from './client'
import { setCsrfToken } from './csrf'

// useSession asks once if the browser is logged in: a 401 says no. The CSRF
// token goes to memory. The app opens its pages only after this, so a page
// cannot send a change before the token is there.
export function useSession() {
  return useQuery({
    queryKey: ['session'],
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
