import { useMutation, useQuery } from '@tanstack/react-query'
import { useCallback, useEffect, useState } from 'react'
import { api } from '@/api/client'
import { usePollInterval } from '@/api/polling'
import type { components } from '@/api/schema'
import { useMe } from '@/api/session'
import { DataTable, type Column } from '@/components/data-table'
import { EmptyState } from '@/components/empty-state'
import { PageHeader } from '@/components/page-header'
import { Problem } from '@/components/problem'
import { RelativeTime } from '@/components/relative-time'
import { Button } from '@/components/ui/button'
import { Card } from '@/components/ui/card'
import { Skeleton } from '@/components/ui/skeleton'
import { can } from '@/lib/roles'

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
  extra = [],
}: {
  title: string
  what: 'cluster' | 'addon'
  query: { data?: T[]; error: unknown; refetch: () => unknown }
  emptyTitle: string
  extra?: Column<T>[]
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
            columns={[...columns<T>(what), ...extra]}
            rows={query.data}
            rowKey={(s) => s.name ?? ''}
            empty={<EmptyState title={emptyTitle} />}
          />
        </Card>
      )}
    </section>
  )
}

const SYNC_POLL_MS = 5_000
const SYNC_WAIT_MS = 60_000

// SyncButton asks for a sync, then waits until the source has a new attempt,
// at most a minute. onWait tells the page to read the list more often.
function SyncButton({ source, onWait }: { source: Source; onWait: (on: boolean) => void }) {
  // The last attempt at the time of the click. undefined: not waiting.
  const [before, setBefore] = useState<string | null | undefined>()
  const attempt = source.last_attempt_at ?? null
  const waiting = before !== undefined && before === attempt
  const mutation = useMutation({
    mutationFn: async () => {
      await api.POST('/v1/catalog-sources/{s}:sync', { params: { path: { s: source.name } } })
    },
    onSuccess: () => setBefore(attempt),
  })
  useEffect(() => {
    if (!waiting) return
    onWait(true)
    const timer = setTimeout(() => setBefore(undefined), SYNC_WAIT_MS)
    return () => {
      clearTimeout(timer)
      onWait(false)
    }
  }, [waiting, onWait])
  return (
    <div className="flex flex-col items-start gap-1">
      <Button
        variant="outline"
        size="sm"
        aria-label={`Sync now ${source.name}`}
        disabled={waiting || mutation.isPending}
        onClick={() => mutation.mutate()}
      >
        Sync now
      </Button>
      {waiting && (
        <span role="status" className="text-muted-foreground text-xs">
          Sync asked
        </span>
      )}
      {mutation.error && <Problem error={mutation.error} />}
    </div>
  )
}

export default function Sources() {
  const { data: me } = useMe()
  const interval = usePollInterval()
  // How many sources wait for their sync.
  const [syncing, setSyncing] = useState(0)
  const onWait = useCallback((on: boolean) => setSyncing((n) => n + (on ? 1 : -1)), [])
  const fast = usePollInterval(SYNC_POLL_MS)
  const inventories = useQuery({
    queryKey: ['inventories'],
    queryFn: async () => (await api.GET('/v1/inventories')).data?.items ?? [],
    refetchInterval: interval,
    refetchIntervalInBackground: false,
  })
  const sources = useQuery({
    queryKey: ['catalog-sources'],
    queryFn: async () => (await api.GET('/v1/catalog-sources')).data?.items ?? [],
    refetchInterval: syncing > 0 ? fast : interval,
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
        extra={
          can(me, 'admin')
            ? [
                {
                  id: 'actions',
                  header: 'Actions',
                  cell: (s) => <SyncButton source={s} onWait={onWait} />,
                },
              ]
            : []
        }
      />
    </>
  )
}
