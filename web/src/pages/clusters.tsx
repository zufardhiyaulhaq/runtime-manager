import { Server } from 'lucide-react'
import { useId, useState } from 'react'
import { Link, useSearchParams } from 'react-router'
import { useCursorList } from '@/api/cursor-list'
import type { components } from '@/api/schema'
import { useMe } from '@/api/session'
import { DataTable, type Column } from '@/components/data-table'
import { EmptyState } from '@/components/empty-state'
import { FilterBox, matches } from '@/components/filter-box'
import { LoadMore } from '@/components/load-more'
import { NativeSelect } from '@/components/native-select'
import { PageHeader } from '@/components/page-header'
import { Problem } from '@/components/problem'
import { StatusBadge } from '@/components/status-badge'
import { Button } from '@/components/ui/button'
import { Card } from '@/components/ui/card'
import { Skeleton } from '@/components/ui/skeleton'
import { can } from '@/lib/roles'
import { OnboardDialog } from './onboard'

type Cluster = components['schemas']['Cluster']
type ArgoCDInstance = components['schemas']['ArgoCDInstance']

const labelPairs = (c: Cluster) => Object.entries(c.labels ?? {}).map(([k, v]) => `${k}=${v}`)

const columns: Column<Cluster>[] = [
  {
    id: 'name',
    header: 'Name',
    cell: (c) => (
      <span className="flex items-center gap-2">
        <Link
          to={`/clusters/${encodeURIComponent(c.name ?? '')}`}
          className="font-mono font-medium underline-offset-4 hover:underline"
        >
          {c.name}
        </Link>
        {c.origin === 'adopted' && <StatusBadge value="adopted" />}
      </span>
    ),
  },
  {
    id: 'state',
    header: 'State',
    cell: (c) => <StatusBadge value={c.state ?? ''} kind="cluster" />,
  },
  { id: 'env', header: 'Env', cell: (c) => c.env },
  { id: 'provider', header: 'Provider', cell: (c) => c.provider },
  {
    id: 'labels',
    header: 'Labels',
    cell: (c) => (
      <ul className="flex flex-wrap gap-1">
        {labelPairs(c).map((p) => (
          <li key={p} className="bg-muted rounded px-1.5 py-0.5 font-mono text-xs">
            {p}
          </li>
        ))}
      </ul>
    ),
  },
  {
    id: 'inventory',
    header: 'Inventory',
    cell: (c) => (
      <div className="flex flex-col gap-1">
        <span className="font-mono text-xs">{c.inventory}</span>
        {c.inventory_missing && (
          <span className="self-start rounded-full bg-amber-50 px-2 py-0.5 text-xs font-medium text-amber-800 ring-1 ring-amber-600/25 ring-inset dark:bg-amber-500/10 dark:text-amber-300">
            Missing from inventory
          </span>
        )}
        {c.inventory_note && (
          <span className="text-muted-foreground text-xs">{c.inventory_note}</span>
        )}
      </div>
    ),
  },
]

const ORIGINS = [
  ['onboarded', 'Onboarded'],
  ['adopted', 'Adopted'],
] as const

export default function Clusters() {
  const { data: me } = useMe()
  const [params, setParams] = useSearchParams()
  const rawOrigin = params.get('origin') ?? ''
  const origin = ORIGINS.some(([v]) => v === rawOrigin) ? rawOrigin : ''
  const originId = useId()
  const list = useCursorList<Cluster>('/v1/clusters', { limit: 50, origin: origin || undefined })
  const argocd = useCursorList<ArgoCDInstance>('/v1/argocd-instances', { limit: 50 })
  const [filter, setFilter] = useState('')
  const [open, setOpen] = useState(false)

  const noArgo = !argocd.isLoading && !argocd.error && argocd.rows.length === 0
  const rows = list.rows.filter((c) =>
    matches(filter, c.name, c.env, c.provider, c.inventory, c.state, ...labelPairs(c)),
  )

  const header = (
    <PageHeader
      title="Clusters"
      subtitle="Every cluster that runtime-manager manages."
      actions={
        can(me, 'admin') &&
        !noArgo && (
          <>
            <Button asChild variant="outline">
              <Link to="/admin/adopt">Adopt clusters</Link>
            </Button>
            <Button onClick={() => setOpen(true)} disabled={argocd.isLoading}>
              Onboard cluster
            </Button>
          </>
        )
      }
    />
  )

  if (noArgo) {
    return (
      <>
        {header}
        <Card>
          <EmptyState
            icon={Server}
            title="Add an ArgoCD instance first"
            description="A cluster needs an ArgoCD instance before you can onboard it."
            action={
              can(me, 'admin') ? (
                <Button asChild>
                  <Link to="/admin/argocd">Add an ArgoCD instance</Link>
                </Button>
              ) : undefined
            }
          />
        </Card>
      </>
    )
  }

  return (
    <>
      {header}
      <div className="flex flex-col gap-4">
        <div className="flex flex-wrap items-start gap-4">
          <FilterBox value={filter} onChange={setFilter} label="Filter clusters" />
          <div className="flex items-center gap-2">
            <label htmlFor={originId} className="text-sm font-medium">
              Origin
            </label>
            <NativeSelect
              id={originId}
              value={origin}
              onChange={(e) =>
                setParams(e.target.value ? { origin: e.target.value } : {}, { replace: true })
              }
            >
              <option value="">All origins</option>
              {ORIGINS.map(([value, label]) => (
                <option key={value} value={value}>
                  {label}
                </option>
              ))}
            </NativeSelect>
          </div>
        </div>
        {list.error ? (
          <Problem error={list.error} onRetry={list.refetch} />
        ) : list.isLoading ? (
          <Skeleton aria-busy="true" className="h-40" />
        ) : (
          <Card className="py-0">
            <DataTable
              label="Clusters"
              columns={columns}
              rows={rows}
              rowKey={(c) => c.name ?? ''}
              empty={
                <EmptyState
                  icon={Server}
                  title={
                    filter
                      ? 'No loaded cluster matches'
                      : origin
                        ? 'No clusters match'
                        : 'No clusters yet'
                  }
                />
              }
            />
            <LoadMore hasMore={list.hasMore} loading={list.isLoadingMore} onClick={list.loadMore} />
          </Card>
        )}
      </div>
      <OnboardDialog
        open={open}
        onOpenChange={setOpen}
        instances={argocd.rows.map((i) => i.name)}
      />
    </>
  )
}
