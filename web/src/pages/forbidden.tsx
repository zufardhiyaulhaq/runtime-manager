import { PageHeader } from '@/components/page-header'

export default function Forbidden() {
  return (
    <>
      <PageHeader title="No access" />
      <p role="alert" className="text-sm">
        Your role does not allow this.
      </p>
    </>
  )
}
