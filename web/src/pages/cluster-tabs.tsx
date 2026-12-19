import { useQuery } from '@tanstack/react-query'
import { Plus } from 'lucide-react'
import { useState, type ComponentProps } from 'react'
import { Link } from 'react-router'
import { api } from '@/api/client'
import { useCursorList } from '@/api/cursor-list'
import { usePollInterval } from '@/api/polling'
import type { components } from '@/api/schema'
import { DataTable, type Column } from '@/components/data-table'
import { EmptyState } from '@/components/empty-state'
import { LoadMore } from '@/components/load-more'
import { Problem } from '@/components/problem'
import { RelativeTime } from '@/components/relative-time'
import { healthOf, StatusBadge } from '@/components/status-badge'
import { Button } from '@/components/ui/button'
import { Card } from '@/components/ui/card'
import { Skeleton } from '@/components/ui/skeleton'
import { cn } from '@/lib/utils'
import { NamespaceDialog, StopManagingDialog } from './namespace-dialogs'

type Instance = components['schemas']['Instance']
type Namespace = components['schemas']['Namespace']
type Operation = components['schemas']['Operation']
type AuditEntry = components['schemas']['AuditEntry']
type Orphan = components['schemas']['Orphan']

const instanceHref = (c: string, n: string) =>
  `/clusters/${encodeURIComponent(c)}/instances/${encodeURIComponent(n)}`

// CursorTable is one tab: a list that pages with "Load more".
function CursorTable<T>({
  path,
  params,
  label,
  columns,
  rowKey,
  rowProps,
  sort,
  emptyTitle,
}: {
  path: string
  params: Record<string, string | number>
  label: string
  columns: Column<T>[]
  rowKey: (row: T) => string
  rowProps?: (row: T) => ComponentProps<'tr'>
  // sort orders the rows that are loaded so far.
  sort?: (rows: T[]) => T[]
  emptyTitle: string
}) {
  const list = useCursorList<T>(path, { ...params, limit: 50 })
  if (list.error) return <Problem error={list.error} onRetry={list.refetch} />
  if (list.isLoading) return <Skeleton aria-busy="true" className="h-40" />
  return (
    <Card className="py-0">
      <DataTable
        label={label}
        columns={columns}
        rows={sort ? sort(list.rows) : list.rows}
        rowKey={rowKey}
        rowProps={rowProps}
        empty={<EmptyState title={emptyTitle} />}
      />
      <LoadMore hasMore={list.hasMore} loading={list.isLoadingMore} onClick={list.loadMore} />
    </Card>
  )
}

export function InstancesTab({
  cluster,
  canWrite,
  onUninstall,
}: {
  cluster: string
  canWrite: boolean
  onUninstall: (instance: string) => void
}) {
  const columns: Column<Instance>[] = [
    {
      id: 'name',
      header: 'Name',
      cell: (i) => (
        <Link
          to={instanceHref(cluster, i.instance ?? '')}
          className="font-mono font-medium underline-offset-4 hover:underline"
        >
          {i.instance}
        </Link>
      ),
    },
    { id: 'addon', header: 'Addon', cell: (i) => <span className="font-mono">{i.addon}</span> },
    {
      id: 'version',
      header: 'Version',
      cell: (i) => <span className="font-mono">{i.version}</span>,
    },
    { id: 'state', header: 'State', cell: (i) => <StatusBadge value={i.state ?? ''} /> },
    {
      id: 'health',
      header: 'Health',
      cell: (i) => <StatusBadge value={healthOf(i)} kind="health" />,
    },
  ]
  if (canWrite) {
    columns.push({
      id: 'actions',
      header: 'Actions',
      cell: (i) => (
        <Button
          variant="outline"
          size="sm"
          aria-label={`Uninstall ${i.instance}`}
          onClick={() => onUninstall(i.instance ?? '')}
        >
          Uninstall
        </Button>
      ),
    })
  }
  return (
    <CursorTable<Instance>
      path="/v1/clusters/{c}/instances"
      params={{ c: cluster }}
      label="Instances"
      columns={columns}
      rowKey={(i) => i.instance ?? ''}
      emptyTitle="No instances on this cluster"
    />
  )
}

