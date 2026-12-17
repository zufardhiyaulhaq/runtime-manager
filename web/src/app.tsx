import { useEffect } from 'react'
import { useLocation } from 'react-router'
import { ApiError } from '@/api/errors'
import { readConfig } from '@/api/config'
import { LOGIN_PATH } from '@/api/redirect'
import { useMe } from '@/api/session'
import { ErrorBoundary } from '@/components/error-boundary'
import { Layout } from '@/components/layout'
import { Problem } from '@/components/problem'
import { Skeleton } from '@/components/ui/skeleton'
import { applyTheme } from '@/lib/theme'
import Login from '@/pages/login'
import LoginOff from '@/pages/login-off'
import { AppRoutes } from './routes'

function Splash({ children }: { children: React.ReactNode }) {
  return <div className="flex min-h-screen items-center justify-center p-6">{children}</div>
}

export function App() {
  const { pathname } = useLocation()
  useEffect(() => applyTheme(), [])
  const { login, tokenLogin } = readConfig()
  // The login page needs no user, so it does not ask who the user is.
  if (pathname === LOGIN_PATH) return login || tokenLogin ? <Login /> : <LoginOff />
  return <SignedIn pathname={pathname} canLogin={login || tokenLogin} />
}

function SignedIn({ pathname, canLogin }: { pathname: string; canLogin: boolean }) {
  const me = useMe()

  if (me.isPending) {
    return (
      <Splash>
        <Skeleton aria-busy="true" className="h-8 w-48" />
      </Splash>
    )
  }
  if (me.error) {
    const unauthorized = me.error instanceof ApiError && me.error.status === 401
    if (unauthorized) {
      // With a login, the client is already sending the browser there.
      return canLogin ? (
        <Splash>
          <p className="text-muted-foreground text-sm">Taking you to sign in…</p>
        </Splash>
      ) : (
        <LoginOff />
      )
    }
    return (
      <Splash>
        <div className="w-full max-w-md">
          <Problem error={me.error} onRetry={() => void me.refetch()} />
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
