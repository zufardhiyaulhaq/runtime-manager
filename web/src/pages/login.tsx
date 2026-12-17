import { useMutation } from '@tanstack/react-query'
import { Boxes, TriangleAlert } from 'lucide-react'
import { useEffect, useRef, useState, type FormEvent } from 'react'
import { useSearchParams } from 'react-router'
import { api } from '@/api/client'
import { readConfig } from '@/api/config'
import { ApiError } from '@/api/errors'
import { localPath, openPath } from '@/api/redirect'
import { Button } from '@/components/ui/button'
import { Card } from '@/components/ui/card'
import { Input } from '@/components/ui/input'

function failure(error: unknown): string {
  if (error instanceof ApiError) {
    if (error.status === 401) return 'This token is not valid.'
    if (error.status === 403) {
      return 'The server does not accept a login from this address. Open the address in external_url of its config.'
    }
    return error.detail || 'Something went wrong.'
  }
  return 'Cannot reach the server. Check your network and try again.'
}

// The token stays in the memory of this form until the server has set the
// session cookie. It is never written to a storage of the browser.
function TokenForm({ returnTo }: { returnTo: string }) {
  const [token, setToken] = useState('')
  const input = useRef<HTMLInputElement>(null)
  const login = useMutation({
    mutationFn: async (value: string) => {
      await api.POST('/auth/token-login', { body: { token: value } })
    },
    // A full page load, so the app starts with the new session.
    onSuccess: () => openPath(returnTo),
  })
  useEffect(() => {
    if (login.isError) input.current?.focus()
  }, [login.isError])

  function submit(e: FormEvent) {
    e.preventDefault()
    const value = token.trim()
    if (value !== '' && !login.isPending) login.mutate(value)
  }

  return (
    <form onSubmit={submit} className="flex flex-col gap-4">
      <div className="flex flex-col gap-1.5">
        <label htmlFor="token" className="text-sm font-medium">
          Token
        </label>
        <Input
          ref={input}
          id="token"
          type="password"
          autoComplete="current-password"
          autoFocus
          value={token}
          aria-invalid={login.isError || undefined}
          aria-describedby="token-hint"
          onChange={(e) => setToken(e.target.value)}
        />
        <p id="token-hint" className="text-muted-foreground text-sm">
          Use the admin token from the install, or another token from the server config.
        </p>
      </div>
      {login.error && (
        <p role="alert" className="text-destructive flex items-start gap-2 text-sm">
          <TriangleAlert aria-hidden="true" className="mt-0.5 size-4 shrink-0" />
          {failure(login.error)}
        </p>
      )}
      <Button type="submit" disabled={token.trim() === '' || login.isPending || login.isSuccess}>
        {login.isPending || login.isSuccess ? 'Logging in…' : 'Log in'}
      </Button>
    </form>
  )
}

export default function Login() {
  const [params] = useSearchParams()
  const returnTo = localPath(params.get('return_to'))
  const config = readConfig()
  return (
    <main className="flex min-h-screen items-center justify-center p-6">
      <div className="flex w-full max-w-sm flex-col gap-6">
        <div className="text-center">
          <Boxes aria-hidden="true" className="mx-auto mb-3 size-8" />
          <h1 className="text-xl font-semibold">Log in to runtime-manager</h1>
        </div>
        <Card className="gap-4 p-6">
          {config.tokenLogin && <TokenForm returnTo={returnTo} />}
          {config.login && (
            <Button asChild variant={config.tokenLogin ? 'outline' : 'default'}>
              <a href={'/auth/login?return_to=' + encodeURIComponent(returnTo)}>Log in with SSO</a>
            </Button>
          )}
        </Card>
      </div>
    </main>
  )
}
