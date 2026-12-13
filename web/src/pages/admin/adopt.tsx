import { useMutation, useQueryClient } from '@tanstack/react-query'
import { GitBranch, Server } from 'lucide-react'
import { useId, useRef, useState, type FormEvent, type ReactNode } from 'react'
import { Link, useSearchParams } from 'react-router'
import { api } from '@/api/client'
import { useCursorList } from '@/api/cursor-list'
import type { components } from '@/api/schema'
import { useMe } from '@/api/session'
import { ClusterFields, EMPTY_META, Field, metaRequest } from '@/components/cluster-fields'
import { DataTable, type Column } from '@/components/data-table'
import { EmptyState } from '@/components/empty-state'
import { FilterBox, matches } from '@/components/filter-box'
import { NativeSelect } from '@/components/native-select'
import { PageHeader } from '@/components/page-header'
import { Problem } from '@/components/problem'
import { StatusBadge } from '@/components/status-badge'
import { Button } from '@/components/ui/button'
import { Card } from '@/components/ui/card'
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from '@/components/ui/dialog'
import { Skeleton } from '@/components/ui/skeleton'
import { can } from '@/lib/roles'

type ArgoCDInstance = components['schemas']['ArgoCDInstance']
type UnmanagedCluster = components['schemas']['UnmanagedCluster']
type AdoptRequest = components['schemas']['AdoptClusterRequest']
type Plan = components['schemas']['AdoptClusterPlan']

const UNMANAGED = '/v1/argocd-instances/{i}/unmanaged-clusters'
// Each read of this list is one cluster list call to ArgoCD, so it polls less
// often than the lists that come from runtime-manager's own database.
const UNMANAGED_POLL_MS = 60_000

function ClusterLink({ name }: { name: string }) {
  return (
    <Link
      to={`/clusters/${encodeURIComponent(name)}`}
      className="font-medium underline underline-offset-4"
    >
      Open {name}
    </Link>
  )
}

function Item({ label, children }: { label: string; children: ReactNode }) {
  return (
    <div className="flex flex-col gap-1">
      <dt className="text-muted-foreground text-xs">{label}</dt>
      <dd className="text-sm break-words">{children}</dd>
    </div>
  )
}

function PlanView({ plan, stale }: { plan: Plan; stale: boolean }) {
  const title = useId()
  const labels = Object.entries(plan.labels).map(([k, v]) => `${k}=${v}`)
  return (
    <section aria-labelledby={title} className="flex flex-col gap-3 rounded-lg border p-4">
      <h3 id={title} className="font-semibold">
        Preview
      </h3>
      {stale && (
        <p className="text-muted-foreground text-sm">
          The values changed after this preview. Press Preview again to see the new result.
        </p>
      )}
      <dl className="grid gap-3 sm:grid-cols-2">
        <Item label="Environment">{plan.env}</Item>
        <Item label="Provider">{plan.provider || 'Not set'}</Item>
        <Item label="Labels">
          {labels.length === 0 ? (
            'No labels'
          ) : (
            <ul className="flex flex-wrap gap-1">
              {labels.map((l) => (
                <li key={l} className="bg-muted rounded px-1.5 py-0.5 font-mono text-xs break-all">
                  {l}
                </li>
              ))}
            </ul>
          )}
        </Item>
        <Item label="ArgoCD project">
          <span className="font-mono">{plan.project}</span>
          <p className="text-muted-foreground text-xs">
            {plan.project_exists ? 'It exists already.' : 'Adopt creates it.'}
          </p>
        </Item>
        <Item label="Applications in the project">
          {plan.apps_in_project.length === 0 ? (
            'None'
          ) : (
            <>
              <ul className="font-mono text-xs">
                {plan.apps_in_project.map((a) => (
                  <li key={a}>{a}</li>
                ))}
              </ul>
              <p className="text-muted-foreground text-xs">
                Adopt does not change them. A later release waits until they are gone.
              </p>
            </>
          )}
        </Item>
      </dl>
    </section>
  )
}

