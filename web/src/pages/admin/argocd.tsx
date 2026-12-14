import { useMutation, useQueryClient } from '@tanstack/react-query'
import { useId, useState } from 'react'
import { Link } from 'react-router'
import { api } from '@/api/client'
import { useCursorList } from '@/api/cursor-list'
import type { components } from '@/api/schema'
import { useMe } from '@/api/session'
import { ConfirmDialog } from '@/components/confirm-dialog'
import { DataTable, type Column } from '@/components/data-table'
import { EmptyState } from '@/components/empty-state'
import { LoadMore } from '@/components/load-more'
import { PageHeader } from '@/components/page-header'
import { Problem } from '@/components/problem'
import { RelativeTime } from '@/components/relative-time'
import { StatusBadge } from '@/components/status-badge'
import { Button } from '@/components/ui/button'
import { Card } from '@/components/ui/card'
import { Input } from '@/components/ui/input'
import { Skeleton } from '@/components/ui/skeleton'
import { can } from '@/lib/roles'
import { MutationError } from '../cluster-actions'
import { NAME_PATTERN } from './catalog-dialogs'

type Instance = components['schemas']['ArgoCDInstance']

function isHttpUrl(text: string): boolean {
  try {
    const u = new URL(text)
    return u.protocol === 'https:' || u.protocol === 'http:'
  } catch {
    return false
  }
}

function Field({
  label,
  value,
  onChange,
  error,
  placeholder,
}: {
  label: string
  value: string
  onChange: (v: string) => void
  error?: string
  placeholder?: string
}) {
  const id = useId()
  return (
    <div className="flex flex-col gap-1.5">
      <label htmlFor={id} className="text-sm font-medium">
        {label}
      </label>
      <Input
        id={id}
        value={value}
        placeholder={placeholder}
        autoComplete="off"
        aria-invalid={error ? true : undefined}
        onChange={(e) => onChange(e.target.value)}
      />
      {error && <p className="text-destructive text-sm">{error}</p>}
    </div>
  )
}

// The form takes no token. The token goes in through the API only.
function CreateDialog({ onClose }: { onClose: () => void }) {
  const client = useQueryClient()
  const [name, setName] = useState('')
  const [url, setUrl] = useState('')
  const [ns, setNs] = useState('')
  const nameBad = name !== '' && !NAME_PATTERN.test(name)
  const urlBad = url !== '' && !isHttpUrl(url)
  const mutation = useMutation({
    mutationFn: async () => {
      await api.POST('/v1/argocd-instances', {
        body: { name, url, ...(ns.trim() !== '' ? { namespace: ns.trim() } : {}) } as Instance,
      })
    },
    onSuccess: async () => {
      await client.invalidateQueries({ queryKey: ['list'] })
      onClose()
    },
  })
  return (
    <ConfirmDialog
      open
      onOpenChange={(o) => !o && onClose()}
      title="Create ArgoCD instance"
      description="Set the ArgoCD token through the API after you create it."
      confirmLabel="Create"
      pending={name === '' || nameBad || url === '' || urlBad || mutation.isPending}
      onConfirm={() => mutation.mutate()}
    >
      <div className="flex flex-col gap-3">
        <Field
          label="Name"
          value={name}
          onChange={setName}
          error={nameBad ? 'Use lower-case letters, digits and -.' : undefined}
        />
        <Field
          label="URL"
          value={url}
          onChange={setUrl}
          placeholder="https://argocd.example.com"
          error={urlBad ? 'Enter a full http or https URL.' : undefined}
        />
        <Field label="Namespace" value={ns} onChange={setNs} placeholder="argocd" />
      </div>
      {mutation.error && <MutationError error={mutation.error} />}
    </ConfirmDialog>
  )
}

function ResetDialog({ name, onClose }: { name: string; onClose: () => void }) {
  const client = useQueryClient()
  const mutation = useMutation({
    mutationFn: async () => {
      await api.POST('/v1/argocd-instances/{i}:reset-delete-breaker', {
        params: { path: { i: name } },
      })
    },
    onSuccess: async () => {
      await client.invalidateQueries({ queryKey: ['list'] })
      onClose()
    },
  })
  return (
    <ConfirmDialog
      open
      onOpenChange={(o) => !o && onClose()}
      title={`Reset the delete breaker of ${name}`}
      description="Cascade deletes start again and the count starts from zero. Do this only after you know why the breaker tripped."
      confirmLabel="Reset breaker"
      pending={mutation.isPending}
      onConfirm={() => mutation.mutate()}
    >
      {mutation.error && <MutationError error={mutation.error} />}
    </ConfirmDialog>
  )
}

