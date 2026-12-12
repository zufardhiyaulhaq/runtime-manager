import { Tooltip, TooltipContent, TooltipProvider, TooltipTrigger } from '@/components/ui/tooltip'

const UNITS: [Intl.RelativeTimeFormatUnit, number][] = [
  ['year', 365 * 86400],
  ['month', 30 * 86400],
  ['day', 86400],
  ['hour', 3600],
  ['minute', 60],
  ['second', 1],
]

const rtf = new Intl.RelativeTimeFormat('en', { numeric: 'auto' })
const exact = new Intl.DateTimeFormat(undefined, { dateStyle: 'medium', timeStyle: 'long' })

export function formatRelative(date: Date, now: Date = new Date()): string {
  const seconds = Math.round((date.getTime() - now.getTime()) / 1000)
  for (const [unit, size] of UNITS) {
    if (Math.abs(seconds) >= size || unit === 'second') {
      return rtf.format(Math.round(seconds / size), unit)
    }
  }
  return ''
}

// RelativeTime shows "3 minutes ago". The tooltip has the exact local time
// and the time zone.
export function RelativeTime({ at, now }: { at: string | null | undefined; now?: Date }) {
  const date = at ? new Date(at) : null
  if (!date || Number.isNaN(date.getTime())) {
    return <span className="text-muted-foreground">never</span>
  }
  return (
    <TooltipProvider>
      <Tooltip>
        <TooltipTrigger asChild>
          <time dateTime={date.toISOString()} tabIndex={0} className="num whitespace-nowrap">
            {formatRelative(date, now)}
          </time>
        </TooltipTrigger>
        <TooltipContent>{exact.format(date)}</TooltipContent>
      </Tooltip>
    </TooltipProvider>
  )
}
