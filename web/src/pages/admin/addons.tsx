import { useMe } from '@/api/session'
import { ComingSoon } from '@/components/coming-soon'
import { can } from '@/lib/roles'

export default function Addons() {
  const { data: me } = useMe()
  return (
    <ComingSoon
      title="Catalog"
      breadcrumb={[{ label: 'Admin' }, { label: 'Catalog' }]}
      note={can(me, 'admin') ? undefined : 'Read only'}
    />
  )
}
