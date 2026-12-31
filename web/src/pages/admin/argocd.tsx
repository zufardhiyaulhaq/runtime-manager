import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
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
  hint,
  type,
  disabled,
}: {
  label: string
  value: string
  onChange: (v: string) => void
  error?: string
  placeholder?: string
  hint?: string
  type?: 'password'
  disabled?: boolean
}) {
  const id = useId()
  const hintId = useId()
  return (
    <div className="flex flex-col gap-1.5">
      <label htmlFor={id} className="text-sm font-medium">
        {label}
      </label>
      <Input
        id={id}
        type={type}
        value={value}
        placeholder={placeholder}
        disabled={disabled}
        autoComplete="off"
        spellCheck={type === 'password' ? false : undefined}
        aria-invalid={error ? true : undefined}
        aria-describedby={hint ? hintId : undefined}
        onChange={(e) => onChange(e.target.value)}
      />
      {hint && (
        <p id={hintId} className="text-muted-foreground text-xs">
          {hint}
        </p>
      )}
      {error && <p className="text-destructive text-sm">{error}</p>}
    </div>
  )
}

const TOKEN_HINT =
  'runtime-manager tests it with ArgoCD before it stores it. It is never shown again.'

// putToken stores the ArgoCD token of an instance. The server tests it first.
async function putToken(name: string, token: string) {
  await api.PUT('/v1/argocd-instances/{i}/credentials', {
    params: { path: { i: name } },
    body: { token },
  })
}

// CreateDialog creates the instance, then stores its token when one is given.
// When ArgoCD refuses the token, the instance stays: the dialog keeps it and
// only asks for another token.
function CreateDialog({ onClose }: { onClose: () => void }) {
  const client = useQueryClient()
  const [name, setName] = useState('')
  const [url, setUrl] = useState('')
  const [ns, setNs] = useState('')
  const [token, setToken] = useState('')
  const [created, setCreated] = useState(false)
  const nameBad = name !== '' && !NAME_PATTERN.test(name)
  const urlBad = url !== '' && !isHttpUrl(url)
  const mutation = useMutation({
    mutationFn: async () => {
      if (!created) {
        await api.POST('/v1/argocd-instances', {
          body: { name, url, ...(ns.trim() !== '' ? { namespace: ns.trim() } : {}) } as Instance,
        })
        setCreated(true)
        await client.invalidateQueries({ queryKey: ['list'] })
      }
      if (token.trim() !== '') await putToken(name, token.trim())
    },
    onSuccess: async () => {
      await client.invalidateQueries({ queryKey: ['list'] })
      onClose()
    },
  })
  const ready = created ? token.trim() !== '' : name !== '' && !nameBad && url !== '' && !urlBad
  return (
    <ConfirmDialog
      open
      onOpenChange={(o) => !o && onClose()}
      title="Create ArgoCD instance"
      description="The ArgoCD that runtime-manager sends its Applications to."
      confirmLabel={created ? 'Save token' : 'Create'}
      pending={!ready || mutation.isPending}
      onConfirm={() => mutation.mutate()}
    >
      <div className="flex flex-col gap-3">
        <Field
          label="Name"
          value={name}
          onChange={setName}
          disabled={created}
          error={nameBad ? 'Use lower-case letters, digits and -.' : undefined}
        />
        <Field
          label="URL"
          value={url}
          onChange={setUrl}
          disabled={created}
          placeholder="https://argocd.example.com"
          hint="The ArgoCD API server, for example http://argocd-server.argocd.svc inside the cluster."
          error={urlBad ? 'Enter a full http or https URL.' : undefined}
        />
        <Field
          label="Namespace"
          value={ns}
          onChange={setNs}
          disabled={created}
          placeholder="argocd"
          hint="Where ArgoCD keeps its Applications: mostly the namespace that ArgoCD runs in. Empty means argocd."
        />
        <Field
          label="ArgoCD token"
          type="password"
          value={token}
          onChange={setToken}
          hint={`The API token of an ArgoCD account. ${TOKEN_HINT} Leave it empty to set it later.`}
        />
      </div>
      {created && mutation.error !== null && (
        <p className="text-sm">The instance {name} is created, but its token is not stored.</p>
      )}
      {mutation.error && <MutationError error={mutation.error} />}
    </ConfirmDialog>
  )
}