function AdoptForm({
  instance,
  name,
  onAdopted,
  onClose,
}: {
  instance: string
  name: string
  onAdopted: (name: string) => void
  onClose: () => void
}) {
  const client = useQueryClient()
  const [meta, setMeta] = useState(EMPTY_META)
  const body: AdoptRequest = { argocd_instance: instance, ...metaRequest(meta) }
  // isCurrent is true when the request holds the values the form has now.
  const isCurrent = (sent?: AdoptRequest) => JSON.stringify(sent) === JSON.stringify(body)

  // refreshLists reads the records and the clusters again. It waits only for
  // the records, so the row is gone when the form closes.
  const refreshLists = () => {
    void client.invalidateQueries({ queryKey: ['list', '/v1/clusters'] })
    void client.invalidateQueries({ queryKey: ['cluster', name] })
    void client.invalidateQueries({ queryKey: ['summary'] })
    return client.invalidateQueries({ queryKey: ['list', UNMANAGED] })
  }

  const preview = useMutation({
    mutationFn: async (req: AdoptRequest) => {
      const { data } = await api.POST('/v1/clusters/{c}:adopt', {
        params: { path: { c: name }, query: { dry_run: true } },
        body: req,
      })
      // A cluster that is adopted already comes back as a Cluster, not a Plan.
      return data && 'project' in data ? data : null
    },
    onSuccess: (plan) => {
      if (!plan) void refreshLists()
    },
  })
  const adopt = useMutation({
    mutationFn: async (req: AdoptRequest) => {
      await api.POST('/v1/clusters/{c}:adopt', { params: { path: { c: name } }, body: req })
    },
    onSuccess: async () => {
      await refreshLists()
      onAdopted(name)
    },
    // A failed adopt may leave the cluster ONBOARDING, and then the lists change too.
    onError: () => void refreshLists(),
  })

  const plan = preview.data
  const current = isCurrent(preview.variables)
  const busy = preview.isPending || adopt.isPending

  function submit(e: FormEvent) {
    e.preventDefault()
    if (busy) return
    adopt.reset()
    preview.mutate(body)
  }

  return (
    <form onSubmit={submit} className="flex flex-col gap-4" noValidate>
      <p className="text-muted-foreground text-sm">
        All fields are optional. They default to the labels on the ArgoCD record: Environment to the
        label env, Provider to the label provider. Labels you add here win over the labels of the
        record.
      </p>
      <ClusterFields value={meta} onChange={setMeta} />
      {plan && <PlanView plan={plan} stale={!current} />}
      {plan === null && (
        <p role="status" className="text-sm">
          This cluster is adopted already. <ClusterLink name={name} />
        </p>
      )}
      {preview.error && current && <Problem error={preview.error} />}
      {adopt.error && isCurrent(adopt.variables) && <Problem error={adopt.error} />}
      <DialogFooter>
        <Button type="button" variant="outline" onClick={onClose}>
          Cancel
        </Button>
        <Button type="submit" variant="outline" disabled={busy}>
          {preview.isPending ? 'Loading…' : 'Preview'}
        </Button>
        <Button
          type="button"
          disabled={!plan || !current || busy}
          onClick={() => adopt.mutate(body)}
        >
          {adopt.isPending ? 'Adopting…' : 'Adopt'}
        </Button>
      </DialogFooter>
    </form>
  )
}

