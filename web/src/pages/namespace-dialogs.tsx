import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useId, useState } from 'react'
import { Link } from 'react-router'
import { api } from '@/api/client'
import { ApiError } from '@/api/errors'
import type { components } from '@/api/schema'
import { ConfirmDialog } from '@/components/confirm-dialog'
import { KeyValueRows, toMap, toRows, type KeyValue } from '@/components/key-value-rows'
import { Problem } from '@/components/problem'
import { Button } from '@/components/ui/button'
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from '@/components/ui/dialog'
import { Input } from '@/components/ui/input'
import { Skeleton } from '@/components/ui/skeleton'
import { AMBER, cn } from '@/lib/utils'
import { RELOAD } from './cluster-actions'

type Namespace = components['schemas']['Namespace']

const NAME_PATTERN = /^[a-z0-9]([-a-z0-9]*[a-z0-9])?$/
const NAME_HINT = 'Use lower-case letters, digits and -. At most 63 characters.'
const LIST = '/v1/clusters/{c}/namespaces'

// useReloadList reads the namespaces list of the cluster again.
function useReloadList(cluster: string) {
  const client = useQueryClient()
  return () => client.invalidateQueries({ queryKey: ['list', LIST, { c: cluster }] })
}

// useNamespace reads one namespace and its ETag when a dialog opens. A
// background refetch never replaces it, so the ETag is the one the user saw.
function useNamespace(cluster: string, name: string, enabled = true) {
  return useQuery({
    queryKey: ['namespace', cluster, name],
    enabled,
    gcTime: 0,
    staleTime: Infinity,
    refetchOnWindowFocus: false,
    queryFn: async () => {
      const { data, response } = await api.GET('/v1/clusters/{c}/namespaces/{ns}', {
        params: { path: { c: cluster, ns: name } },
      })
      return { row: data ?? {}, etag: response.headers.get('ETag') ?? undefined }
    },
  })
}

// WriteError shows why a write failed. A 412 means that someone else changed
// the namespace after the dialog read it.
function WriteError({ error, onReload }: { error: unknown; onReload: () => void }) {
  if (error instanceof ApiError && error.status === 412) {
    return (
      <div role="alert" className="flex items-center gap-3 text-sm">
        <p className="text-destructive flex-1">
          Someone else changed this namespace. Reload to see the new values.
        </p>
        <Button variant="outline" size="sm" onClick={onReload}>
          Reload
        </Button>
      </div>
    )
  }
  return <Problem error={error} />
}

type Form = { name: string; labels: KeyValue[]; annotations: KeyValue[] }

const EMPTY: Form = { name: '', labels: [], annotations: [] }

const hasDuplicate = (rows: KeyValue[]) => {
  const keys = rows.map((r) => r.key.trim()).filter((k) => k !== '')
  return new Set(keys).size !== keys.length
}