function TokenDialog({
  name,
  change,
  onClose,
}: {
  name: string
  change: boolean
  onClose: () => void
}) {
  const client = useQueryClient()
  const [token, setToken] = useState('')
  const mutation = useMutation({
    mutationFn: () => putToken(name, token.trim()),
    onSuccess: async () => {
      await client.invalidateQueries({ queryKey: ['list'] })
      onClose()
    },
  })
  return (
    <ConfirmDialog
      open
      onOpenChange={(o) => !o && onClose()}
      title={`${change ? 'Change' : 'Set'} the token of ${name}`}
      description={
        change
          ? 'The new token replaces the stored one. When ArgoCD refuses it, the stored one stays.'
          : 'Nothing runs on the clusters of this instance until it has a token.'
      }
      confirmLabel="Save token"
      pending={token.trim() === '' || mutation.isPending}
      onConfirm={() => mutation.mutate()}
    >
      <Field
        label="ArgoCD token"
        type="password"
        value={token}
        onChange={setToken}
        hint={TOKEN_HINT}
      />
      {mutation.error && <MutationError error={mutation.error} />}
    </ConfirmDialog>
  )
}

// useInstance reads one instance and its ETag when a dialog opens. It reads
// once, so the ETag stays the one of what the user saw.
function useInstance(name: string) {
  return useQuery({
    queryKey: ['argocd-instance', name],
    gcTime: 0,
    staleTime: Infinity,
    queryFn: async () => {
      const { data, response } = await api.GET('/v1/argocd-instances/{i}', {
        params: { path: { i: name } },
      })
      return { instance: data ?? ({} as Instance), etag: response.headers.get('ETag') ?? '' }
    },
  })
}

function EditDialog({ name, onClose }: { name: string; onClose: () => void }) {
  const client = useQueryClient()
  const q = useInstance(name)
  const now = q.data?.instance
  // Only what the user changed.
  const [edits, setEdits] = useState<{ url?: string; ns?: string; draining?: boolean }>({})
  const [token, setToken] = useState('')
  const [saved, setSaved] = useState(false)
  const url = edits.url ?? now?.url ?? ''
  const ns = edits.ns ?? now?.namespace ?? ''
  const draining = edits.draining ?? now?.status === 'draining'
  // The server keeps the token when only a / at the end differs.
  const bare = (u: string) => u.trim().replace(/\/+$/, '')
  const newUrl = now !== undefined && bare(url) !== bare(now.url ?? '')
  const urlBad = url !== '' && !isHttpUrl(url)
  const patch = {
    ...(newUrl ? { url: url.trim() } : {}),
    ...(now && ns.trim() !== now.namespace ? { namespace: ns.trim() } : {}),
    ...(now && draining !== (now.status === 'draining')
      ? { status: draining ? 'draining' : 'active' }
      : {}),
  }
  const mutation = useMutation({
    mutationFn: async () => {
      if (!saved) {
        await api.PATCH('/v1/argocd-instances/{i}', {
          params: { path: { i: name }, header: { 'If-Match': q.data?.etag ?? '' } },
          // The generated type of this body is an empty object.
          body: patch as unknown as Record<string, never>,
        })
        setSaved(true)
        await client.invalidateQueries({ queryKey: ['list'] })
      }
      if (newUrl && token.trim() !== '') await putToken(name, token.trim())
    },
    onSuccess: async () => {
      await client.invalidateQueries({ queryKey: ['list'] })
      onClose()
    },
  })
  const ready = saved
    ? token.trim() !== ''
    : Object.keys(patch).length > 0 && url.trim() !== '' && !urlBad && ns.trim() !== ''
  return (
    <ConfirmDialog
      open
      onOpenChange={(o) => !o && onClose()}
      title={`Edit ${name}`}
      description="The ArgoCD that runtime-manager sends its Applications to."
      confirmLabel={saved ? 'Save token' : 'Save'}
      pending={!ready || !q.data?.etag || mutation.isPending}
      onConfirm={() => mutation.mutate()}
    >
      {q.error ? (
        <Problem error={q.error} onRetry={() => void q.refetch()} />
      ) : !now ? (
        <Skeleton aria-busy="true" className="h-24" />
      ) : (
        <div className="flex flex-col gap-3">
          <Field
            label="URL"
            value={url}
            onChange={(v) => setEdits((e) => ({ ...e, url: v }))}
            disabled={saved}
            hint="A new URL removes the stored token."
            error={urlBad ? 'Enter a full http or https URL.' : undefined}
          />
          {newUrl && (
            <Field
              label="ArgoCD token"
              type="password"
              value={token}
              onChange={setToken}
              hint={`The API token of an account of the ArgoCD at the new URL. ${TOKEN_HINT} Leave it empty to set it later. Nothing runs until then.`}
            />
          )}
          <Field
            label="Namespace"
            value={ns}
            onChange={(v) => setEdits((e) => ({ ...e, ns: v }))}
            disabled={saved}
            hint="It cannot change while clusters use this instance."
          />
          <label className="flex items-start gap-2 text-sm">
            <input
              type="checkbox"
              checked={draining}
              disabled={saved}
              onChange={(e) => setEdits((o) => ({ ...o, draining: e.target.checked }))}
              className="mt-1"
            />
            <span>Stop new clusters. The clusters that use this instance stay.</span>
          </label>
        </div>
      )}
      {saved && mutation.error !== null && (
        <p className="text-sm">
          The new URL is saved, but its token is not stored. Nothing runs on its clusters until it
          has one.
        </p>
      )}
      {mutation.error && <MutationError error={mutation.error} />}
    </ConfirmDialog>
  )
}

