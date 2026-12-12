import { useMe } from '@/api/session'
import { ComingSoon } from '@/components/coming-soon'
import { can } from '@/lib/roles'

export default function Sources() {
  const { data: me } = useMe()
  return (
    <ComingSoon
      title="Sources"
      breadcrumb={[{ label: 'Admin' }, { label: 'Sources' }]}
      note={can(me, 'admin') ? undefined : 'Read only'}
    />
  )
}
