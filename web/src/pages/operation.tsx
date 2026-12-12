import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useState, type ReactNode } from 'react'
import { Link, useParams } from 'react-router'
import { api } from '@/api/client'
import { ApiError } from '@/api/errors'
import { useHidden } from '@/api/polling'
import { useMe } from '@/api/session'
import { ConfirmDialog } from '@/components/confirm-dialog'
import { PageHeader } from '@/components/page-header'
import { Problem } from '@/components/problem'
import { RelativeTime } from '@/components/relative-time'
import { StatusBadge } from '@/components/status-badge'
import { Button } from '@/components/ui/button'
import { Card, CardContent, CardHeader, CardTitle } from '@/components/ui/card'
import { Skeleton } from '@/components/ui/skeleton'
import { can } from '@/lib/roles'
import { MutationError } from './cluster-actions'

export const POLL_ACTIVE_MS = 2000
const ACTIVE = new Set(['RUNNING', 'WAITING_APPROVAL'])
const ADMIN_KINDS = new Set(['offboard', 'update-endpoint'])

function Field({ label, children }: { label: string; children: ReactNode }) {
  return (
    <div className="flex flex-col gap-0.5">
      <dt className="text-muted-foreground text-xs">{label}</dt>
      <dd className="text-sm break-words">{children}</dd>
    </div>
  )
}

export default function Operation() {
  const { id = '' } = useParams()
  const { data: me } = useMe()
  const hidden = useHidden()
  const client = useQueryClient()
  const [open, setOpen] = useState(false)
  const [gone, setGone] = useState(false)

  const q = useQuery({
    queryKey: ['operation', id],
    queryFn: async () => {
      const { data } = await api.GET('/v1/operations/{id}', { params: { path: { id } } })
      return data ?? {}
    },
    // Poll fast while the Operation can still change. Stop on a final state
    // and while the page is hidden.
    refetchInterval: (query) =>
      !hidden && ACTIVE.has(query.state.data?.state ?? '') ? POLL_ACTIVE_MS : false,
    refetchIntervalInBackground: false,
  })

  const cancel = useMutation({
    mutationFn: async () => {
      const { data } = await api.POST('/v1/operations/{id}:cancel', {
        params: { path: { id } },
      })
      return data ?? {}
    },
    onSuccess: (op) => {
      setGone(false)
      setOpen(false)
      client.setQueryData(['operation', id], op)
    },
    onError: (err) => {
      if (err instanceof ApiError && err.status === 409) {
        setGone(true)
        setOpen(false)
        void q.refetch()
      }
    },
  })

  const crumbs = [{ label: 'Operations', to: '/operations' }, { label: id }]
  if (q.error) {
    return (
      <>
        <PageHeader breadcrumb={crumbs} title="Operation" />
        <Problem error={q.error} onRetry={() => void q.refetch()} />
      </>
    )
  }
  if (!q.data) {
    return (
      <>
        <PageHeader breadcrumb={crumbs} title="Operation" />
        <Skeleton aria-busy="true" className="h-24" />
      </>
    )
  }

  const op = q.data
  const kind = op.kind ?? ''
  const waiting = op.state === 'WAITING_APPROVAL'
  const mayCancel = can(me, ADMIN_KINDS.has(kind) ? 'admin' : 'write')
  const cluster = op.cluster ?? ''
  const instance = op.instance ?? ''
  const showError =
    cancel.error && !(cancel.error instanceof ApiError && cancel.error.status === 409)

  return (
    <>
      <PageHeader
        breadcrumb={crumbs}
        title={kind || 'Operation'}
        subtitle={<StatusBadge value={op.state ?? ''} kind="operation" />}
      />
      <div className="flex flex-col gap-4">
        {gone && (
          <p role="alert" className="text-sm">
            This Operation is not waiting any more.
          </p>
        )}
        {waiting && (
          <Card>
            <CardHeader>
              <CardTitle>Waiting for approval</CardTitle>
            </CardHeader>
            <CardContent className="flex flex-col gap-3">
              <dl className="grid gap-3 sm:grid-cols-3">
                <Field label="Gate">
                  {op.gate ? <span className="font-mono">{op.gate}</span> : 'none'}
                </Field>
                {op.gate_ref && (
                  <Field label="Gate reference">
                    <span className="font-mono">{op.gate_ref}</span>
                  </Field>
                )}
                <Field label="Waiting since">
                  <RelativeTime at={op.updated_at ?? op.created_at} />
                </Field>
              </dl>
              {mayCancel && (
                <div>
                  <Button variant="destructive" onClick={() => setOpen(true)}>
                    Cancel operation
                  </Button>
                </div>
              )}
            </CardContent>
          </Card>
        )}
        <Card>
          <CardContent>
            <dl className="grid gap-4 sm:grid-cols-2 lg:grid-cols-3">
              <Field label="Cluster">
                <Link
                  to={`/clusters/${encodeURIComponent(cluster)}`}
                  className="font-mono underline-offset-4 hover:underline"
                >
                  {cluster}
                </Link>
              </Field>
              {instance && (
                <Field label="Instance">
                  <Link
                    to={`/clusters/${encodeURIComponent(cluster)}/instances/${encodeURIComponent(instance)}`}
                    className="font-mono underline-offset-4 hover:underline"
                  >
                    {instance}
                  </Link>
                </Field>
              )}
              <Field label="Target generation">{op.target_generation}</Field>
              <Field label="Actor">{op.actor}</Field>
              {op.approval_ref && (
                <Field label="Approval reference">
                  <span className="font-mono">{op.approval_ref}</span>
                </Field>
              )}
              <Field label="Created">
                <RelativeTime at={op.created_at} />
              </Field>
              <Field label="Started">
                <RelativeTime at={op.started_at} />
              </Field>
              <Field label="Updated">
                <RelativeTime at={op.updated_at} />
              </Field>
              <Field label="Finished">
                <RelativeTime at={op.finished_at} />
              </Field>
            </dl>
          </CardContent>
        </Card>
        {op.message && (
          <Card>
            <CardHeader>
              <CardTitle>Message</CardTitle>
            </CardHeader>
            <CardContent>
              <p data-testid="message" className="text-sm break-words whitespace-pre-wrap">
                {op.message}
              </p>
            </CardContent>
          </Card>
        )}
        <Card>
          <CardHeader>
            <CardTitle>Params</CardTitle>
          </CardHeader>
          <CardContent>
            <pre
              aria-label="Params"
              className="bg-muted overflow-x-auto rounded-md p-3 font-mono text-xs"
            >
              {JSON.stringify(op.params ?? {}, null, 2)}
            </pre>
          </CardContent>
        </Card>
      </div>
      <ConfirmDialog
        open={open}
        onOpenChange={setOpen}
        title="Cancel this operation"
        description="The operation stops. Nothing is changed on the cluster."
        confirmLabel="Cancel it"
        destructive
        pending={cancel.isPending}
        onConfirm={() => cancel.mutate()}
      >
        {showError && <MutationError error={cancel.error} />}
      </ConfirmDialog>
    </>
  )
}
