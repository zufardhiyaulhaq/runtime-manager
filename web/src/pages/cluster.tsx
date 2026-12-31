import { useQuery } from '@tanstack/react-query'
import { useState } from 'react'
import { Link, useParams, useSearchParams } from 'react-router'
import { api } from '@/api/client'
import { usePollInterval } from '@/api/polling'
import { useMe } from '@/api/session'
import { PageHeader } from '@/components/page-header'
import { Problem } from '@/components/problem'
import { StatusBadge } from '@/components/status-badge'
import { Button } from '@/components/ui/button'
import { Skeleton } from '@/components/ui/skeleton'
import { Tabs, TabsContent, TabsList, TabsTrigger } from '@/components/ui/tabs'
import { can } from '@/lib/roles'
import { OffboardDialog, RELOAD, RotateDialog, UninstallDialog } from './cluster-actions'
import { AddressDialog, canChangeLogin, LoginDialog } from './cluster-login'
import {
  ActivityTab,
  CapabilitiesTab,
  InstancesTab,
  NamespacesTab,
  OperationsTab,
  OrphansTab,
} from './cluster-tabs'

const TABS = [
  ['instances', 'Instances'],
  ['namespaces', 'Namespaces'],
  ['capabilities', 'Capabilities'],
  ['operations', 'Operations'],
  ['activity', 'Activity'],
  ['orphans', 'Orphans'],
] as const

// The API puts this before a last_error that is not an error.
const NOTE = 'note: '

