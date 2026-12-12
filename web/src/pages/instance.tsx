import { useParams } from 'react-router'
import { ComingSoon } from '@/components/coming-soon'

export default function Instance() {
  const { c = '', n = '' } = useParams()
  return (
    <ComingSoon
      title={n}
      breadcrumb={[
        { label: 'Clusters', to: '/clusters' },
        { label: c, to: `/clusters/${encodeURIComponent(c)}` },
        { label: n },
      ]}
    />
  )
}
