import { useEffect } from 'react'
import { useLocation } from 'react-router'
import { ApiError } from '@/api/errors'
import { LOGIN_PATH } from '@/api/redirect'
import { useSession } from '@/api/session'
import { ErrorBoundary } from '@/components/error-boundary'
import { Layout } from '@/components/layout'
import { Problem } from '@/components/problem'
import { Skeleton } from '@/components/ui/skeleton'
import { applyTheme } from '@/lib/theme'
import Login from '@/pages/login'
import { AppRoutes } from './routes'

function Splash({ children }: { children: React.ReactNode }) {
  return <div className="flex min-h-screen items-center justify-center p-6">{children}</div>
}

export function App() {
  const { pathname } = useLocation()
  useEffect(() => applyTheme(), [])
  // The login page needs no session, so it does not ask for one.
  if (pathname === LOGIN_PATH) return <Login />
  return <LoggedIn pathname={pathname} />
}

function LoggedIn({ pathname }: { pathname: string }) {
  const session = useSession()

  if (session.isPending) {
    return (
      <Splash>
        <Skeleton aria-busy="true" className="h-8 w-48" />
      </Splash>
    )
  }
  if (session.error) {
    if (session.error instanceof ApiError && session.error.status === 401) {
      // The client is already sending the browser there.
      return (
        <Splash>
          <p className="text-muted-foreground text-sm">Taking you to the login page…</p>
        </Splash>
      )
    }
    return (
      <Splash>
        <div className="w-full max-w-md">
          <Problem error={session.error} onRetry={() => void session.refetch()} />
        </div>
      </Splash>
    )
  }
  return (
    <Layout>
      {/* The key clears an error when the user goes to another page. */}
      <ErrorBoundary key={pathname}>
        <AppRoutes />
      </ErrorBoundary>
    </Layout>
  )
}
