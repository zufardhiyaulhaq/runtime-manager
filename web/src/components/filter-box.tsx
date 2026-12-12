import { useId } from 'react'
import { Input } from '@/components/ui/input'

// FilterBox filters rows that are already loaded. It says so.
export function FilterBox({
  value,
  onChange,
  label = 'Filter',
}: {
  value: string
  onChange: (v: string) => void
  label?: string
}) {
  const id = useId()
  return (
    <div className="flex flex-col gap-1">
      <label htmlFor={id} className="sr-only">
        {label}
      </label>
      <Input
        id={id}
        type="search"
        placeholder={label + '…'}
        value={value}
        onChange={(e) => onChange(e.target.value)}
        className="max-w-xs"
      />
      <p className="text-muted-foreground text-xs">Filters the rows loaded so far.</p>
    </div>
  )
}

// matches is true when any value contains the text, ignoring case.
export function matches(text: string, ...values: (string | undefined)[]): boolean {
  const t = text.trim().toLowerCase()
  return t === '' || values.some((v) => v?.toLowerCase().includes(t))
}
