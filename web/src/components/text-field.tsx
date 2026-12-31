import type { ReactNode } from 'react'
import { Field } from '@/components/cluster-fields'
import { Input } from '@/components/ui/input'

// BOTH is the hint of a ref field when the user also pasted the same thing.
export const BOTH = 'Use the pasted text or the ref, not both.'

export function TextField({
  label,
  hint,
  value,
  onChange,
  type,
  mono,
  placeholder,
}: {
  label: string
  hint?: ReactNode
  value: string
  onChange: (v: string) => void
  type?: 'password' | 'url'
  mono?: boolean
  placeholder?: string
}) {
  return (
    <Field label={label} hint={hint}>
      {(id) => (
        <Input
          id={id}
          type={type}
          value={value}
          placeholder={placeholder}
          onChange={(e) => onChange(e.target.value)}
          autoComplete="off"
          className={mono ? 'font-mono' : undefined}
        />
      )}
    </Field>
  )
}
