import { useQuery } from '@tanstack/react-query'
import { type ReactNode } from 'react'
import { Link, useParams } from 'react-router'
import { api } from '@/api/client'
import { useHidden } from '@/api/polling'
import { PageHeader } from '@/components/page-header'
import { Problem } from '@/components/problem'
import { RelativeTime } from '@/components/relative-time'
import { StatusBadge } from '@/components/status-badge'
import { Card, CardContent, CardHeader, CardTitle } from '@/components/ui/card'
import { Skeleton } from '@/components/ui/skeleton'

export const POLL_ACTIVE_MS = 2000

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
  const hidden = useHidden()

  const q = useQuery({
    queryKey: ['operation', id],
    queryFn: async () => {
      const { data } = await api.GET('/v1/operations/{id}', { params: { path: { id } } })
      return data ?? {}
    },
    // Poll fast while the Operation can still change. Stop on a final state
    // and while the page is hidden.
    refetchInterval: (query) =>
      !hidden && query.state.data?.state === 'RUNNING' ? POLL_ACTIVE_MS : false,
    refetchIntervalInBackground: false,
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
  const cluster = op.cluster ?? ''
  const instance = op.instance ?? ''
  return (
    <>
      <PageHeader
        breadcrumb={crumbs}
        title={kind || 'Operation'}
        subtitle={<StatusBadge value={op.state ?? ''} kind="operation" />}
      />
      <div className="flex flex-col gap-4">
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
    </>
  )
}
