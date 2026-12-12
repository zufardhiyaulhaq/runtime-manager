import { Card, CardContent } from '@/components/ui/card'
import { PageHeader, type Crumb } from './page-header'

// A small page for a screen that a later task builds.
export function ComingSoon({
  title,
  breadcrumb,
  note,
}: {
  title: string
  breadcrumb?: Crumb[]
  note?: string
}) {
  return (
    <>
      <PageHeader title={title} breadcrumb={breadcrumb} />
      {note && <p className="text-muted-foreground mb-4 text-sm">{note}</p>}
      <Card>
        <CardContent className="text-muted-foreground text-sm">Coming soon.</CardContent>
      </Card>
    </>
  )
}
