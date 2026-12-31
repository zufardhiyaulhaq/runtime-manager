import { useMutation, useQuery } from '@tanstack/react-query'
import { useCallback, useEffect, useState, type ReactNode } from 'react'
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
import { DeleteSourceDialog, SourceDialog } from './catalog-source-dialog'

type Inventory = components['schemas']['InventoryStatus']
type Source = components['schemas']['CatalogSourceStatus']
type Status = Inventory | Source

// The inventory and the catalog source answer with the same fields.
function columns<T extends Status>(
  what: 'cluster' | 'addon',
  managed: Column<T>[] = [],
): Column<T>[] {
  return [
    {
      id: 'name',
      header: 'Name',
      // The URL is here and not in a column of its own, so the actions fit on
      // the screen.
      cell: (s) => (
        <div className="flex max-w-56 min-w-32 flex-col gap-1 whitespace-normal">
          <span className="font-mono font-medium break-words">{s.name}</span>
          {'url' in s && (
            <span className="text-muted-foreground font-mono text-xs break-all">{s.url}</span>
          )}
        </div>
      ),
    },
    { id: 'type', header: 'Type', cell: (s) => s.type },
    ...managed,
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
        'hidden' in s && s.hidden ? (
          <span className="whitespace-normal">
            Not used: the server config has a source with the same name.
          </span>
        ) : s.error ? (
          <span className="text-destructive block max-w-72 min-w-32 break-words whitespace-normal">
            {s.error}
          </span>
        ) : (
          <span className="text-muted-foreground">{s.last_attempt_at ? 'OK' : 'Not read yet'}</span>
        ),
    },
    {
      id: 'errors',
      header: what === 'cluster' ? 'Cluster errors' : 'Addon errors',
      cell: (s) => {
        const rows = Object.entries(s.errors ?? {})
        if (rows.length === 0) return <span className="text-muted-foreground">none</span>
        return (
          <ul className="flex max-w-72 min-w-40 flex-col gap-1 break-words whitespace-normal">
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
  managed = [],
  extra = [],
  rowKey = (s) => s.name,
  actions,
}: {
  title: string
  what: 'cluster' | 'addon'
  query: { data?: T[]; error: unknown; refetch: () => unknown }
  emptyTitle: string
  managed?: Column<T>[]
  extra?: Column<T>[]
  rowKey?: (s: T) => string
  actions?: ReactNode
}) {
  return (
    <section className="mb-8">
      <div className="mb-2 flex flex-wrap items-center justify-between gap-2">
        <h2 className="text-lg font-semibold">{title}</h2>
        {actions}
      </div>
      {query.error ? (
        <Problem error={query.error} onRetry={() => void query.refetch()} />
      ) : !query.data ? (
        <Skeleton aria-busy="true" className="h-24" />
      ) : (
        <Card className="py-0">
          <DataTable
            label={title}
            columns={[...columns<T>(what, managed), ...extra]}
            rows={query.data}
            rowKey={rowKey}
            empty={<EmptyState title={emptyTitle} />}
          />
        </Card>
      )}
    </section>
  )
}

const MANAGED: Column<Source>[] = [
  {
    id: 'managed',
    header: 'Managed in',
    cell: (s) => (s.managed_in === 'api' ? 'UI' : 'Server config'),
  },
]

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
  const isAdmin = can(me, 'admin')
  const [adding, setAdding] = useState(false)
  const [editing, setEditing] = useState<string | null>(null)
  const [deleting, setDeleting] = useState<Source | null>(null)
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
    // A new source has its first sync in a few seconds.
    refetchInterval: (q) =>
      syncing > 0 || q.state.data?.some((s) => !s.hidden && !s.last_attempt_at) ? fast : interval,
    refetchIntervalInBackground: false,
  })
  return (
    <>
      <PageHeader
        breadcrumb={[{ label: 'Admin' }, { label: 'Sources' }]}
        title="Sources"
        subtitle="Where clusters and addons come from. Inventories are set in the server config."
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
        emptyTitle="No catalog sources"
        managed={MANAGED}
        // A source of the UI and one of the config can have the same name.
        rowKey={(s) => `${s.managed_in}/${s.name}`}
        actions={
          isAdmin && (
            <Button size="sm" onClick={() => setAdding(true)}>
              Add source
            </Button>
          )
        }
        extra={
          isAdmin
            ? [
                {
                  id: 'actions',
                  header: 'Actions',
                  cell: (s) => (
                    <div className="flex flex-wrap items-start gap-2">
                      {!s.hidden && <SyncButton source={s} onWait={onWait} />}
                      {s.managed_in === 'api' && !s.hidden && (
                        <Button
                          variant="outline"
                          size="sm"
                          aria-label={`Edit ${s.name}`}
                          onClick={() => setEditing(s.name)}
                        >
                          Edit
                        </Button>
                      )}
                      {s.managed_in === 'api' && (
                        <Button
                          variant="outline"
                          size="sm"
                          aria-label={`Delete ${s.name}`}
                          onClick={() => setDeleting(s)}
                        >
                          Delete
                        </Button>
                      )}
                    </div>
                  ),
                },
              ]
            : []
        }
      />
      {adding && <SourceDialog onClose={() => setAdding(false)} />}
      {editing !== null && <SourceDialog name={editing} onClose={() => setEditing(null)} />}
      {deleting !== null && (
        <DeleteSourceDialog
          name={deleting.name}
          hidden={deleting.hidden}
          onClose={() => setDeleting(null)}
        />
      )}
    </>
  )
}
