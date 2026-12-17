import { useMutation } from '@tanstack/react-query'
import { LogOut, Menu, X } from 'lucide-react'
import { useId, useState, type ReactNode } from 'react'
import { api } from '@/api/client'
import { readConfig } from '@/api/config'
import { openLoginPage } from '@/api/redirect'
import { useMe } from '@/api/session'
import { Button } from '@/components/ui/button'
import { clearDrafts } from '@/lib/drafts'
import { can, type Me } from '@/lib/roles'
import { Brand, SidebarNav } from './sidebar'
import { ThemeToggle } from './theme-toggle'

// highestRole picks admin, then operator, then viewer.
export function highestRole(me: Me | undefined): string {
  const roles = me?.roles ?? []
  for (const r of ['admin', 'operator', 'viewer'] as const) if (roles.includes(r)) return r
  return 'no role'
}

function UserBlock({ me }: { me: Me | undefined }) {
  const { login, tokenLogin } = readConfig()
  const signOut = useMutation({
    mutationFn: async () => {
      await api.POST('/auth/logout')
    },
    // A failed logout still leaves the page: the login page sorts it out.
    onSettled: () => {
      clearDrafts()
      openLoginPage()
    },
  })
  return (
    <div className="flex flex-col gap-3 border-t p-3">
      <ThemeToggle />
      <div className="px-1">
        <p className="truncate text-sm font-medium" title={me?.subject}>
          {me?.subject ?? ''}
        </p>
        <p className="text-muted-foreground text-xs">{highestRole(me)}</p>
      </div>
      {/* Without a browser login there is no session to end and no login page. */}
      {(login || tokenLogin) && (
        <Button
          variant="outline"
          size="sm"
          disabled={signOut.isPending}
          onClick={() => signOut.mutate()}
        >
          <LogOut aria-hidden="true" />
          Sign out
        </Button>
      )}
    </div>
  )
}

export function Layout({ children }: { children: ReactNode }) {
  const { data: me } = useMe()
  const [open, setOpen] = useState(false)
  const menuId = useId()
  const { version } = readConfig()
  return (
    <div className="flex min-h-screen">
      <a
        href="#main"
        className="bg-background text-foreground focus-visible:ring-ring/50 sr-only z-50 rounded-md border px-3 py-2 text-sm font-medium focus:not-sr-only focus:absolute focus:top-2 focus:left-2 focus-visible:ring-3"
      >
        Skip to content
      </a>
      <aside
        id={menuId}
        className={
          (open ? 'flex' : 'hidden') +
          ' bg-sidebar text-sidebar-foreground absolute inset-y-0 left-0 z-30 w-60 shrink-0 flex-col justify-between border-r md:sticky md:top-0 md:flex md:h-screen'
        }
      >
        <div className="flex flex-col gap-6 p-3 pt-4">
          <Brand />
          <SidebarNav admin={can(me, 'admin')} onNavigate={() => setOpen(false)} />
        </div>
        <UserBlock me={me} />
      </aside>
      <div className="flex min-w-0 flex-1 flex-col">
        <div className="flex items-center gap-2 border-b px-4 py-2 md:hidden">
          <Button
            variant="ghost"
            size="icon"
            aria-label="Menu"
            aria-expanded={open}
            aria-controls={menuId}
            onClick={() => setOpen((o) => !o)}
          >
            {open ? <X aria-hidden="true" /> : <Menu aria-hidden="true" />}
          </Button>
          <span className="font-semibold">runtime-manager</span>
        </div>
        <main id="main" tabIndex={-1} className="mx-auto w-full max-w-6xl flex-1 p-6 md:p-8">
          {children}
        </main>
        <footer className="text-muted-foreground num border-t px-6 py-3 text-xs">{version}</footer>
      </div>
    </div>
  )
}
