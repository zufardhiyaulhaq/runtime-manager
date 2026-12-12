import { useParams } from 'react-router'
import { ComingSoon } from '@/components/coming-soon'

export default function Install() {
  const { c = '' } = useParams()
  return (
    <ComingSoon
      title="Install"
      breadcrumb={[
        { label: 'Clusters', to: '/clusters' },
        { label: c, to: `/clusters/${encodeURIComponent(c)}` },
        { label: 'Install' },
      ]}
    />
  )
}
