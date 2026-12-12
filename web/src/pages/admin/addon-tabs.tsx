import type { UseQueryResult } from '@tanstack/react-query'
import { useState } from 'react'
import { useCursorList } from '@/api/cursor-list'
import type { components } from '@/api/schema'
import { DataTable, type Column } from '@/components/data-table'
import { EmptyState } from '@/components/empty-state'
import { LoadMore } from '@/components/load-more'
import { Problem } from '@/components/problem'
import { RelativeTime } from '@/components/relative-time'
import { StatusBadge } from '@/components/status-badge'
import { Button } from '@/components/ui/button'
import { Card } from '@/components/ui/card'
import { Skeleton } from '@/components/ui/skeleton'
import {
  AddOverlayDialog,
  AddVersionDialog,
  DeleteOverlayDialog,
  DeleteVersionDialog,
  EditOverlayDialog,
  EditVersionDialog,
} from './catalog-dialogs'

type AddonVersion = components['schemas']['AddonVersion']
type Overlay = components['schemas']['Overlay']
type AuditEntry = components['schemas']['AuditEntry']

type Dialog = { kind: 'add' | 'edit' | 'delete'; name: string } | null

export function VersionsTab({
  addon,
  query,
  isAdmin,
  owned,
}: {
  addon: string
  query: UseQueryResult<AddonVersion[]>
  isAdmin: boolean
  owned: boolean
}) {
  const [dialog, setDialog] = useState<Dialog>(null)
  if (query.error) return <Problem error={query.error} onRetry={() => void query.refetch()} />
  if (!query.data) return <Skeleton aria-busy="true" className="h-40" />

  // An owned addon allows one write: delete a version that is missing.
  const canEdit = isAdmin && !owned
  const canDelete = (v: AddonVersion) => isAdmin && (!owned || v.status === 'missing')
  const columns: Column<AddonVersion>[] = [
    {
      id: 'version',
      header: 'Version',
      cell: (v) => <span className="font-mono">{v.version}</span>,
    },
    {
      id: 'status',
      header: 'Status',
      cell: (v) => <StatusBadge value={v.status ?? ''} kind="version" />,
    },
    {
      id: 'chart',
      header: 'Chart',
      cell: (v) => (
        <span className="font-mono text-xs">
          {v.artifact?.chart} {v.artifact?.target_revision}
        </span>
      ),
    },
    {
      id: 'k8s',
      header: 'Kubernetes',
      cell: (v) => (
        <span className="font-mono text-xs">
          {v.k8s_min || v.k8s_max ? `${v.k8s_min || '*'} to ${v.k8s_max || '*'}` : 'any'}
        </span>
      ),
    },
  ]
  if (isAdmin) {
    columns.push({
      id: 'actions',
      header: 'Actions',
      cell: (v) => (
        <span className="flex gap-2">
          {canEdit && (
            <Button
              variant="outline"
              size="sm"
              aria-label={`Edit ${v.version}`}
              onClick={() => setDialog({ kind: 'edit', name: v.version ?? '' })}
            >
              Edit
            </Button>
          )}
          {canDelete(v) && (
            <Button
              variant="outline"
              size="sm"
              aria-label={`Delete ${v.version}`}
              onClick={() => setDialog({ kind: 'delete', name: v.version ?? '' })}
            >
              Delete
            </Button>
          )}
        </span>
      ),
    })
  }
  const close = () => setDialog(null)
  return (
    <div className="flex flex-col gap-3">
      {canEdit && (
        <div>
          <Button onClick={() => setDialog({ kind: 'add', name: '' })}>Add version</Button>
        </div>
      )}
      <Card className="py-0">
        <DataTable
          label="Versions"
          columns={columns}
          rows={query.data}
          rowKey={(v) => v.version ?? ''}
          empty={<EmptyState title="No versions yet" />}
        />
      </Card>
      {dialog?.kind === 'add' && <AddVersionDialog addon={addon} onClose={close} />}
      {dialog?.kind === 'edit' && (
        <EditVersionDialog addon={addon} version={dialog.name} onClose={close} />
      )}
      {dialog?.kind === 'delete' && (
        <DeleteVersionDialog addon={addon} version={dialog.name} onClose={close} />
      )}
    </div>
  )
}

