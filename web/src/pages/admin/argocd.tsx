import { useMe } from '@/api/session'
import { ComingSoon } from '@/components/coming-soon'
import { can } from '@/lib/roles'

export default function ArgoCD() {
  const { data: me } = useMe()
  return (
    <ComingSoon
      title="ArgoCD"
      breadcrumb={[{ label: 'Admin' }, { label: 'ArgoCD' }]}
      note={can(me, 'admin') ? undefined : 'Read only'}
    />
  )
}