const pairs = (m?: Record<string, string>) => Object.entries(m ?? {}).map(([k, v]) => `${k}=${v}`)

function Pairs({ map }: { map?: Record<string, string> }) {
  return (
    <ul className="flex flex-wrap gap-1">
      {pairs(map).map((p) => (
        <li key={p} className="bg-muted rounded px-1.5 py-0.5 font-mono text-xs">
          {p}
        </li>
      ))}
    </ul>
  )
}

// managedFirst puts the managed namespaces first, then sorts by name.
const managedFirst = (rows: Namespace[]) =>
  [...rows].sort(
    (a, b) =>
      Number(a.desired === false) - Number(b.desired === false) ||
      (a.name ?? '').localeCompare(b.name ?? ''),
  )

type NamespaceAction =
  { kind: 'create' } | { kind: 'edit'; row: Namespace } | { kind: 'stop'; name: string }

export function NamespacesTab({ cluster, canWrite }: { cluster: string; canWrite: boolean }) {
  const [action, setAction] = useState<NamespaceAction | null>(null)
  const close = () => setAction(null)
  const columns: Column<Namespace>[] = [
    { id: 'name', header: 'Name', cell: (n) => <span className="font-mono">{n.name}</span> },
    { id: 'labels', header: 'Labels', cell: (n) => <Pairs map={n.labels} /> },
    { id: 'annotations', header: 'Annotations', cell: (n) => <Pairs map={n.annotations} /> },
    {
      id: 'state',
      header: 'State',
      cell: (n) => (n.desired === false ? 'Not managed' : 'Managed'),
    },
  ]
  if (canWrite) {
    columns.push({
      id: 'actions',
      header: 'Actions',
      cell: (n) => {
        const name = n.name ?? ''
        if (n.desired === false) {
          return (
            <Button
              variant="outline"
              size="sm"
              aria-label={`Manage again ${name}`}
              onClick={() => setAction({ kind: 'edit', row: n })}
            >
              Manage again
            </Button>
          )
        }
        return (
          <div className="flex gap-2">
            <Button
              variant="outline"
              size="sm"
              aria-label={`Edit ${name}`}
              onClick={() => setAction({ kind: 'edit', row: n })}
            >
              Edit
            </Button>
            <Button
              variant="outline"
              size="sm"
              aria-label={`Stop managing ${name}`}
              onClick={() => setAction({ kind: 'stop', name })}
            >
              Stop managing
            </Button>
          </div>
        )
      },
    })
  }
  return (
    <div className="flex flex-col gap-3">
      <div className="flex items-start justify-between gap-4">
        <p className="text-muted-foreground text-sm">
          runtime-manager makes a managed namespace on the cluster and sets its labels and
          annotations. runtime-manager never deletes a namespace.
        </p>
        {canWrite && (
          <Button size="sm" onClick={() => setAction({ kind: 'create' })}>
            <Plus aria-hidden="true" /> Create namespace
          </Button>
        )}
      </div>
      <CursorTable<Namespace>
        path="/v1/clusters/{c}/namespaces"
        params={{ c: cluster }}
        label="Namespaces"
        columns={columns}
        rowKey={(n) => n.name ?? ''}
        rowProps={(n) => ({
          'data-managed': String(n.desired !== false),
          className: cn(n.desired === false && 'text-muted-foreground'),
        })}
        sort={managedFirst}
        emptyTitle="No namespaces"
      />
      {canWrite && action?.kind === 'create' && (
        <NamespaceDialog cluster={cluster} onClose={close} />
      )}
      {canWrite && action?.kind === 'edit' && (
        <NamespaceDialog cluster={cluster} existing={action.row} onClose={close} />
      )}
      {canWrite && action?.kind === 'stop' && (
        <StopManagingDialog cluster={cluster} name={action.name} onClose={close} />
      )}
    </div>
  )
}

type Capability = { instance: string; addon: string; version: string }