export default function Cluster() {
  const { c = '' } = useParams()
  const { data: me } = useMe()
  const interval = usePollInterval()
  const [params, setParams] = useSearchParams()
  const [uninstall, setUninstall] = useState<string | null>(null)
  const [offboard, setOffboard] = useState(false)
  const [login, setLogin] = useState<'rotate' | 'address' | 'login' | null>(null)
  const [done, setDone] = useState('')
  // The ETag the user saw when a dialog opened. A refetch must not change it.
  const [pinned, setPinned] = useState('')

  const q = useQuery({
    queryKey: ['cluster', c],
    queryFn: async () => {
      const { data, response } = await api.GET('/v1/clusters/{c}', {
        params: { path: { c } },
      })
      return { cluster: data ?? {}, etag: response.headers.get('ETag') ?? undefined }
    },
    refetchInterval: interval,
    refetchIntervalInBackground: false,
  })

  const crumbs = [{ label: 'Clusters', to: '/clusters' }, { label: c }]
  if (q.error) {
    return (
      <>
        <PageHeader breadcrumb={crumbs} title={c} />
        <Problem error={q.error} onRetry={() => void q.refetch()} />
      </>
    )
  }
  if (!q.data) {
    return (
      <>
        <PageHeader breadcrumb={crumbs} title={c} />
        <Skeleton aria-busy="true" className="h-24" />
      </>
    )
  }

  const { cluster, etag } = q.data
  const noRv = !etag
  const tab = TABS.some(([v]) => v === params.get('tab')) ? params.get('tab')! : 'instances'
  const canWrite = can(me, 'write')
  const isAdmin = can(me, 'admin')
  const offboarded = cluster.state === 'OFFBOARDED'
  // runtime-manager does not own the ArgoCD record and login of an adopted
  // cluster, so it cannot change them, and the delete is a release.
  const adopted = cluster.origin === 'adopted'
  const onboarding = cluster.state === 'ONBOARDING'
  const notInstalled = cluster.auto_install_errors ?? []
  const labels = Object.entries(cluster.labels ?? {}).map(([k, v]) => `${k}=${v}`)
  // Only for a change that this page made itself.
  const pinAgain = async () => {
    const { data } = await q.refetch()
    if (data?.etag) setPinned(data.etag)
  }

  return (
    <>
      <PageHeader
        breadcrumb={crumbs}
        title={c}
        subtitle={
          <span className="flex flex-wrap items-center gap-x-3 gap-y-1">
            <StatusBadge value={cluster.state ?? ''} kind="cluster" />
            {adopted && <StatusBadge value="adopted" />}
            {cluster.env && <span>{cluster.env}</span>}
            {cluster.provider && <span>{cluster.provider}</span>}
            {cluster.k8s_version && <span className="font-mono">{cluster.k8s_version}</span>}
          </span>
        }
        actions={
          <>
            {canWrite && !offboarded && (
              <Button asChild>
                <Link to={`/clusters/${encodeURIComponent(c)}/install`}>Install</Link>
              </Button>
            )}
            {isAdmin &&
              !adopted &&
              cluster.state === 'READY' &&
              (
                [
                  ['rotate', 'Rotate token'],
                  ['address', 'Change address'],
                  ...(canChangeLogin(cluster) ? [['login', 'Change login'] as const] : []),
                ] as const
              ).map(([kind, label]) => (
                <Button
                  key={kind}
                  variant="outline"
                  disabled={noRv}
                  onClick={() => {
                    setPinned(etag ?? '')
                    setDone('')
                    setLogin(kind)
                  }}
                >
                  {label}
                </Button>
              ))}
            {isAdmin && !offboarded && (
              <Button
                variant="destructive"
                disabled={noRv}
                onClick={() => {
                  setPinned(etag ?? '')
                  setOffboard(true)
                }}
              >
                {adopted ? 'Release' : 'Offboard'}
              </Button>
            )}
          </>
        }
      />

      <div className="mb-6 flex flex-col gap-2 text-sm">
        {labels.length > 0 && (
          <ul aria-label="Labels" className="flex flex-wrap gap-1">
            {labels.map((l) => (
              <li key={l} className="bg-muted rounded px-1.5 py-0.5 font-mono text-xs">
                {l}
              </li>
            ))}
          </ul>
        )}
        {cluster.inventory && (
          <p>
            Inventory <span className="font-mono">{cluster.inventory}</span>
          </p>
        )}
        {cluster.inventory_missing && (
          <p className="self-start rounded-full bg-amber-50 px-2 py-0.5 text-xs font-medium text-amber-800 ring-1 ring-amber-600/25 ring-inset dark:bg-amber-500/10 dark:text-amber-300">
            Missing from inventory
          </p>
        )}
        {cluster.inventory_note && (
          <p className="text-muted-foreground">{cluster.inventory_note}</p>
        )}
        {adopted && onboarding && (
          <p>
            The adopt of this cluster is not finished. If it stays like this, send the same adopt
            call again, or release the cluster and adopt it again.
          </p>
        )}
        {!adopted && onboarding && (
          <p>
            The onboarding of this cluster is not finished. If it stays like this, send the same
            onboard call again, or offboard the cluster to free its name.
          </p>
        )}
        {cluster.last_error?.startsWith(NOTE) ? (
          <p className="text-muted-foreground">{cluster.last_error.slice(NOTE.length)}</p>
        ) : (
          cluster.last_error && <Problem error={new Error(cluster.last_error)} />
        )}
        {notInstalled.length > 0 && (
          <Problem
            error={
              new Error(
                'These addons were not installed when the cluster became ready. They are not tried again.' +
                  (canWrite ? ' Install each one when its problem is solved.' : ''),
              )
            }
          >
            <ul className="mt-2 flex list-disc flex-col gap-1 pl-5">
              {notInstalled.map((f) => (
                <li key={f.addon}>
                  <span className="font-mono">{f.addon}</span>: {f.error}{' '}
                  {canWrite && (
                    <Link
                      className="font-medium underline"
                      to={`/clusters/${encodeURIComponent(c)}/install?addon=${encodeURIComponent(f.addon)}`}
                    >
                      Install {f.addon}
                    </Link>
                  )}
                </li>
              ))}
            </ul>
          </Problem>
        )}
        {isAdmin && noRv && <p role="alert">{RELOAD}</p>}
        {done && <p role="status">{done}</p>}
      </div>

      <Tabs value={tab} onValueChange={(v) => setParams({ tab: v }, { replace: true })}>
        <TabsList>
          {TABS.map(([v, label]) => (
            <TabsTrigger key={v} value={v}>
              {label}
            </TabsTrigger>
          ))}
        </TabsList>
        <TabsContent value="instances">
          <InstancesTab cluster={c} canWrite={canWrite} onUninstall={setUninstall} />
        </TabsContent>
        <TabsContent value="namespaces">
          <NamespacesTab cluster={c} canWrite={canWrite} />
        </TabsContent>
        <TabsContent value="capabilities">
          <CapabilitiesTab cluster={c} />
        </TabsContent>
        <TabsContent value="operations">
          <OperationsTab cluster={c} />
        </TabsContent>
        <TabsContent value="activity">
          <ActivityTab cluster={c} />
        </TabsContent>
        <TabsContent value="orphans">
          <OrphansTab cluster={c} />
        </TabsContent>
      </Tabs>

      {canWrite && (
        <UninstallDialog
          cluster={c}
          instance={uninstall ?? ''}
          open={uninstall !== null}
          onOpenChange={(o) => !o && setUninstall(null)}
        />
      )}
      {isAdmin && (
        <>
          <OffboardDialog
            cluster={c}
            adopted={adopted}
            madeAccount={!adopted && cluster.auth_strategy === 'serviceaccount-token'}
            etag={pinned}
            open={offboard}
            onOpenChange={setOffboard}
          />
          {/* Each one can hold a login, so it is mounted only while it is open. */}
          {login === 'rotate' && (
            <RotateDialog
              cluster={c}
              etag={pinned}
              open
              onOpenChange={(o) => !o && setLogin(null)}
              onPartlySaved={pinAgain}
              onRotated={() => setDone('Token rotated.')}
            />
          )}
          {login === 'address' && (
            <AddressDialog
              cluster={cluster}
              etag={pinned}
              open
              onOpenChange={(o) => !o && setLogin(null)}
              onPartlySaved={pinAgain}
            />
          )}
          {login === 'login' && (
            <LoginDialog
              cluster={cluster}
              etag={pinned}
              open
              onOpenChange={(o) => !o && setLogin(null)}
              onPartlySaved={pinAgain}
              onChanged={() => setDone('Login changed.')}
            />
          )}
        </>
      )}
    </>
  )
}