export default function ArgoCD() {
  const { data: me } = useMe()
  const isAdmin = can(me, 'admin')
  const [creating, setCreating] = useState(false)
  const [reset, setReset] = useState<string | null>(null)
  const list = useCursorList<Instance>('/v1/argocd-instances', { limit: 50 })

  const columns: Column<Instance>[] = [
    {
      id: 'name',
      header: 'Name',
      cell: (i) => <span className="font-mono font-medium">{i.name}</span>,
    },
    { id: 'url', header: 'URL', cell: (i) => <span className="font-mono text-xs">{i.url}</span> },
    {
      id: 'ns',
      header: 'Namespace',
      cell: (i) => <span className="font-mono">{i.namespace}</span>,
    },
    { id: 'status', header: 'Status', cell: (i) => <StatusBadge value={i.status ?? ''} /> },
    {
      id: 'creds',
      header: 'Credentials',
      cell: (i) => (
        <span className="flex flex-col gap-1">
          <StatusBadge
            value={i.has_credentials ? 'ready' : 'missing'}
            label={i.has_credentials ? 'Credentials set' : 'No credentials'}
          />
          {!i.has_credentials && (
            <span className="text-muted-foreground text-xs">
              Nothing runs on its clusters until an admin sets the token.
            </span>
          )}
        </span>
      ),
    },
    {
      id: 'breaker',
      header: 'Delete breaker',
      cell: (i) =>
        i.delete_breaker_tripped_at ? (
          <span className="flex flex-col gap-1">
            <StatusBadge value="failed" label="Breaker tripped" />
            <span className="text-xs">
              <RelativeTime at={i.delete_breaker_tripped_at} />
            </span>
            {i.delete_breaker_message && (
              <span className="text-muted-foreground text-xs">{i.delete_breaker_message}</span>
            )}
          </span>
        ) : (
          <span className="text-muted-foreground">OK</span>
        ),
    },
  ]
  if (isAdmin) {
    columns.push({
      id: 'actions',
      header: 'Actions',
      cell: (i) => (
        <span className="flex flex-wrap gap-2">
          <Button asChild variant="outline" size="sm">
            <Link
              to={`/admin/adopt?instance=${encodeURIComponent(i.name ?? '')}`}
              aria-label={`Adopt clusters of ${i.name}`}
            >
              Adopt clusters
            </Link>
          </Button>
          {i.delete_breaker_tripped_at && (
            <Button
              variant="outline"
              size="sm"
              aria-label={`Reset breaker for ${i.name}`}
              onClick={() => setReset(i.name ?? '')}
            >
              Reset breaker
            </Button>
          )}
        </span>
      ),
    })
  }

  return (
    <>
      <PageHeader
        breadcrumb={[{ label: 'Admin' }, { label: 'ArgoCD' }]}
        title="ArgoCD"
        subtitle={isAdmin ? undefined : 'Read only. Only an admin can change ArgoCD instances.'}
        actions={isAdmin && <Button onClick={() => setCreating(true)}>Create instance</Button>}
      />
      <p className="text-muted-foreground mb-4 text-sm">
        Set the ArgoCD token through the API. A change of the URL removes the token, so set it again
        after that.
      </p>
      {list.error ? (
        <Problem error={list.error} onRetry={list.refetch} />
      ) : list.isLoading ? (
        <Skeleton aria-busy="true" className="h-40" />
      ) : (
        <Card className="py-0">
          <DataTable
            label="ArgoCD instances"
            columns={columns}
            rows={list.rows}
            rowKey={(i) => i.name ?? ''}
            empty={<EmptyState title="No ArgoCD instances" />}
          />
          <LoadMore hasMore={list.hasMore} loading={list.isLoadingMore} onClick={list.loadMore} />
        </Card>
      )}
      {creating && <CreateDialog onClose={() => setCreating(false)} />}
      {reset !== null && <ResetDialog name={reset} onClose={() => setReset(null)} />}
    </>
  )
}
