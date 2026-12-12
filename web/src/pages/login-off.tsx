import { Boxes } from 'lucide-react'

// Shown when the server has no browser login.
export default function LoginOff() {
  return (
    <div className="flex min-h-screen items-center justify-center p-6">
      <div className="max-w-md text-center">
        <Boxes aria-hidden="true" className="text-muted-foreground mx-auto mb-3 size-8" />
        <h1 className="text-xl font-semibold">Browser login is not configured on this server</h1>
        <p className="text-muted-foreground mt-2 text-sm">
          Ask the person who runs this server to set up OIDC login. You can still use the API with a
          token.
        </p>
      </div>
    </div>
  )
}