export function OverlaysTab({ addon, canEdit }: { addon: string; canEdit: boolean }) {
  const [dialog, setDialog] = useState<Dialog>(null)
  const list = useCursorList<Overlay>('/v1/addons/{a}/overlays', { a: addon, limit: 50 })
  if (list.error) return <Problem error={list.error} onRetry={list.refetch} />
  if (list.isLoading) return <Skeleton aria-busy="true" className="h-40" />

  const columns: Column<Overlay>[] = [
    { id: 'name', header: 'Name', cell: (o) => <span className="font-mono">{o.name}</span> },
    {
      id: 'selector',
      header: 'Selector',
      cell: (o) => <span className="font-mono">{o.selector}</span>,
    },
    { id: 'priority', header: 'Priority', cell: (o) => o.priority },
    { id: 'source', header: 'Source', cell: (o) => <span className="font-mono">{o.source}</span> },
  ]
  if (canEdit) {
    columns.push({
      id: 'actions',
      header: 'Actions',
      cell: (o) => (
        <span className="flex gap-2">
          <Button
            variant="outline"
            size="sm"
            aria-label={`Edit ${o.name}`}
            onClick={() => setDialog({ kind: 'edit', name: o.name ?? '' })}
          >
            Edit
          </Button>
          <Button
            variant="outline"
            size="sm"
            aria-label={`Delete ${o.name}`}
            onClick={() => setDialog({ kind: 'delete', name: o.name ?? '' })}
          >
            Delete
          </Button>
        </span>
      ),
    })
  }
  const close = () => setDialog(null)
  return (
    <div className="flex flex-col gap-3">
      {canEdit && (
        <div>
          <Button onClick={() => setDialog({ kind: 'add', name: '' })}>Add overlay</Button>
        </div>
      )}
      <Card className="py-0">
        <DataTable
          label="Overlays"
          columns={columns}
          rows={list.rows}
          rowKey={(o) => o.name ?? ''}
          empty={<EmptyState title="No overlays yet" />}
        />
        <LoadMore hasMore={list.hasMore} loading={list.isLoadingMore} onClick={list.loadMore} />
      </Card>
      {dialog?.kind === 'add' && <AddOverlayDialog addon={addon} onClose={close} />}
      {dialog?.kind === 'edit' && (
        <EditOverlayDialog addon={addon} overlay={dialog.name} onClose={close} />
      )}
      {dialog?.kind === 'delete' && (
        <DeleteOverlayDialog addon={addon} overlay={dialog.name} onClose={close} />
      )}
    </div>
  )
}

export function ActivityTab({ addon }: { addon: string }) {
  const list = useCursorList<AuditEntry>('/v1/audit', { object: `addon/${addon}`, limit: 50 })
  if (list.error) return <Problem error={list.error} onRetry={list.refetch} />
  if (list.isLoading) return <Skeleton aria-busy="true" className="h-40" />
  const columns: Column<AuditEntry>[] = [
    { id: 'at', header: 'When', cell: (e) => <RelativeTime at={e.at} /> },
    { id: 'actor', header: 'Who', cell: (e) => e.actor },
    { id: 'action', header: 'Action', cell: (e) => e.action },
    {
      id: 'object',
      header: 'Object',
      cell: (e) => (
        <span className="font-mono">
          {e.object_kind}/{e.object_key}
        </span>
      ),
    },
  ]
  return (
    <Card className="py-0">
      <DataTable
        label="Activity"
        columns={columns}
        rows={list.rows}
        rowKey={(e) => String(e.id)}
        empty={<EmptyState title="No activity for this addon" />}
      />
      <LoadMore hasMore={list.hasMore} loading={list.isLoadingMore} onClick={list.loadMore} />
    </Card>
  )
}
