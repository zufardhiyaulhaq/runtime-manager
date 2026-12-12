import { Boxes } from 'lucide-react'
import { readConfig } from './api/config'

export function App() {
  const { version } = readConfig()
  return (
    <div className="flex min-h-screen">
      <nav aria-label="Main" className="bg-sidebar text-sidebar-foreground w-60 border-r p-4">
        <div className="flex items-center gap-2 font-semibold">
          <Boxes aria-hidden="true" className="size-5" />
          <span>runtime-manager</span>
        </div>
      </nav>
      <div className="flex flex-1 flex-col">
        <main className="flex-1 p-6">
          <h1 className="text-xl font-semibold">Overview</h1>
        </main>
        <footer className="text-muted-foreground num border-t px-6 py-3 text-xs">{version}</footer>
      </div>
    </div>
  )
}
