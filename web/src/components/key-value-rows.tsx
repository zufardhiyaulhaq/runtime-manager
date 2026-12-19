import { Plus, X } from 'lucide-react'
import type { ReactNode } from 'react'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'

export type KeyValue = { key: string; value: string }

// toRows turns a map into rows, sorted by key.
export const toRows = (m?: Record<string, string>): KeyValue[] =>
  Object.entries(m ?? {})
    .sort(([a], [b]) => a.localeCompare(b))
    .map(([key, value]) => ({ key, value }))

// toMap turns rows into a map. A row with an empty key is left out. Keys and
// values are trimmed.
export const toMap = (rows: KeyValue[]): Record<string, string> =>
  Object.fromEntries(
    rows.filter((r) => r.key.trim() !== '').map((r) => [r.key.trim(), r.value.trim()]),
  )

// KeyValueRows are rows of a key and a value input, for labels or
// annotations. addLabel names the add button ("Add label"); its noun also
// names each input ("Label key 1").
export function KeyValueRows({
  label,
  rows,
  onChange,
  addLabel,
  hint,
}: {
  label: string
  rows: KeyValue[]
  onChange: (rows: KeyValue[]) => void
  addLabel: string
  hint?: ReactNode
}) {
  const noun = addLabel.replace(/^Add /, '')
  const item = noun.charAt(0).toUpperCase() + noun.slice(1)
  const set = (i: number, patch: Partial<KeyValue>) =>
    onChange(rows.map((r, n) => (n === i ? { ...r, ...patch } : r)))
  return (
    <fieldset className="flex flex-col gap-2">
      <legend className="text-sm font-medium">{label}</legend>
      {rows.map((r, i) => (
        <div key={i} className="flex items-center gap-2">
          <Input
            aria-label={`${item} key ${i + 1}`}
            placeholder="key"
            value={r.key}
            onChange={(e) => set(i, { key: e.target.value })}
            className="font-mono"
          />
          <Input
            aria-label={`${item} value ${i + 1}`}
            placeholder="value"
            value={r.value}
            onChange={(e) => set(i, { value: e.target.value })}
            className="font-mono"
          />
          <Button
            type="button"
            variant="ghost"
            size="icon"
            aria-label={`Remove ${noun} ${i + 1}`}
            onClick={() => onChange(rows.filter((_, n) => n !== i))}
          >
            <X aria-hidden="true" />
          </Button>
        </div>
      ))}
      <Button
        type="button"
        variant="outline"
        size="sm"
        className="self-start"
        onClick={() => onChange([...rows, { key: '', value: '' }])}
      >
        <Plus aria-hidden="true" /> {addLabel}
      </Button>
      {hint && <p className="text-muted-foreground text-xs">{hint}</p>}
    </fieldset>
  )
}
