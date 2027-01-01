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
import { DeleteInventoryDialog, InventoryDialog } from './inventory-dialog'
import { plural } from './source-parts'

type Inventory = components['schemas']['InventoryStatus']
type Source = components['schemas']['CatalogSourceStatus']
type Status = Inventory | Source

// The inventory and the catalog source answer with the same fields.
function columns<T extends Status>(what: 'cluster' | 'addon'): Column<T>[] {
  // An inventory has no revision.
  const revision: Column<T> = {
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
  }
  return [
    {
      id: 'name',
      header: 'Name',
      // The URL is here and not in a column of its own, so the actions fit on
      // the screen.
      cell: (s) => (
        <div className="flex max-w-56 min-w-32 flex-col gap-1 whitespace-normal">
          <span className="font-mono font-medium break-words">{s.name}</span>
          <span className="text-muted-foreground font-mono text-xs break-all">{s.url}</span>
        </div>
      ),
    },
    { id: 'type', header: 'Type', cell: (s) => s.type },
    {
      id: 'managed',
      header: 'Managed in',
      cell: (s) => (s.managed_in === 'api' ? 'UI' : 'Server config'),
    },
    ...(what === 'addon' ? [revision] : []),
    { id: 'attempt', header: 'Last attempt', cell: (s) => <RelativeTime at={s.last_attempt_at} /> },
    { id: 'success', header: 'Last success', cell: (s) => <RelativeTime at={s.last_success_at} /> },
    {
      id: 'error',
      header: 'Error',
      cell: (s) =>
        s.hidden ? (
          <span className="whitespace-normal">
            Not used: the server config has {what === 'cluster' ? 'an inventory' : 'a source'} with
            the same name.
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
  extra = [],
  actions,
}: {
  title: string
  what: 'cluster' | 'addon'
  query: { data?: T[]; error: unknown; refetch: () => unknown }
  emptyTitle: string
  extra?: Column<T>[]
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
            columns={[...columns<T>(what), ...extra]}
            rows={query.data}
            // One of the UI and one of the config can have the same name.
            rowKey={(s) => `${s.managed_in}/${s.name}`}
            empty={<EmptyState title={emptyTitle} />}
          />
        </Card>
      )}
    </section>
  )
}

// EditButtons are for what an admin added in the UI. A hidden one does nothing, so it
// can only be deleted.
function EditButtons({
  row,
  onEdit,
  onDelete,
}: {
  row: Status
  onEdit: () => void
  onDelete: () => void
}) {
  if (row.managed_in !== 'api') return null
  return (
    <>
      {!row.hidden && (
        <Button variant="outline" size="sm" aria-label={`Edit ${row.name}`} onClick={onEdit}>
          Edit
        </Button>
      )}
      <Button variant="outline" size="sm" aria-label={`Delete ${row.name}`} onClick={onDelete}>
        Delete
      </Button>
    </>
  )
}

// What is open: a dialog that adds, one that edits by name, or one that deletes.
type Open<T> = { add: true } | { edit: string } | { remove: T } | null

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
  const [source, setSource] = useState<Open<Source>>(null)
  const [inventory, setInventory] = useState<Open<Inventory>>(null)
  const interval = usePollInterval()
  // How many sources wait for their sync.
  const [syncing, setSyncing] = useState(0)
  const onWait = useCallback((on: boolean) => setSyncing((n) => n + (on ? 1 : -1)), [])
  const fast = usePollInterval(SYNC_POLL_MS)
  const inventories = useQuery({
    queryKey: ['inventories'],
    queryFn: async () => (await api.GET('/v1/inventories')).data?.items ?? [],
    // A new inventory has its first read in a few seconds.
    refetchInterval: (q) =>
      q.state.data?.some((s) => !s.hidden && !s.last_attempt_at) ? fast : interval,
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
        subtitle="Where clusters and addons come from."
      />
      <Section
        title="Inventories"
        what="cluster"
        query={inventories}
        emptyTitle="No inventories"
        actions={
          isAdmin && (
            <Button size="sm" onClick={() => setInventory({ add: true })}>
              Add inventory
            </Button>
          )
        }
        extra={[
          { id: 'use', header: 'Used by', cell: (i) => plural(i.clusters, 'cluster') },
          ...(isAdmin
            ? [
                {
                  id: 'actions',
                  header: 'Actions',
                  cell: (i: Inventory) => (
                    <div className="flex flex-wrap items-start gap-2">
                      <EditButtons
                        row={i}
                        onEdit={() => setInventory({ edit: i.name })}
                        onDelete={() => setInventory({ remove: i })}
                      />
                    </div>
                  ),
                },
              ]
            : []),
        ]}
      />
      <Section
        title="Catalog sources"
        what="addon"
        query={sources}
        emptyTitle="No catalog sources"
        actions={
          isAdmin && (
            <Button size="sm" onClick={() => setSource({ add: true })}>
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
                      <EditButtons
                        row={s}
                        onEdit={() => setSource({ edit: s.name })}
                        onDelete={() => setSource({ remove: s })}
                      />
                    </div>
                  ),
                },
              ]
            : []
        }
      />
      {inventory && 'add' in inventory && <InventoryDialog onClose={() => setInventory(null)} />}
      {inventory && 'edit' in inventory && (
        <InventoryDialog name={inventory.edit} onClose={() => setInventory(null)} />
      )}
      {inventory && 'remove' in inventory && (
        <DeleteInventoryDialog
          name={inventory.remove.name}
          clusters={inventory.remove.clusters}
          hidden={inventory.remove.hidden}
          onClose={() => setInventory(null)}
        />
      )}
      {source && 'add' in source && <SourceDialog onClose={() => setSource(null)} />}
      {source && 'edit' in source && (
        <SourceDialog name={source.edit} onClose={() => setSource(null)} />
      )}
      {source && 'remove' in source && (
        <DeleteSourceDialog
          name={source.remove.name}
          hidden={source.remove.hidden}
          onClose={() => setSource(null)}
        />
      )}
    </>
  )
}
