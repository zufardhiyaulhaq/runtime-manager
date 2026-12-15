import { useState } from 'react'
import { Link, useNavigate } from 'react-router'
import { useCursorList } from '@/api/cursor-list'
import { useMe } from '@/api/session'
import type { components } from '@/api/schema'
import { DataTable, type Column } from '@/components/data-table'
import { EmptyState } from '@/components/empty-state'
import { LoadMore } from '@/components/load-more'
import { PageHeader } from '@/components/page-header'
import { Problem } from '@/components/problem'
import { Button } from '@/components/ui/button'
import { Card } from '@/components/ui/card'
import { Skeleton } from '@/components/ui/skeleton'
import { can } from '@/lib/roles'
import { AddonDialog } from './catalog-dialogs'
import { ownershipOf, useCatalogSources } from './queries'

type Addon = components['schemas']['Addon']

const READ_ONLY = 'Read only. Only an admin can change the catalog.'

export default function Addons() {
  const { data: me } = useMe()
  const navigate = useNavigate()
  const isAdmin = can(me, 'admin')
  const [creating, setCreating] = useState(false)
  const list = useCursorList<Addon>('/v1/addons', { limit: 50 })
  const sources = useCatalogSources()
  const names = sources.data?.map((s) => s.name ?? '')

  const columns: Column<Addon>[] = [
    {
      id: 'name',
      header: 'Name',
      cell: (a) => (
        <Link
          to={`/admin/addons/${encodeURIComponent(a.name ?? '')}`}
          className="font-mono font-medium underline-offset-4 hover:underline"
        >
          {a.name}
        </Link>
      ),
    },
    { id: 'category', header: 'Category', cell: (a) => a.category },
    { id: 'type', header: 'Type', cell: (a) => a.type },
    {
      id: 'ns',
      header: 'Namespace',
      cell: (a) => <span className="font-mono">{a.target_namespace}</span>,
    },
    {
      id: 'source',
      header: 'Source',
      cell: (a) => {
        const o = ownershipOf(a, names)
        return (
          <span className="flex flex-wrap items-center gap-2">
            <span className="font-mono">{a.source || 'api'}</span>
            {o === 'owned' && sources.data && (
              <span className="bg-muted rounded px-1.5 py-0.5 text-xs">Owned by a source</span>
            )}
            {o === 'released' && (
              <span className="rounded bg-amber-50 px-1.5 py-0.5 text-xs text-amber-800 dark:bg-amber-500/10 dark:text-amber-300">
                Released
              </span>
            )}
          </span>
        )
      },
    },
  ]

  return (
    <>
      <PageHeader
        breadcrumb={[{ label: 'Admin' }, { label: 'Catalog' }]}
        title="Catalog"
        subtitle={isAdmin ? undefined : READ_ONLY}
        actions={isAdmin && <Button onClick={() => setCreating(true)}>Create addon</Button>}
      />
      {list.error ? (
        <Problem error={list.error} onRetry={list.refetch} />
      ) : list.isLoading ? (
        <Skeleton aria-busy="true" className="h-40" />
      ) : (
        <Card className="py-0">
          <DataTable
            label="Addons"
            columns={columns}
            rows={list.rows}
            rowKey={(a) => a.name ?? ''}
            empty={<EmptyState title="No addons yet" />}
          />
          <LoadMore hasMore={list.hasMore} loading={list.isLoadingMore} onClick={list.loadMore} />
        </Card>
      )}
      {creating && (
        <AddonDialog
          onClose={() => setCreating(false)}
          onDone={(n) => void navigate(`/admin/addons/${encodeURIComponent(n)}`)}
        />
      )}
    </>
  )
}
