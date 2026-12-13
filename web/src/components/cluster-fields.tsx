import { Plus, X } from 'lucide-react'
import { useId, type ReactNode } from 'react'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'

type Label = { key: string; value: string }
export type ClusterMeta = { env: string; provider: string; labels: Label[] }

export const EMPTY_META: ClusterMeta = { env: '', provider: '', labels: [] }

// text returns a trimmed value, or undefined when it is empty.
export const text = (v: string) => (v.trim() === '' ? undefined : v.trim())

// metaRequest is the part of a request that the fields fill. A field that is
// empty is left out.
export function metaRequest(m: ClusterMeta) {
  const labels = Object.fromEntries(
    m.labels.filter((l) => l.key.trim() !== '').map((l) => [l.key.trim(), l.value.trim()]),
  )
  return {
    ...(text(m.env) ? { env: text(m.env) } : {}),
    ...(text(m.provider) ? { provider: text(m.provider) } : {}),
    ...(Object.keys(labels).length > 0 ? { labels } : {}),
  }
}

export function Field({
  label,
  hint,
  children,
}: {
  label: string
  hint?: ReactNode
  children: (id: string) => ReactNode
}) {
  const id = useId()
  return (
    <div className="flex flex-col gap-1.5">
      <label htmlFor={id} className="text-sm font-medium">
        {label}
      </label>
      {children(id)}
      {hint && <p className="text-muted-foreground text-xs">{hint}</p>}
    </div>
  )
}

// ClusterFields are the env, provider and labels inputs of the onboard and
// the adopt form.
export function ClusterFields({
  value,
  onChange,
}: {
  value: ClusterMeta
  onChange: (v: ClusterMeta) => void
}) {
  const { labels } = value
  const setLabels = (next: Label[]) => onChange({ ...value, labels: next })
  const setLabel = (i: number, patch: Partial<Label>) =>
    setLabels(labels.map((l, n) => (n === i ? { ...l, ...patch } : l)))
  return (
    <>
      <div className="grid gap-4 sm:grid-cols-2">
        <Field label="Environment">
          {(id) => (
            <Input
              id={id}
              value={value.env}
              onChange={(e) => onChange({ ...value, env: e.target.value })}
            />
          )}
        </Field>
        <Field label="Provider">
          {(id) => (
            <Input
              id={id}
              value={value.provider}
              onChange={(e) => onChange({ ...value, provider: e.target.value })}
            />
          )}
        </Field>
      </div>
      <fieldset className="flex flex-col gap-2">
        <legend className="text-sm font-medium">Labels</legend>
        {labels.map((l, i) => (
          <div key={i} className="flex items-center gap-2">
            <Input
              aria-label={`Label key ${i + 1}`}
              placeholder="key"
              value={l.key}
              onChange={(e) => setLabel(i, { key: e.target.value })}
              className="font-mono"
            />
            <Input
              aria-label={`Label value ${i + 1}`}
              placeholder="value"
              value={l.value}
              onChange={(e) => setLabel(i, { value: e.target.value })}
              className="font-mono"
            />
            <Button
              type="button"
              variant="ghost"
              size="icon"
              aria-label={`Remove label ${i + 1}`}
              onClick={() => setLabels(labels.filter((_, n) => n !== i))}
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
          onClick={() => setLabels([...labels, { key: '', value: '' }])}
        >
          <Plus aria-hidden="true" /> Add label
        </Button>
      </fieldset>
    </>
  )
}
