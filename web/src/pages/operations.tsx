import { ListChecks } from 'lucide-react'
import { Link, useSearchParams } from 'react-router'
import { useCursorList } from '@/api/cursor-list'
import type { components } from '@/api/schema'
import { DataTable, type Column } from '@/components/data-table'
import { EmptyState } from '@/components/empty-state'
import { LoadMore } from '@/components/load-more'
import { PageHeader } from '@/components/page-header'
import { Problem } from '@/components/problem'
import { RelativeTime } from '@/components/relative-time'
import { StatusBadge } from '@/components/status-badge'
import { Card } from '@/components/ui/card'
import { Input } from '@/components/ui/input'
import { Skeleton } from '@/components/ui/skeleton'

type Operation = components['schemas']['Operation']

export const STATES = [
  'RUNNING',
  'WAITING_APPROVAL',
  'SUCCEEDED',
  'FAILED',
  'SUPERSEDED',
  'CANCELLED',
] as const

const columns: Column<Operation>[] = [
  {
    id: 'kind',
    header: 'Kind',
    cell: (o) => (
      <Link
        to={`/operations/${encodeURIComponent(o.id ?? '')}`}
        className="font-medium underline-offset-4 hover:underline"
      >
        {o.kind}
      </Link>
    ),
  },
  {
    id: 'cluster',
    header: 'Cluster',
    cell: (o) => (
      <Link
        to={`/clusters/${encodeURIComponent(o.cluster ?? '')}`}
        className="font-mono underline-offset-4 hover:underline"
      >
        {o.cluster}
      </Link>
    ),
  },
  {
    id: 'instance',
    header: 'Instance',
    cell: (o) => <span className="font-mono">{o.instance}</span>,
  },
  {
    id: 'state',
    header: 'State',
    cell: (o) => <StatusBadge value={o.state ?? ''} kind="operation" />,
  },
  {
    id: 'message',
    header: 'Message',
    cell: (o) => o.message,
    className: 'max-w-sm break-words whitespace-normal',
  },
  { id: 'created', header: 'Created', cell: (o) => <RelativeTime at={o.created_at} /> },
]

export default function Operations() {
  const [params, setParams] = useSearchParams()
  const cluster = params.get('cluster') ?? ''
  const rawState = params.get('state') ?? ''
  const state = (STATES as readonly string[]).includes(rawState) ? rawState : ''
  const list = useCursorList<Operation>('/v1/operations', {
    limit: 50,
    cluster: cluster || undefined,
    state: state || undefined,
  })

  const set = (key: string, value: string) =>
    setParams(
      (prev) => {
        const next = new URLSearchParams(prev)
        if (value) next.set(key, value)
        else next.delete(key)
        return next
      },
      { replace: true },
    )

  return (
    <>
      <PageHeader
        title="Operations"
        subtitle="Every change runtime-manager has made or is making."
      />
      <div className="flex flex-col gap-4">
        <div className="flex flex-wrap items-end gap-4">
          <div className="flex flex-col gap-1">
            <label htmlFor="op-cluster" className="text-sm font-medium">
              Cluster
            </label>
            <Input
              id="op-cluster"
              value={cluster}
              onChange={(e) => set('cluster', e.target.value)}
              autoComplete="off"
              className="max-w-xs font-mono"
            />
          </div>
          <div className="flex flex-col gap-1">
            <label htmlFor="op-state" className="text-sm font-medium">
              State
            </label>
            <select
              id="op-state"
              value={state}
              onChange={(e) => set('state', e.target.value)}
              className="border-input bg-background h-9 rounded-md border px-3 text-sm"
            >
              <option value="">All states</option>
              {STATES.map((s) => (
                <option key={s} value={s}>
                  {s}
                </option>
              ))}
            </select>
          </div>
        </div>
        {list.error ? (
          <Problem error={list.error} onRetry={list.refetch} />
        ) : list.isLoading ? (
          <Skeleton aria-busy="true" className="h-40" />
        ) : (
          <Card className="py-0">
            <DataTable
              label="Operations"
              columns={columns}
              rows={list.rows}
              rowKey={(o) => o.id ?? ''}
              empty={
                <EmptyState
                  icon={ListChecks}
                  title={cluster || state ? 'No operations match' : 'No operations yet'}
                />
              }
            />
            <LoadMore hasMore={list.hasMore} loading={list.isLoadingMore} onClick={list.loadMore} />
          </Card>
        )}
      </div>
    </>
  )
}