// NamespaceDialog creates a namespace, or edits an existing one. An existing
// namespace that is not managed any more is managed again with the same PUT.
export function NamespaceDialog({
  cluster,
  existing,
  onClose,
}: {
  cluster: string
  existing?: Namespace
  onClose: () => void
}) {
  const edit = existing !== undefined
  const again = existing?.desired === false
  const nameOf = existing?.name ?? ''
  const reloadList = useReloadList(cluster)
  const q = useNamespace(cluster, nameOf, edit)
  const nameId = useId()
  const hintId = useId()

  // form is null until the user types. Until then the dialog shows the
  // values that the server gave.
  const [form, setForm] = useState<Form | null>(null)
  const loaded = edit ? q.data : undefined
  const shown: Form =
    form ??
    (loaded
      ? {
          name: nameOf,
          labels: toRows(loaded.row.labels),
          annotations: toRows(loaded.row.annotations),
        }
      : EMPTY)
  const change = (patch: Partial<Form>) => setForm({ ...shown, ...patch })
  const name = edit ? nameOf : shown.name.trim()
  const etag = loaded?.etag

  const mutation = useMutation({
    mutationFn: async () => {
      const body = { labels: toMap(shown.labels), annotations: toMap(shown.annotations) }
      const path = { c: cluster, ns: name }
      if (edit) {
        if (!etag) throw new Error(RELOAD)
        await api.PUT('/v1/clusters/{c}/namespaces/{ns}', {
          params: { path, header: { 'If-Match': etag } },
          body,
        })
        return
      }
      try {
        await api.PUT('/v1/clusters/{c}/namespaces/{ns}', { params: { path }, body })
      } catch (err) {
        // 428: the row exists, so the server wants its ETag.
        if (err instanceof ApiError && err.status === 428) {
          throw new Error(
            `The namespace ${name} is in the list already. Use Edit or Manage again on its row.`,
          )
        }
        throw err
      }
    },
    onSuccess: async () => {
      await reloadList()
      onClose()
    },
  })

  const reload = () => {
    setForm(null)
    mutation.reset()
    void q.refetch()
  }

  const nameBad = !edit && name !== '' && (!NAME_PATTERN.test(name) || name.length > 63)
  const duplicate = hasDuplicate(shown.labels) || hasDuplicate(shown.annotations)
  // While Reload reads the row again, q.data still holds the old ETag. Wait
  // for the new one, so a write never sends a stale ETag.
  const ready = edit
    ? q.data !== undefined && etag !== undefined && !q.isFetching
    : name !== '' && !nameBad

  let title = 'Create namespace'
  let confirm = 'Create'
  if (again) {
    title = `Manage ${nameOf} again`
    confirm = 'Manage again'
  } else if (edit) {
    title = `Edit ${nameOf}`
    confirm = 'Save'
  }

  return (
    <ConfirmDialog
      open
      onOpenChange={(o) => !o && onClose()}
      title={title}
      description={
        again
          ? 'runtime-manager manages this namespace again and sets these labels and annotations.'
          : edit
            ? 'Save replaces all labels and annotations of this namespace.'
            : 'runtime-manager makes this namespace on the cluster with these labels and annotations.'
      }
      confirmLabel={confirm}
      pending={!ready || duplicate || mutation.isPending}
      onConfirm={() => mutation.mutate()}
    >
      {edit && q.error && <Problem error={q.error} />}
      {edit && !q.data && !q.error && <Skeleton aria-busy="true" className="h-24" />}
      {(!edit || q.data) && (
        // While Reload reads the row again, the fields still show the old row.
        // Typing then would build the body from it and save it with the new
        // ETag, so the fields are locked until the new row is in.
        <fieldset
          disabled={edit && q.isFetching}
          className="m-0 flex min-w-0 flex-col gap-4 border-0 p-0"
        >
          {!edit && (
            <div className="flex flex-col gap-1.5">
              <label htmlFor={nameId} className="text-sm font-medium">
                Name
              </label>
              <Input
                id={nameId}
                value={shown.name}
                autoComplete="off"
                className="font-mono"
                aria-invalid={nameBad ? true : undefined}
                aria-describedby={hintId}
                onChange={(e) => change({ name: e.target.value })}
              />
              <p
                id={hintId}
                className={cn('text-xs', nameBad ? 'text-destructive' : 'text-muted-foreground')}
              >
                {NAME_HINT}
              </p>
            </div>
          )}
          <KeyValueRows
            label="Labels"
            rows={shown.labels}
            onChange={(labels) => change({ labels })}
            addLabel="Add label"
          />
          <KeyValueRows
            label="Annotations"
            rows={shown.annotations}
            onChange={(annotations) => change({ annotations })}
            addLabel="Add annotation"
            hint={
              <>
                Annotation keys that start with{' '}
                <span className="font-mono">argocd.argoproj.io/</span> or{' '}
                <span className="font-mono">helm.sh/</span> are refused.
              </>
            }
          />
          {duplicate && (
            <p role="alert" className="text-destructive text-sm">
              Use each key one time only.
            </p>
          )}
          {!edit && (
            <p role="note" className={cn(AMBER, 'px-3 py-2')}>
              If the namespace already exists on the cluster, runtime-manager starts to manage it.
              If another ArgoCD Application also has it in its manifests, the two can change each
              other&apos;s labels.
            </p>
          )}
        </fieldset>
      )}
      {edit && q.data && !etag && <p role="alert">{RELOAD}</p>}
      {mutation.error && <WriteError error={mutation.error} onReload={reload} />}
    </ConfirmDialog>
  )
}

const opHref = (id: string) => `/operations/${encodeURIComponent(id)}`

// StopManagingDialog stops the management of a namespace. The namespace stays
// on the cluster. An approval rule can hold the change; the dialog then links
// to the Operation that waits.
export function StopManagingDialog({
  cluster,
  name,
  onClose,
}: {
  cluster: string
  name: string
  onClose: () => void
}) {
  const reloadList = useReloadList(cluster)
  const q = useNamespace(cluster, name)
  const etag = q.data?.etag
  const mutation = useMutation({
    mutationFn: async () => {
      if (!etag) throw new Error(RELOAD)
      const { data } = await api.DELETE('/v1/clusters/{c}/namespaces/{ns}', {
        params: { path: { c: cluster, ns: name }, header: { 'If-Match': etag } },
      })
      // 204 has no body. 202 gives the Operation that waits for approval.
      return (data as { operation?: { id?: string } } | undefined)?.operation?.id ?? ''
    },
    onSuccess: async (id) => {
      await reloadList()
      if (!id) onClose()
    },
  })
  const held = mutation.data

  if (held) {
    return (
      <Dialog open onOpenChange={(o) => !o && onClose()}>
        <DialogContent showCloseButton={false}>
          <DialogHeader>
            <DialogTitle>{`Stop managing ${name}`}</DialogTitle>
            <DialogDescription>
              An approval rule holds this change. runtime-manager manages the namespace until the
              change is approved.
            </DialogDescription>
          </DialogHeader>
          <p className="text-sm">
            <Link to={opHref(held)} className="font-medium underline underline-offset-4">
              Open the operation
            </Link>
          </p>
          <DialogFooter>
            <Button onClick={onClose}>Close</Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    )
  }

  const noRv = q.data !== undefined && !etag
  return (
    <ConfirmDialog
      open
      onOpenChange={(o) => !o && onClose()}
      title={`Stop managing ${name}`}
      description={
        <>
          runtime-manager stops managing <span className="font-mono">{name}</span>. The namespace
          and its workloads stay on the cluster. You can manage it again later.
        </>
      }
      confirmLabel="Stop managing"
      destructive
      pending={!etag || q.isFetching || mutation.isPending}
      onConfirm={() => mutation.mutate()}
    >
      {q.error && <Problem error={q.error} />}
      {noRv && <p role="alert">{RELOAD}</p>}
      {mutation.error && (
        <WriteError
          error={mutation.error}
          onReload={() => {
            mutation.reset()
            void q.refetch()
          }}
        />
      )}
    </ConfirmDialog>
  )
}
