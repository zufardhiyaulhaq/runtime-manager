import { Suspense } from 'react'
import { Route, Routes } from 'react-router'
import { Skeleton } from '@/components/ui/skeleton'
import { lazyPage } from '@/lib/chunk-reload'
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
const Events = lazyPage(() => import('@/pages/admin/events'))

function Loading() {
  return (
    <div aria-busy="true" className="flex flex-col gap-3">
      <Skeleton className="h-8 w-48" />
      <Skeleton className="h-40 w-full" />
    </div>
  )
}

export function AppRoutes() {
  return (
    <Suspense fallback={<Loading />}>
      <Routes>
        <Route index element={<Overview />} />
        <Route path="clusters" element={<Clusters />} />
        <Route path="clusters/:c" element={<Cluster />} />
        <Route path="clusters/:c/install" element={<Install />} />
        <Route path="clusters/:c/instances/:n" element={<Install />} />
        <Route path="operations" element={<Operations />} />
        <Route path="operations/:id" element={<Operation />} />
        <Route path="admin/addons" element={<Addons />} />
        <Route path="admin/addons/:a" element={<Addon />} />
        <Route path="admin/argocd" element={<ArgoCD />} />
        <Route path="admin/adopt" element={<Adopt />} />
        <Route path="admin/sources" element={<Sources />} />
        <Route path="admin/events" element={<Events />} />
        <Route path="*" element={<NotFound />} />
      </Routes>
    </Suspense>
  )
}
