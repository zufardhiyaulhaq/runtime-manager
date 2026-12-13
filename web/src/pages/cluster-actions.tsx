import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useId, useState } from 'react'
import { useNavigate } from 'react-router'
import { api } from '@/api/client'
import { ApiError } from '@/api/errors'
import { ConfirmDialog } from '@/components/confirm-dialog'
import { Problem } from '@/components/problem'

// MutationError shows why a write failed. A 412 means the object changed.
export function MutationError({ error }: { error: unknown }) {
  if (error instanceof ApiError && error.status === 412) {
    return (
      <p role="alert" className="text-destructive text-sm">
        Someone else changed this. Reload.
      </p>
    )
  }
  return <Problem error={error} />
}

export const RELOAD = 'Reload the page to continue.'

const opHref = (id: string) => `/operations/${encodeURIComponent(id)}`

type Dialog = { open: boolean; onOpenChange: (open: boolean) => void }

// UninstallDialog reads the instance (for its rv) and its addon (for the
// uninstall policy) when it opens.
export function UninstallDialog({
  cluster,
  instance,
  open,
  onOpenChange,
}: Dialog & { cluster: string; instance: string }) {
  const navigate = useNavigate()
  const inst = useQuery({
    queryKey: ['instance-etag', cluster, instance],
    enabled: open,
    gcTime: 0,
    queryFn: async () => {
      const { data, response } = await api.GET('/v1/clusters/{c}/instances/{n}', {
        params: { path: { c: cluster, n: instance } },
      })
      return { addon: data?.addon ?? '', etag: response.headers.get('ETag') ?? undefined }
    },
  })
  const addonName = inst.data?.addon ?? ''
  const addon = useQuery({
    queryKey: ['addon-policy', addonName],
    enabled: open && addonName !== '',
    gcTime: 0,
    queryFn: async () => {
      const { data } = await api.GET('/v1/addons/{a}', { params: { path: { a: addonName } } })
      return data?.uninstall_policy ?? ''
    },
  })
  const etag = inst.data?.etag
  const mutation = useMutation({
    mutationFn: async () => {
      if (!etag) throw new Error(RELOAD)
      const { data } = await api.DELETE('/v1/clusters/{c}/instances/{n}', {
        params: {
          path: { c: cluster, n: instance },
          header: { 'If-Match': etag ?? '' },
        },
      })
      // The answer is an Operation, or { instance, operation } when it waits.
      const body = data as { id?: string; operation?: { id?: string } } | undefined
      return body?.operation?.id ?? body?.id ?? ''
    },
    onSuccess: (id) => void navigate(opHref(id)),
  })

  // A failed policy read does not block the uninstall: the server needs only
  // the rv. A failed instance read does, because there is no rv.
  const loading = inst.isPending || (addonName !== '' && addon.isPending && !addon.error)
  const noRv = !inst.isPending && !inst.error && !etag
  const policy = addon.data
  let effect = 'Checking what the addon does on uninstall…'
  if (addon.error) effect = 'Uninstall policy unknown.'
  else if (policy === 'cascade') effect = 'Policy cascade: this deletes the objects on the cluster.'
  else if (policy === 'orphan') effect = 'Policy orphan: this leaves the objects on the cluster.'
  else if (policy === '' || (!loading && policy === undefined))
    effect = 'The addon has no uninstall policy. The server default applies.'

  return (
    <ConfirmDialog
      open={open}
      onOpenChange={onOpenChange}
      title={`Uninstall ${instance}`}
      description={
        <>
          This removes <span className="font-mono">{instance}</span> from{' '}
          <span className="font-mono">{cluster}</span>. {effect}
        </>
      }
      confirmLabel="Uninstall"
      destructive
      pending={loading || !!inst.error || noRv || mutation.isPending}
      onConfirm={() => mutation.mutate()}
    >
      {inst.error && <Problem error={inst.error} />}
      {noRv && <p role="alert">{RELOAD}</p>}
      {mutation.error && <MutationError error={mutation.error} />}
    </ConfirmDialog>
  )
}

