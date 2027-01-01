import { useQuery } from '@tanstack/react-query'
import { useState } from 'react'
import { api } from '@/api/client'
import { usePollInterval } from '@/api/polling'
import type { components } from '@/api/schema'
import { DataTable, type Column } from '@/components/data-table'
import { EmptyState } from '@/components/empty-state'
import { PageHeader } from '@/components/page-header'
import { Problem } from '@/components/problem'
import { RelativeTime } from '@/components/relative-time'
import { Button } from '@/components/ui/button'
import { Card } from '@/components/ui/card'
import { Skeleton } from '@/components/ui/skeleton'
import { DeleteEventSinkDialog, EventSinkDialog } from './event-sink-dialog'

type Sink = components['schemas']['EventSinkStatus']

function Status({ sink }: { sink: Sink }) {
  if (sink.hidden) {
    return (
      <span className="whitespace-normal">
        Not used: the server config has a sink with the same name.
      </span>
    )
  }
  const failing = sink.pending > 0 && sink.last_error !== ''
  if (!failing && sink.dead === 0) {
    return (
      <span className="text-muted-foreground">
        {sink.last_delivered ? 'OK' : 'Nothing sent yet'}
      </span>
    )
  }
  return (
    <div className="flex max-w-72 min-w-32 flex-col gap-1 break-words whitespace-normal">
      {failing && <span className="text-destructive font-medium">Failing</span>}
      {sink.dead > 0 && <span>{sink.dead} not sent: given up after 24 hours</span>}
      {sink.last_error && <span className="text-destructive text-xs">{sink.last_error}</span>}
    </div>
  )
}

const COLUMNS: Column<Sink>[] = [
  {
    id: 'name',
    header: 'Name',
    cell: (s) => (
      <div className="flex max-w-56 min-w-32 flex-col gap-1 whitespace-normal">
        <span className="font-mono font-medium break-words">{s.name}</span>
        {/* A sink of a private build has no URL. */}
        <span className="text-muted-foreground font-mono text-xs break-all">{s.url || s.type}</span>
      </div>
    ),
  },
  {
    id: 'managed',
    header: 'Managed in',
    cell: (s) => (s.managed_in === 'api' ? 'UI' : 'Server config'),
  },
  {
    id: 'sends',
    header: 'Sends',
    cell: (s) =>
      s.types.length === 0 ? (
        'Every event'
      ) : (
        <ul className="font-mono text-xs">
          {s.types.map((t) => (
            <li key={t}>{t}</li>
          ))}
        </ul>
      ),
  },
  { id: 'last', header: 'Last sent', cell: (s) => <RelativeTime at={s.last_delivered} /> },
  { id: 'waiting', header: 'Waiting', cell: (s) => s.pending },
  { id: 'status', header: 'Status', cell: (s) => <Status sink={s} /> },
]

// What is open: the dialog that adds, one that edits by name, or one that deletes.
type Open = { add: true } | { edit: string } | { remove: Sink } | null

export default function Events() {
  const [open, setOpen] = useState<Open>(null)
  const close = () => setOpen(null)
  const interval = usePollInterval()
  const sinks = useQuery({
    queryKey: ['event-sinks'],
    queryFn: async () => (await api.GET('/v1/event-sinks')).data?.items ?? [],
    refetchInterval: interval,
    refetchIntervalInBackground: false,
  })
  const actions: Column<Sink> = {
    id: 'actions',
    header: 'Actions',
    cell: (s) =>
      s.managed_in === 'api' && (
        <div className="flex flex-wrap items-start gap-2">
          {/* A hidden one does nothing, so it can only be deleted. */}
          {!s.hidden && (
            <Button
              variant="outline"
              size="sm"
              aria-label={`Edit ${s.name}`}
              onClick={() => setOpen({ edit: s.name })}
            >
              Edit
            </Button>
          )}
          <Button
            variant="outline"
            size="sm"
            aria-label={`Delete ${s.name}`}
            onClick={() => setOpen({ remove: s })}
          >
            Delete
          </Button>
        </div>
      ),
  }
  return (
    <>
      <PageHeader
        breadcrumb={[{ label: 'Admin' }, { label: 'Events' }]}
        title="Events"
        subtitle="Webhooks that tell your own services when something happens, such as a failed change."
        actions={
          <Button size="sm" onClick={() => setOpen({ add: true })}>
            Add webhook
          </Button>
        }
      />
      {sinks.error ? (
        <Problem error={sinks.error} onRetry={() => void sinks.refetch()} />
      ) : !sinks.data ? (
        <Skeleton aria-busy="true" className="h-24" />
      ) : (
        <Card className="py-0">
          <DataTable
            label="Event webhooks"
            columns={[...COLUMNS, actions]}
            rows={sinks.data}
            // One of the UI and one of the config can have the same name.
            rowKey={(s) => `${s.managed_in}/${s.name}`}
            empty={<EmptyState title="No webhooks" />}
          />
        </Card>
      )}
      {open && 'add' in open && <EventSinkDialog onClose={close} />}
      {open && 'edit' in open && <EventSinkDialog name={open.edit} onClose={close} />}
      {open && 'remove' in open && <DeleteEventSinkDialog sink={open.remove} onClose={close} />}
    </>
  )
}
