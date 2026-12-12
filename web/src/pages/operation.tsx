import { useParams } from 'react-router'
import { ComingSoon } from '@/components/coming-soon'

export default function Operation() {
  const { id = '' } = useParams()
  return (
    <ComingSoon
      title="Operation"
      breadcrumb={[{ label: 'Operations', to: '/operations' }, { label: id }]}
    />
  )
}
