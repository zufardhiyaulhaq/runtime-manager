import { useQuery } from '@tanstack/react-query'
import { api } from '@/api/client'
import { usePollInterval } from '@/api/polling'
import type { components } from '@/api/schema'
import { DataTable, type Column } from '@/components/data-table'
import { EmptyState } from '@/components/empty-state'
import { PageHeader } from '@/components/page-header'
import { Problem } from '@/components/problem'
import { RelativeTime } from '@/components/relative-time'
import { Card } from '@/components/ui/card'
import { Skeleton } from '@/components/ui/skeleton'

type Inventory = components['schemas']['InventoryStatus']
type Source = components['schemas']['CatalogSourceStatus']
type Status = Inventory | Source

// The inventory and the catalog source answer with the same fields.
function columns<T extends Status>(what: 'cluster' | 'addon'): Column<T>[] {
  return [
    {
      id: 'name',
      header: 'Name',
      cell: (s) => <span className="font-mono font-medium">{s.name}</span>,
    },
    { id: 'type', header: 'Type', cell: (s) => s.type },
    {
      id: 'revision',
      header: 'Revision',
      cell: (s) =>
        s.revision ? (
          <span title={s.revision} className="block max-w-64 truncate font-mono text-xs">
            {/* Only a commit is still clear when it is cut. */}
            {s.type === 'git' ? s.revision.slice(0, 7) : s.revision}
          </span>
        ) : (
          <span className="text-muted-foreground">none</span>
        ),
    },
    { id: 'attempt', header: 'Last attempt', cell: (s) => <RelativeTime at={s.last_attempt_at} /> },
    { id: 'success', header: 'Last success', cell: (s) => <RelativeTime at={s.last_success_at} /> },
    {
      id: 'error',
      header: 'Error',
      cell: (s) =>
        s.error ? (
          <span className="text-destructive">{s.error}</span>
        ) : (
          <span className="text-muted-foreground">OK</span>
        ),
    },
    {
      id: 'errors',
      header: what === 'cluster' ? 'Cluster errors' : 'Addon errors',
      cell: (s) => {
        const rows = Object.entries(s.errors ?? {})
        if (rows.length === 0) return <span className="text-muted-foreground">none</span>
        return (
          <ul className="flex flex-col gap-1">
            {rows.map(([k, v]) => (
              <li key={k} className="text-xs">
                <span className="font-mono font-medium">{k}</span>{' '}
                <span className="text-destructive">{v}</span>
              </li>
            ))}
          </ul>
        )
      },
    },
  ]
}

function Section<T extends Status>({
  title,
  what,
  query,
  emptyTitle,
}: {
  title: string
  what: 'cluster' | 'addon'
  query: { data?: T[]; error: unknown; refetch: () => unknown }
  emptyTitle: string
}) {
  return (
    <section className="mb-8">
      <h2 className="mb-2 text-lg font-semibold">{title}</h2>
      {query.error ? (
        <Problem error={query.error} onRetry={() => void query.refetch()} />
      ) : !query.data ? (
        <Skeleton aria-busy="true" className="h-24" />
      ) : (
        <Card className="py-0">
          <DataTable
            label={title}
            columns={columns<T>(what)}
            rows={query.data}
            rowKey={(s) => s.name ?? ''}
            empty={<EmptyState title={emptyTitle} />}
          />
        </Card>
      )}
    </section>
  )
}

export default function Sources() {
  const interval = usePollInterval()
  const inventories = useQuery({
    queryKey: ['inventories'],
    queryFn: async () => (await api.GET('/v1/inventories')).data?.items ?? [],
    refetchInterval: interval,
    refetchIntervalInBackground: false,
  })
  const sources = useQuery({
    queryKey: ['catalog-sources'],
    queryFn: async () => (await api.GET('/v1/catalog-sources')).data?.items ?? [],
    refetchInterval: interval,
    refetchIntervalInBackground: false,
  })
  return (
    <>
      <PageHeader
        breadcrumb={[{ label: 'Admin' }, { label: 'Sources' }]}
        title="Sources"
        subtitle="Where clusters and addons come from. Both are set in the server config."
      />
      <Section
        title="Inventories"
        what="cluster"
        query={inventories}
        emptyTitle="No inventories are configured"
      />
      <Section
        title="Catalog sources"
        what="addon"
        query={sources}
        emptyTitle="No catalog sources are configured"
      />
    </>
  )
}
