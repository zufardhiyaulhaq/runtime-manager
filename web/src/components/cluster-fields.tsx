import { useId, type ReactNode } from 'react'
import { KeyValueRows, toMap, type KeyValue } from '@/components/key-value-rows'
import { Input } from '@/components/ui/input'

export type ClusterMeta = { env: string; provider: string; labels: KeyValue[] }

export const EMPTY_META: ClusterMeta = { env: '', provider: '', labels: [] }

// text returns a trimmed value, or undefined when it is empty.
export const text = (v: string) => (v.trim() === '' ? undefined : v.trim())

// metaRequest is the part of a request that the fields fill. A field that is
// empty is left out.
export function metaRequest(m: ClusterMeta) {
  const labels = toMap(m.labels)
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
      <KeyValueRows
        label="Labels"
        rows={value.labels}
        onChange={(labels) => onChange({ ...value, labels })}
        addLabel="Add label"
      />
    </>
  )
}