function DeleteDialog({ name, onClose }: { name: string; onClose: () => void }) {
  const client = useQueryClient()
  const q = useInstance(name)
  const mutation = useMutation({
    mutationFn: async () => {
      await api.DELETE('/v1/argocd-instances/{i}', {
        params: { path: { i: name }, header: { 'If-Match': q.data?.etag ?? '' } },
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
      title={`Delete ${name}`}
      description="runtime-manager forgets this ArgoCD and its token. Nothing changes in ArgoCD. Offboard or release its clusters first."
      confirmLabel="Delete instance"
      typeToConfirm={name}
      destructive
      pending={!q.data?.etag || mutation.isPending}
      onConfirm={() => mutation.mutate()}
    >
      {q.error && <Problem error={q.error} onRetry={() => void q.refetch()} />}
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
  const [tokenFor, setTokenFor] = useState<Instance | null>(null)
  const [editing, setEditing] = useState<string | null>(null)
  const [deleting, setDeleting] = useState<string | null>(null)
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
          <Button
            variant="outline"
            size="sm"
            aria-label={`${i.has_credentials ? 'Change' : 'Set'} token for ${i.name}`}
            onClick={() => setTokenFor(i)}
          >
            {i.has_credentials ? 'Change token' : 'Set token'}
          </Button>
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
          <Button
            variant="outline"
            size="sm"
            aria-label={`Edit ${i.name}`}
            onClick={() => setEditing(i.name ?? '')}
          >
            Edit
          </Button>
          <Button
            variant="outline"
            size="sm"
            aria-label={`Delete ${i.name}`}
            onClick={() => setDeleting(i.name ?? '')}
          >
            Delete
          </Button>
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
        A change of the URL removes the token, so set it again after that.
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
      {editing !== null && <EditDialog name={editing} onClose={() => setEditing(null)} />}
      {deleting !== null && <DeleteDialog name={deleting} onClose={() => setDeleting(null)} />}
      {tokenFor !== null && (
        <TokenDialog
          name={tokenFor.name ?? ''}
          change={tokenFor.has_credentials === true}
          onClose={() => setTokenFor(null)}
        />
      )}
    </>
  )
}
