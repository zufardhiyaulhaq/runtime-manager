import { TriangleAlert } from 'lucide-react'
import type { ReactNode } from 'react'
import { ApiError, CSRF_DETAIL } from '@/api/errors'
import { Button } from '@/components/ui/button'

// message turns an error into the text the user reads.
export function problemMessage(error: unknown): { text: string; network: boolean } {
  if (error instanceof ApiError) {
    if (error.status === 403) {
      // The client already got a new CSRF token and tried again once. The
      // session itself changed (for example a logout in another tab).
      if (error.detail === CSRF_DETAIL) {
        return { text: 'Your session changed. Reload the page.', network: false }
      }
      return { text: 'Your role does not allow this.', network: false }
    }
    return { text: error.detail || 'Something went wrong.', network: false }
  }
  if (error instanceof TypeError) {
    return { text: 'Cannot reach the server. Check your network and try again.', network: true }
  }
  return { text: error instanceof Error ? error.message : 'Something went wrong.', network: false }
}

// Problem shows an error. children are the details under its text.
export function Problem({
  error,
  onRetry,
  children,
}: {
  error: unknown
  onRetry?: () => void
  children?: ReactNode
}) {
  const { text, network } = problemMessage(error)
  return (
    <div
      role="alert"
      className="border-destructive/30 bg-destructive/5 flex items-start gap-3 rounded-lg border p-4 text-sm"
    >
      <TriangleAlert aria-hidden="true" className="text-destructive mt-0.5 size-4 shrink-0" />
      <div className="flex-1">
        <p>{text}</p>
        {children}
      </div>
      {network && onRetry && (
        <Button variant="outline" size="sm" onClick={onRetry}>
          Retry
        </Button>
      )}
    </div>
  )
}
