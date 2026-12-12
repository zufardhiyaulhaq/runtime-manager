import { useQuery } from '@tanstack/react-query'
import { useState } from 'react'
import { useNavigate, useParams, useSearchParams } from 'react-router'
import { api } from '@/api/client'
import { useMe } from '@/api/session'
import { PageHeader } from '@/components/page-header'
import { Problem } from '@/components/problem'
import { Button } from '@/components/ui/button'
import { Skeleton } from '@/components/ui/skeleton'
import { Tabs, TabsContent, TabsList, TabsTrigger } from '@/components/ui/tabs'
import { can } from '@/lib/roles'
import { RELOAD } from '../cluster-actions'
import { ActivityTab, OverlaysTab, VersionsTab } from './addon-tabs'
import { AddonDialog, DeleteAddonDialog } from './catalog-dialogs'
import { ownedNote, ownershipOf, RELEASED_NOTE, useCatalogSources } from './queries'
import { readAll } from './queries'
import type { components } from '@/api/schema'

type Addon = components['schemas']['Addon']
type AddonVersion = components['schemas']['AddonVersion']

const TABS = [
  ['versions', 'Versions'],
  ['overlays', 'Overlays'],
  ['activity', 'Activity'],
] as const

export default function Addon() {
  const { a = '' } = useParams()
  const { data: me } = useMe()
  const navigate = useNavigate()
  const [params, setParams] = useSearchParams()
  const [dialog, setDialog] = useState<'edit' | 'delete' | null>(null)
  // The ETag the user saw when a dialog opened.
  const [pinned, setPinned] = useState<string | undefined>()

  const q = useQuery({
    queryKey: ['admin-addon', a],
    refetchOnWindowFocus: false,
    queryFn: async () => {
      const { data, response } = await api.GET('/v1/addons/{a}', { params: { path: { a } } })
      return { addon: data ?? ({} as Addon), etag: response.headers.get('ETag') ?? undefined }
    },
  })
  const sources = useCatalogSources()
  const versions = useQuery({
    queryKey: ['admin-addon', a, 'versions'],
    queryFn: () =>
      readAll<AddonVersion>(async (cursor) => {
        const { data } = await api.GET('/v1/addons/{a}/versions', {
          params: { path: { a }, query: { limit: 100, ...(cursor ? { cursor } : {}) } },
        })
        return data
      }),
  })

  const crumbs = [{ label: 'Catalog', to: '/admin/addons' }, { label: a }]
  if (q.error) {
    return (
      <>
        <PageHeader breadcrumb={crumbs} title={a} />
        <Problem error={q.error} onRetry={() => void q.refetch()} />
      </>
    )
  }
  if (!q.data) {
    return (
      <>
        <PageHeader breadcrumb={crumbs} title={a} />
        <Skeleton aria-busy="true" className="h-24" />
      </>
    )
  }

  const { addon, etag } = q.data
  const isAdmin = can(me, 'admin')
  const owner = ownershipOf(
    addon,
    sources.data?.map((s) => s.name ?? ''),
  )
  const owned = owner === 'owned'
  const tab = TABS.some(([v]) => v === params.get('tab')) ? params.get('tab')! : 'versions'
  const allMissing = !!versions.data && versions.data.every((v) => v.status === 'missing')
  // An owned addon may only be deleted when every version is missing.
  const canEdit = isAdmin && !owned
  const canDelete = isAdmin && (!owned || allMissing)

  const open = (which: 'edit' | 'delete') => {
    setPinned(etag)
    setDialog(which)
  }

  return (
    <>
      <PageHeader
        breadcrumb={crumbs}
        title={a}
        subtitle={
          <span className="flex flex-wrap items-center gap-x-3 gap-y-1">
            {addon.category && <span>{addon.category}</span>}
            {addon.type && <span>{addon.type}</span>}
            {addon.target_namespace && <span className="font-mono">{addon.target_namespace}</span>}
            <span>
              Source <span className="font-mono">{addon.source || 'api'}</span>
            </span>
          </span>
        }
        actions={
          <>
            {canEdit && (
              <Button variant="outline" disabled={!etag} onClick={() => open('edit')}>
                Edit addon
              </Button>
            )}
            {canDelete && (
              <Button variant="destructive" disabled={!etag} onClick={() => open('delete')}>
                Delete addon
              </Button>
            )}
          </>
        }
      />

      <div className="mb-6 flex flex-col gap-2 text-sm">
        {owned && <p>{ownedNote(addon.source ?? '')}</p>}
        {owner === 'released' && <p>{RELEASED_NOTE}</p>}
        {!isAdmin && (
          <p className="text-muted-foreground">Read only. Only an admin can change the catalog.</p>
        )}
        {isAdmin && !etag && <p role="alert">{RELOAD}</p>}
        {(addon.depends_on ?? []).length > 0 && (
          <p>
            Depends on <span className="font-mono">{(addon.depends_on ?? []).join(', ')}</span>
          </p>
        )}
        <p>
          Uninstall policy <span className="font-mono">{addon.uninstall_policy || 'cascade'}</span>
          {addon.allow_freeform_values ? ', free-form values allowed' : ''}
        </p>
      </div>

      <Tabs value={tab} onValueChange={(v) => setParams({ tab: v }, { replace: true })}>
        <TabsList>
          {TABS.map(([v, label]) => (
            <TabsTrigger key={v} value={v}>
              {label}
            </TabsTrigger>
          ))}
        </TabsList>
        <TabsContent value="versions">
          <VersionsTab addon={a} query={versions} isAdmin={isAdmin} owned={owned} />
        </TabsContent>
        <TabsContent value="overlays">
          <OverlaysTab addon={a} canEdit={canEdit} />
        </TabsContent>
        <TabsContent value="activity">
          <ActivityTab addon={a} />
        </TabsContent>
      </Tabs>

      {dialog === 'edit' && (
        <AddonDialog addon={addon} etag={pinned} onClose={() => setDialog(null)} />
      )}
      {dialog === 'delete' && (
        <DeleteAddonDialog
          name={a}
          etag={pinned}
          onClose={() => setDialog(null)}
          onDone={() => void navigate('/admin/addons')}
        />
      )}
    </>
  )
}
