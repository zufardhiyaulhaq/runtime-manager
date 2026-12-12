import { Link } from 'react-router'
import { PageHeader } from '@/components/page-header'

export default function NotFound() {
  return (
    <>
      <PageHeader title="Page not found" subtitle="This address does not match any page." />
      <Link to="/" className="text-sm underline underline-offset-4">
        Go to Overview
      </Link>
    </>
  )
}
