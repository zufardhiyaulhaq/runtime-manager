import { useId, type ReactNode } from 'react'
import { cn } from '@/lib/utils'

// PemField is a text box for a certificate or a key. A key box keeps its text
// in the state of the parent only.
export function PemField({
  label,
  hint,
  value,
  onChange,
}: {
  label: string
  hint?: ReactNode
  value: string
  onChange: (v: string) => void
}) {
  const id = useId()
  return (
    <div className="flex flex-col gap-1.5">
      <label htmlFor={id} className="text-sm font-medium">
        {label}
      </label>
      <textarea
        id={id}
        value={value}
        onChange={(e) => onChange(e.target.value)}
        rows={3}
        autoComplete="off"
        spellCheck={false}
        aria-describedby={hint ? `${id}-hint` : undefined}
        className={cn(
          'border-input w-full rounded-md border bg-transparent px-3 py-2 font-mono text-xs shadow-xs',
          'focus-visible:ring-ring/50 focus-visible:border-ring focus-visible:ring-[3px] focus-visible:outline-none',
        )}
      />
      {hint && (
        <p id={`${id}-hint`} className="text-muted-foreground text-xs">
          {hint}
        </p>
      )}
    </div>
  )
}