function Records({ instance, isAdmin }: { instance: string; isAdmin: boolean }) {
  const list = useCursorList<UnmanagedCluster>(UNMANAGED, { i: instance }, UNMANAGED_POLL_MS)
  const [filter, setFilter] = useState('')
  // The form keeps its name, so it stays when its row leaves the list.
  const [form, setForm] = useState({ name: '', open: false })
  const [adopted, setAdopted] = useState<string | null>(null)
  const done = useRef<HTMLParagraphElement>(null)
  const opener = useRef<HTMLButtonElement>(null)

  const columns: Column<UnmanagedCluster>[] = [
    {
      id: 'name',
      header: 'Name',
      cell: (r) => <span className="font-mono font-medium">{r.name}</span>,
    },
    {
      id: 'server',
      header: 'Server',
      cell: (r) => <span className="font-mono text-xs">{r.server}</span>,
      className: 'min-w-56 max-w-xs break-all whitespace-normal',
    },
    { id: 'version', header: 'Version', cell: (r) => r.server_version || 'Unknown' },
    {
      id: 'connection',
      header: 'Connection',
      cell: (r) => <StatusBadge value={r.connection_state ?? ''} />,
    },
    {
      id: 'adopt',
      header: 'Adopt',
      className: 'min-w-48 max-w-sm break-words whitespace-normal',
      cell: (r) => {
        if (!r.adoptable) return <span className="text-muted-foreground">{r.reason}</span>
        if (!isAdmin) return 'Can be adopted'
        return (
          <Button
            variant="outline"
            size="sm"
            aria-label={`Adopt ${r.name}`}
            onClick={(e) => {
              opener.current = e.currentTarget
              setForm({ name: r.name, open: true })
            }}
          >
            Adopt
          </Button>
        )
      },
    },
  ]
  const rows = list.rows.filter((r) =>
    matches(filter, r.name, r.server, r.server_version, r.connection_state, r.reason),
  )

  return (
    <>
      {adopted && (
        <p ref={done} role="status" tabIndex={-1} className="text-sm">
          {adopted} is adopted. <ClusterLink name={adopted} />
        </p>
      )}
      <FilterBox value={filter} onChange={setFilter} label="Filter records" />
      {list.error ? (
        <Problem error={list.error} onRetry={list.refetch} />
      ) : list.isLoading ? (
        <Skeleton aria-busy="true" className="h-40" />
      ) : (
        <Card className="py-0">
          <DataTable
            label="Clusters to adopt"
            columns={columns}
            rows={rows}
            // ArgoCD can have more than one record with a name.
            rowKey={(r) => `${r.name} ${r.server}`}
            empty={
              filter ? (
                <EmptyState icon={Server} title="No record matches" />
              ) : (
                <EmptyState
                  icon={Server}
                  title="Nothing to adopt"
                  description="runtime-manager manages every cluster that this ArgoCD instance has."
                />
              )
            }
          />
        </Card>
      )}
      <Dialog open={form.open} onOpenChange={(open) => setForm({ ...form, open })}>
        <DialogContent
          className="max-h-[90vh] overflow-y-auto sm:max-w-xl"
          onCloseAutoFocus={(e) => {
            // Back to the button that opened the form. After an adopt it is
            // gone, so the focus goes to the result.
            e.preventDefault()
            const to = adopted === form.name ? done.current : opener.current
            to?.focus()
          }}
        >
          <DialogHeader>
            <DialogTitle>Adopt {form.name}</DialogTitle>
            <DialogDescription>
              runtime-manager then manages addons on this cluster. It does not change the ArgoCD
              cluster record or its login, and it installs no addon now.
            </DialogDescription>
          </DialogHeader>
          <AdoptForm
            key={form.name}
            instance={instance}
            name={form.name}
            onAdopted={(name) => {
              setAdopted(name)
              // The user may have closed this form and opened another one.
              setForm((now) => (now.name === name ? { ...now, open: false } : now))
            }}
            onClose={() => setForm({ ...form, open: false })}
          />
        </DialogContent>
      </Dialog>
    </>
  )
}

export default function Adopt() {
  const { data: me } = useMe()
  const isAdmin = can(me, 'admin')
  const [params, setParams] = useSearchParams()
  const argocd = useCursorList<ArgoCDInstance>('/v1/argocd-instances', { limit: 500 })

  const loaded = argocd.rows.map((i) => i.name ?? '')
  const asked = params.get('instance') ?? ''
  const instance = asked || (loaded.length === 1 ? loaded[0]! : '')
  // An instance from the URL stays in the picker, also when it does not exist:
  // the list then shows the server's answer.
  const names = instance === '' || loaded.includes(instance) ? loaded : [instance, ...loaded]

  return (
    <>
      <PageHeader
        breadcrumb={[{ label: 'Admin' }, { label: 'Adopt clusters' }]}
        title="Adopt clusters"
        subtitle={
          isAdmin
            ? 'Clusters that ArgoCD has and runtime-manager does not manage yet.'
            : 'Read only. Only an admin can adopt clusters.'
        }
      />
      {argocd.error ? (
        <Problem error={argocd.error} onRetry={argocd.refetch} />
      ) : argocd.isLoading ? (
        <Skeleton aria-busy="true" className="h-40" />
      ) : names.length === 0 ? (
        <Card>
          <EmptyState
            icon={GitBranch}
            title="Add an ArgoCD instance first"
            action={
              isAdmin ? (
                <Button asChild>
                  <Link to="/admin/argocd">Add an ArgoCD instance</Link>
                </Button>
              ) : undefined
            }
          />
        </Card>
      ) : (
        <div className="flex flex-col gap-4">
          <div className="max-w-xs">
            <Field label="ArgoCD instance">
              {(id) => (
                <NativeSelect
                  id={id}
                  value={instance}
                  onChange={(e) =>
                    setParams(e.target.value ? { instance: e.target.value } : {}, {
                      replace: true,
                    })
                  }
                >
                  <option value="">Choose an instance</option>
                  {names.map((n) => (
                    <option key={n} value={n}>
                      {n}
                    </option>
                  ))}
                </NativeSelect>
              )}
            </Field>
          </div>
          {/* The key starts clean for each instance. */}
          {instance && <Records key={instance} instance={instance} isAdmin={isAdmin} />}
        </div>
      )}
    </>
  )
}
