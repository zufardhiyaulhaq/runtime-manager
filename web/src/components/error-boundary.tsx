import { Component, type ErrorInfo, type ReactNode } from 'react'
import { CHUNK_RELOAD_KEY } from '@/lib/chunk-reload'
import { reloadPage } from '@/lib/reload'
import { Button } from '@/components/ui/button'
import { EmptyState } from './empty-state'

type State = { error: Error | null }

// ErrorBoundary catches a page that cannot load or that throws.
export class ErrorBoundary extends Component<{ children: ReactNode }, State> {
  state: State = { error: null }

  static getDerivedStateFromError(error: Error): State {
    return { error }
  }

  componentDidCatch(error: Error, info: ErrorInfo) {
    console.error(error, info.componentStack)
  }

  render() {
    if (!this.state.error) return this.props.children
    return (
      <EmptyState
        title="This page could not load"
        description="A new version may have been released. Reload the page to try again."
        action={
          <Button
            onClick={() => {
              sessionStorage.removeItem(CHUNK_RELOAD_KEY)
              reloadPage()
            }}
          >
            Reload
          </Button>
        }
      />
    )
  }
}
