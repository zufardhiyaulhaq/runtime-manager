import { cn } from '@/lib/utils'

type Tone = 'blue' | 'green' | 'amber' | 'red' | 'grey'

// One badge for every state, health and version status. Colour is never the
// only signal: the text is always shown.
const TONES: Record<string, Tone> = {
  running: 'blue',
  onboarding: 'blue',
  succeeded: 'green',
  ready: 'green',
  // The state of a connection, as ArgoCD names it.
  successful: 'green',
  healthy: 'green',
  waiting_approval: 'amber',
  degraded: 'amber',
  deprecated: 'amber',
  failed: 'red',
  blocked: 'red',
  cancelled: 'grey',
  superseded: 'grey',
  offboarded: 'grey',
  missing: 'grey',
}

const CLASSES: Record<Tone, string> = {
  blue: 'bg-blue-50 text-blue-700 ring-blue-600/20 dark:bg-blue-500/10 dark:text-blue-300 dark:ring-blue-400/30',
  green:
    'bg-green-50 text-green-700 ring-green-600/20 dark:bg-green-500/10 dark:text-green-300 dark:ring-green-400/30',
  amber:
    'bg-amber-50 text-amber-800 ring-amber-600/25 dark:bg-amber-500/10 dark:text-amber-300 dark:ring-amber-400/30',
  red: 'bg-red-50 text-red-700 ring-red-600/20 dark:bg-red-500/10 dark:text-red-300 dark:ring-red-400/30',
  grey: 'bg-neutral-100 text-neutral-700 ring-neutral-500/20 dark:bg-neutral-500/15 dark:text-neutral-300 dark:ring-neutral-400/30',
}

export function toneOf(value: string): Tone {
  return TONES[value.toLowerCase()] ?? 'grey'
}

// label turns WAITING_APPROVAL into "Waiting approval".
export function labelOf(value: string): string {
  const text = value.replace(/_/g, ' ').trim()
  if (text === '') return 'Unknown'
  return text.charAt(0).toUpperCase() + text.slice(1).toLowerCase()
}

// healthOf is the health to show for an instance. The state UNKNOWN keeps the
// last health that ArgoCD gave, and that says nothing about now.
export function healthOf(i: { state?: string; health?: string }): string {
  return i.state === 'UNKNOWN' ? 'Unknown' : (i.health ?? '')
}

export function StatusBadge({
  value,
  kind,
  label,
  className,
}: {
  value: string
  // label replaces the text made from value.
  label?: string
  kind?: 'operation' | 'cluster' | 'health' | 'version'
  className?: string
}) {
  const tone = toneOf(value)
  return (
    <span
      data-tone={tone}
      data-kind={kind}
      className={cn(
        'inline-flex items-center gap-1.5 rounded-full px-2 py-0.5 text-xs font-medium ring-1 ring-inset',
        CLASSES[tone],
        className,
      )}
    >
      <span aria-hidden="true" className="size-1.5 rounded-full bg-current" />
      {label ?? labelOf(value)}
    </span>
  )
}
