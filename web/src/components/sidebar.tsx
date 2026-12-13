import {
  Boxes,
  Database,
  GitBranch,
  Import,
  LayoutDashboard,
  ListChecks,
  Package,
  Server,
  type LucideIcon,
} from 'lucide-react'
import { NavLink } from 'react-router'
import { cn } from '@/lib/utils'

type Item = { to: string; label: string; icon: LucideIcon; end?: boolean }

const MAIN: Item[] = [
  { to: '/', label: 'Overview', icon: LayoutDashboard, end: true },
  { to: '/clusters', label: 'Clusters', icon: Server },
  { to: '/operations', label: 'Operations', icon: ListChecks },
]

const ADMIN: Item[] = [
  { to: '/admin/addons', label: 'Catalog', icon: Package },
  { to: '/admin/argocd', label: 'ArgoCD', icon: GitBranch },
  { to: '/admin/adopt', label: 'Adopt clusters', icon: Import },
  { to: '/admin/sources', label: 'Sources', icon: Database },
]

function NavItem({ item, onNavigate }: { item: Item; onNavigate?: () => void }) {
  const Icon = item.icon
  return (
    <NavLink
      to={item.to}
      end={item.end}
      onClick={onNavigate}
      className={({ isActive }) =>
        cn(
          'text-muted-foreground hover:bg-sidebar-accent hover:text-sidebar-accent-foreground focus-visible:ring-ring/50 flex items-center gap-2 rounded-md px-2.5 py-1.5 text-sm font-medium outline-none focus-visible:ring-3',
          isActive && 'bg-sidebar-accent text-sidebar-accent-foreground',
        )
      }
    >
      <Icon aria-hidden="true" className="size-4" />
      {item.label}
    </NavLink>
  )
}

export function Brand() {
  return (
    <div className="flex items-center gap-2 px-2.5 font-semibold">
      <Boxes aria-hidden="true" className="size-5" />
      <span>runtime-manager</span>
    </div>
  )
}

export function SidebarNav({ admin, onNavigate }: { admin: boolean; onNavigate?: () => void }) {
  return (
    <nav aria-label="Main" className="flex flex-col gap-4">
      <ul className="flex flex-col gap-0.5">
        {MAIN.map((i) => (
          <li key={i.to}>
            <NavItem item={i} onNavigate={onNavigate} />
          </li>
        ))}
      </ul>
      {admin && (
        <div>
          <p className="text-muted-foreground mb-1 px-2.5 text-xs font-medium tracking-wide uppercase">
            Admin
          </p>
          <ul className="flex flex-col gap-0.5">
            {ADMIN.map((i) => (
              <li key={i.to}>
                <NavItem item={i} onNavigate={onNavigate} />
              </li>
            ))}
          </ul>
        </div>
      )}
    </nav>
  )
}
