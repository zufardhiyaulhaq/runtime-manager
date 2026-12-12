import { Button } from '@/components/ui/button'

export function LoadMore({
  hasMore,
  loading,
  onClick,
}: {
  hasMore: boolean
  loading?: boolean
  onClick: () => void
}) {
  if (!hasMore) return null
  return (
    <div className="flex justify-center py-3">
      <Button variant="outline" size="sm" disabled={loading} onClick={onClick}>
        {loading ? 'Loading…' : 'Load more'}
      </Button>
    </div>
  )
}
