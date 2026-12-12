import { useParams } from 'react-router'
import { ComingSoon } from '@/components/coming-soon'

export default function Cluster() {
  const { c = '' } = useParams()
  return (
    <ComingSoon title={c} breadcrumb={[{ label: 'Clusters', to: '/clusters' }, { label: c }]} />
  )
}
