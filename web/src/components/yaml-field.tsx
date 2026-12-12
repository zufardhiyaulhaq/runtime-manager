import type { ReactNode } from 'react'
import { schemaProblem } from '@/lib/schema-validator'
import type { Values } from '@/lib/values-diff'
import { parseYamlMap, YamlBox } from './values-form'

// checkYaml says if the text can be sent. The YAML must parse to a map. With
// schema: true the map must also be a JSON Schema we can use. The check never
// runs eval (see schema-validator.ts).
export function checkYaml(
  text: string,
  opts: { schema?: boolean } = {},
): { value: Values | null; error: string } {
  const parsed = parseYamlMap(text)
  if (parsed.value === null) return parsed
  if (opts.schema && text.trim() !== '') {
    const problem = schemaProblem(parsed.value)
    if (problem) return { value: null, error: problem }
  }
  return parsed
}

// YamlField is a YAML text box that shows its own error while the user types.
// The parent calls checkYaml for the value to send, and blocks Save on error.
export function YamlField({
  label,
  hint,
  value,
  onChange,
  schema,
  disabled,
}: {
  label: string
  hint?: ReactNode
  value: string
  onChange: (text: string) => void
  schema?: boolean
  disabled?: boolean
}) {
  const { error } = checkYaml(value, { schema })
  return (
    <YamlBox
      label={label}
      hint={hint}
      value={value}
      error={error}
      onChange={onChange}
      disabled={disabled}
    />
  )
}