export function CapabilitiesTab({ cluster }: { cluster: string }) {
  const interval = usePollInterval()
  const q = useQuery({
    queryKey: ['capabilities', cluster],
    queryFn: async () => {
      const { data } = await api.GET('/v1/clusters/{c}/capabilities', {
        params: { path: { c: cluster } },
      })
      return data?.categories ?? {}
    },
    refetchInterval: interval,
    refetchIntervalInBackground: false,
  })
  if (q.error) return <Problem error={q.error} onRetry={() => void q.refetch()} />
  if (!q.data) return <Skeleton aria-busy="true" className="h-40" />
  const rows = Object.entries(q.data as Record<string, Capability[]>).sort(([a], [b]) =>
    a.localeCompare(b),
  )
  const columns: Column<[string, Capability[]]>[] = [
    {
      id: 'category',
      header: 'Category',
      cell: ([name]) => <span className="font-medium">{name}</span>,
    },
    {
      id: 'instances',
      header: 'Healthy instances',
      cell: ([, items]) => (
        <ul className="flex flex-wrap gap-x-4 gap-y-1">
          {items.map((i) => (
            <li key={i.instance}>
              <Link
                to={instanceHref(cluster, i.instance)}
                className="font-mono underline-offset-4 hover:underline"
              >
                {i.instance}
              </Link>{' '}
              <span className="text-muted-foreground font-mono text-xs">
                {i.addon} {i.version}
              </span>
            </li>
          ))}
        </ul>
      ),
    },
  ]
  return (
    <Card className="py-0">
      <DataTable
        label="Capabilities"
        columns={columns}
        rows={rows}
        rowKey={([name]) => name}
        empty={
          <EmptyState
            title="No capabilities yet"
            description="A category shows here when it has a healthy instance."
          />
        }
      />
    </Card>
  )
}

export function OperationsTab({ cluster }: { cluster: string }) {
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
      id: 'instance',
      header: 'Instance',
      cell: (o) => <span className="font-mono">{o.instance}</span>,
    },
    {
      id: 'state',
      header: 'State',
      cell: (o) => <StatusBadge value={o.state ?? ''} kind="operation" />,
    },
    { id: 'message', header: 'Message', cell: (o) => o.message },
    { id: 'created', header: 'Created', cell: (o) => <RelativeTime at={o.created_at} /> },
  ]
  return (
    <CursorTable<Operation>
      path="/v1/operations"
      params={{ cluster }}
      label="Operations"
      columns={columns}
      rowKey={(o) => o.id ?? ''}
      emptyTitle="No operations for this cluster"
    />
  )
}

export function ActivityTab({ cluster }: { cluster: string }) {
  const columns: Column<AuditEntry>[] = [
    { id: 'at', header: 'When', cell: (a) => <RelativeTime at={a.at} /> },
    { id: 'actor', header: 'Actor', cell: (a) => a.actor },
    {
      id: 'action',
      header: 'Action',
      cell: (a) => <span className="font-medium">{a.action}</span>,
    },
    {
      id: 'object',
      header: 'Object',
      cell: (a) => <span className="font-mono">{`${a.object_kind}/${a.object_key}`}</span>,
    },
  ]
  return (
    <CursorTable<AuditEntry>
      path="/v1/audit"
      params={{ object: `cluster/${cluster}` }}
      label="Activity"
      columns={columns}
      rowKey={(a) => String(a.id)}
      emptyTitle="No activity yet"
    />
  )
}

export function OrphansTab({ cluster }: { cluster: string }) {
  const columns: Column<Orphan>[] = [
    { id: 'name', header: 'Application', cell: (o) => <span className="font-mono">{o.name}</span> },
    { id: 'argocd', header: 'ArgoCD instance', cell: (o) => o.argocd_instance },
    { id: 'project', header: 'Project', cell: (o) => o.project },
    { id: 'first', header: 'First seen', cell: (o) => <RelativeTime at={o.first_seen} /> },
    { id: 'last', header: 'Last seen', cell: (o) => <RelativeTime at={o.last_seen} /> },
  ]
  return (
    <CursorTable<Orphan>
      path="/v1/orphans"
      params={{ cluster }}
      label="Orphans"
      columns={columns}
      rowKey={(o) => `${o.argocd_instance}/${o.project}/${o.name}`}
      emptyTitle="No orphan Applications"
    />
  )
}