type Mode = 'orphan' | 'uninstall'

const MODES: { value: Mode; text: string }[] = [
  {
    value: 'orphan',
    text: 'orphan: delete the Applications and leave all objects on the cluster.',
  },
  {
    value: 'uninstall',
    text: 'uninstall: remove each instance with its addon policy, dependents first.',
  },
]

// OffboardDialog offboards an onboarded cluster, or releases an adopted one.
export function OffboardDialog({
  cluster,
  adopted,
  etag,
  open,
  onOpenChange,
}: Dialog & { cluster: string; adopted: boolean; etag: string }) {
  // The parent passes the ETag it saw when the dialog opened.
  const navigate = useNavigate()
  const title = adopted ? 'Release cluster' : 'Offboard cluster'
  const [mode, setMode] = useState<Mode>('orphan')
  const name = useId()
  const mutation = useMutation({
    mutationFn: async () => {
      const { data } = await api.DELETE('/v1/clusters/{c}', {
        params: { path: { c: cluster }, query: { mode }, header: { 'If-Match': etag } },
      })
      return data?.id ?? ''
    },
    onSuccess: (id) => void navigate(opHref(id)),
  })
  return (
    <ConfirmDialog
      open={open}
      onOpenChange={onOpenChange}
      title={title}
      description={
        adopted ? (
          <>
            This removes the addons (see the mode) and the ArgoCD project{' '}
            <span className="font-mono">addons-{cluster}</span> that runtime-manager made. The
            ArgoCD cluster record and its login stay as they are. Namespaces always stay.
          </>
        ) : (
          'This removes the cluster from runtime-manager. Namespaces always stay.'
        )
      }
      confirmLabel={title}
      typeToConfirm={cluster}
      destructive
      pending={mutation.isPending}
      onConfirm={() => mutation.mutate()}
    >
      <fieldset className="flex flex-col gap-2">
        <legend className="mb-1 text-sm font-medium">Mode</legend>
        {MODES.map((m) => (
          <label key={m.value} className="flex items-start gap-2 text-sm">
            <input
              type="radio"
              name={name}
              value={m.value}
              checked={mode === m.value}
              onChange={() => setMode(m.value)}
              className="mt-1"
            />
            <span>{m.text}</span>
          </label>
        ))}
      </fieldset>
      {mutation.error && <MutationError error={mutation.error} />}
    </ConfirmDialog>
  )
}

export function RotateDialog({
  cluster,
  etag,
  open,
  onOpenChange,
  onRotated,
}: Dialog & { cluster: string; etag: string; onRotated: () => void }) {
  const navigate = useNavigate()
  const client = useQueryClient()
  const mutation = useMutation({
    mutationFn: async () => {
      const { data } = await api.POST('/v1/clusters/{c}:rotate-token', {
        params: { path: { c: cluster }, header: { 'If-Match': etag } },
      })
      // The API answers with the cluster. If it ever answers with an
      // Operation, go to it.
      const body = data as { operation?: { id?: string } } | undefined
      return body?.operation?.id ?? ''
    },
    onSuccess: async (id) => {
      if (id) {
        void navigate(opHref(id))
        return
      }
      await client.invalidateQueries({ queryKey: ['cluster', cluster] })
      onOpenChange(false)
      onRotated()
    },
  })
  return (
    <ConfirmDialog
      open={open}
      onOpenChange={onOpenChange}
      title="Rotate token"
      description="This makes a new token, gives it to ArgoCD, and then deletes the old tokens."
      confirmLabel="Rotate"
      pending={mutation.isPending}
      onConfirm={() => mutation.mutate()}
    >
      {mutation.error && <MutationError error={mutation.error} />}
    </ConfirmDialog>
  )
}
