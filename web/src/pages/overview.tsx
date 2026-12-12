import { useQuery } from '@tanstack/react-query'
import { Activity, ListChecks } from 'lucide-react'
import type { ReactNode } from 'react'
import { Link } from 'react-router'
import { api } from '@/api/client'
import { useCursorList } from '@/api/cursor-list'
import { usePollInterval } from '@/api/polling'
import type { components } from '@/api/schema'
import { EmptyState } from '@/components/empty-state'
import { PageHeader } from '@/components/page-header'
import { Problem } from '@/components/problem'
import { RelativeTime } from '@/components/relative-time'
import { StatusBadge } from '@/components/status-badge'
import { Card, CardContent, CardHeader, CardTitle } from '@/components/ui/card'
import { Skeleton } from '@/components/ui/skeleton'

type Summary = components['schemas']['Summary']
type Operation = components['schemas']['Operation']
type AuditEntry = components['schemas']['AuditEntry']

const sum = (m: Record<string, number>) => Object.values(m).reduce((a, b) => a + b, 0)

function StatCard({
  title,
  value,
  breakdown,
}: {
  title: string
  value: number
  breakdown?: Record<string, number>
}) {
  const entries = Object.entries(breakdown ?? {}).sort((a, b) => b[1] - a[1])
  return (
    <Card>
      <CardHeader>
        <CardTitle className="text-muted-foreground text-sm font-medium">{title}</CardTitle>
      </CardHeader>
      <CardContent className="flex flex-col gap-3">
        <p className="num text-3xl font-semibold tracking-tight">{value}</p>
        {breakdown && (
          <ul className="flex flex-wrap gap-x-3 gap-y-1.5">
            {entries.length === 0 && <li className="text-muted-foreground text-xs">None</li>}
            {entries.map(([k, n]) => (
              <li key={k} className="flex items-center gap-1.5">
                <StatusBadge value={k} />
                <span className="num text-muted-foreground text-xs">{n}</span>
              </li>
            ))}
          </ul>
        )}
      </CardContent>
    </Card>
  )
}

function Stats() {
  const interval = usePollInterval()
  const q = useQuery<Summary>({
    queryKey: ['summary'],
    queryFn: async () => {
      const { data } = await api.GET('/v1/summary')
      if (!data) throw new Error('empty answer from /v1/summary')
      return data
    },
    refetchInterval: interval,
    refetchIntervalInBackground: false,
  })
  if (q.error) return <Problem error={q.error} onRetry={() => void q.refetch()} />
  if (!q.data) {
    return (
      <div aria-busy="true" className="grid gap-4 sm:grid-cols-2 xl:grid-cols-3">
        {[0, 1, 2, 3, 4].map((i) => (
          <Skeleton key={i} className="h-32" />
        ))}
      </div>
    )
  }
  const s = q.data
  return (
    <div className="grid gap-4 sm:grid-cols-2 xl:grid-cols-3">
      <StatCard title="Clusters" value={sum(s.clusters)} breakdown={s.clusters} />
      <StatCard title="Instances" value={sum(s.instances)} breakdown={s.instances} />
      <StatCard title="Running operations" value={s.operations.running} />
      <StatCard title="Waiting for approval" value={s.operations.waiting_approval} />
      <StatCard title="Failed in 24 hours" value={s.operations.failed_24h} />
    </div>
  )
}

function Section({
  id,
  title,
  link,
  children,
}: {
  id: string
  title: string
  link?: ReactNode
  children: ReactNode
}) {
  return (
    <section aria-labelledby={id}>
      <Card>
        <CardHeader className="flex flex-row items-center justify-between">
          <CardTitle id={id} className="text-base">
            {title}
          </CardTitle>
          {link}
        </CardHeader>
        <CardContent className="px-0">{children}</CardContent>
      </Card>
    </section>
  )
}

function RowList({ children }: { children: ReactNode }) {
  return <ul className="divide-y border-y">{children}</ul>
}

const rowClass = 'flex items-center justify-between gap-4 px-6 py-2.5 text-sm'

function RecentOperations() {
  const list = useCursorList<Operation>('/v1/operations', { limit: 5 })
  const rows = list.rows.slice(0, 5)
  return (
    <Section
      id="recent-operations"
      title="Recent operations"
      link={
        <Link to="/operations" className="text-sm underline-offset-4 hover:underline">
          View all →
        </Link>
      }
    >
      {list.error ? (
        <div className="px-6">
          <Problem error={list.error} onRetry={list.refetch} />
        </div>
      ) : list.isLoading ? (
        <Skeleton aria-busy="true" className="mx-6 h-24" />
      ) : rows.length === 0 ? (
        <EmptyState icon={ListChecks} title="No operations yet" />
      ) : (
        <RowList>
          {rows.map((op) => (
            <li key={op.id} className={rowClass}>
              <div className="min-w-0">
                <Link
                  to={`/operations/${encodeURIComponent(op.id ?? '')}`}
                  className="font-medium underline-offset-4 hover:underline"
                >
                  {op.kind} {op.instance && <span className="font-mono">{op.instance}</span>}
                </Link>
                <p className="text-muted-foreground truncate font-mono text-xs">{op.cluster}</p>
              </div>
              <div className="flex shrink-0 items-center gap-3">
                <StatusBadge value={op.state ?? ''} kind="operation" />
                <span className="text-muted-foreground text-xs">
                  <RelativeTime at={op.created_at} />
                </span>
              </div>
            </li>
          ))}
        </RowList>
      )}
    </Section>
  )
}

// Only clusters and addons have a page to open.
function objectLink(kind?: string, key?: string): string | null {
  if (!key) return null
  if (kind === 'cluster') return `/clusters/${encodeURIComponent(key)}`
  if (kind === 'addon') return `/admin/addons/${encodeURIComponent(key)}`
  return null
}

function RecentActivity() {
  const list = useCursorList<AuditEntry>('/v1/audit', { limit: 8 })
  const rows = list.rows.slice(0, 8)
  return (
    <Section id="recent-activity" title="Recent activity">
      {list.error ? (
        <div className="px-6">
          <Problem error={list.error} onRetry={list.refetch} />
        </div>
      ) : list.isLoading ? (
        <Skeleton aria-busy="true" className="mx-6 h-24" />
      ) : rows.length === 0 ? (
        <EmptyState icon={Activity} title="No activity yet" />
      ) : (
        <RowList>
          {rows.map((e) => {
            const object = `${e.object_kind}/${e.object_key}`
            const to = objectLink(e.object_kind, e.object_key)
            return (
              <li key={e.id} className={rowClass}>
                <div className="min-w-0">
                  <p>
                    <span className="font-medium">{e.action}</span>{' '}
                    {to ? (
                      <Link to={to} className="font-mono underline-offset-4 hover:underline">
                        {object}
                      </Link>
                    ) : (
                      <span className="font-mono">{object}</span>
                    )}
                  </p>
                  <p className="text-muted-foreground truncate text-xs">
                    <span>{e.actor}</span>
                  </p>
                </div>
                <span className="text-muted-foreground shrink-0 text-xs">
                  <RelativeTime at={e.at} />
                </span>
              </li>
            )
          })}
        </RowList>
      )}
    </Section>
  )
}

export default function Overview() {
  return (
    <>
      <PageHeader title="Overview" subtitle="Clusters, instances and operations at a glance." />
      <div className="flex flex-col gap-6">
        <Stats />
        <div className="grid gap-6 lg:grid-cols-2">
          <RecentOperations />
          <RecentActivity />
        </div>
      </div>
    </>
  )
}
