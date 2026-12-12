import { useParams } from 'react-router'
import { useMe } from '@/api/session'
import { ComingSoon } from '@/components/coming-soon'
import { can } from '@/lib/roles'

export default function Addon() {
  const { a = '' } = useParams()
  const { data: me } = useMe()
  return (
    <ComingSoon
      title={a}
      breadcrumb={[{ label: 'Catalog', to: '/admin/addons' }, { label: a }]}
      note={can(me, 'admin') ? undefined : 'Read only'}
    />
  )
}
