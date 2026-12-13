import { Suspense, type ReactNode } from 'react'
import { Outlet, Route, Routes } from 'react-router'
import { useMe } from '@/api/session'
import { Skeleton } from '@/components/ui/skeleton'
import { lazyPage } from '@/lib/chunk-reload'
import { can, type Action } from '@/lib/roles'
import Forbidden from '@/pages/forbidden'
import NotFound from '@/pages/not-found'
import Overview from '@/pages/overview'

const Clusters = lazyPage(() => import('@/pages/clusters'))
const Cluster = lazyPage(() => import('@/pages/cluster'))
// One page does install, upgrade and change values.
const Install = lazyPage(() => import('@/pages/install'))
const Operations = lazyPage(() => import('@/pages/operations'))
const Operation = lazyPage(() => import('@/pages/operation'))
const Addons = lazyPage(() => import('@/pages/admin/addons'))
const Addon = lazyPage(() => import('@/pages/admin/addon'))
const ArgoCD = lazyPage(() => import('@/pages/admin/argocd'))
const Adopt = lazyPage(() => import('@/pages/admin/adopt'))
const Sources = lazyPage(() => import('@/pages/admin/sources'))

function Loading() {
  return (
    <div aria-busy="true" className="flex flex-col gap-3">
      <Skeleton className="h-8 w-48" />
      <Skeleton className="h-40 w-full" />
    </div>
  )
}

// Need shows its children only when the user has the role. The server still
// checks every call; this keeps the UI from showing what would fail.
function Need({ action, children }: { action: Action; children?: ReactNode }) {
  const { data: me, isPending } = useMe()
  if (isPending) return <Loading />
  if (!can(me, action)) return <Forbidden />
  return children ?? <Outlet />
}

export function AppRoutes() {
  return (
    <Suspense fallback={<Loading />}>
      <Routes>
        <Route element={<Need action="read" />}>
          <Route index element={<Overview />} />
          <Route path="clusters" element={<Clusters />} />
          <Route path="clusters/:c" element={<Cluster />} />
          <Route
            path="clusters/:c/install"
            element={
              <Need action="write">
                <Install />
              </Need>
            }
          />
          <Route path="clusters/:c/instances/:n" element={<Install />} />
          <Route path="operations" element={<Operations />} />
          <Route path="operations/:id" element={<Operation />} />
          {/* Admin pages open for every role. They show read-only to non-admins. */}
          <Route path="admin/addons" element={<Addons />} />
          <Route path="admin/addons/:a" element={<Addon />} />
          <Route path="admin/argocd" element={<ArgoCD />} />
          <Route path="admin/adopt" element={<Adopt />} />
          <Route path="admin/sources" element={<Sources />} />
          <Route path="*" element={<NotFound />} />
        </Route>
      </Routes>
    </Suspense>
  )
}
