import { withTheme } from '@rjsf/core'
import { Theme } from '@rjsf/shadcn'
import {
  ariaDescribedByIds,
  createSchemaUtils,
  enumOptionsIndexForValue,
  enumOptionsValueForIndex,
  type ErrorSchema,
  type Experimental_DefaultFormStateBehavior,
  type RJSFSchema,
  type WidgetProps,
} from '@rjsf/utils'
import { Component, useId, type ReactNode } from 'react'
import { parse, stringify } from 'yaml'
import { NativeSelect } from '@/components/native-select'
import { schemaProblem, validator } from '@/lib/schema-validator'
import { cn } from '@/lib/utils'
import { isMap, type Values } from '@/lib/values-diff'

// The form theme is @rjsf/shadcn. We swap one widget: its select is a
// custom combobox whose button is not tied to the field label, so we use a
// native select, which is.
function SelectWidget(props: WidgetProps<Values, RJSFSchema>) {
  const {
    id,
    options,
    value,
    required,
    disabled,
    readonly,
    multiple,
    autofocus,
    placeholder,
    rawErrors = [],
    onChange,
    onBlur,
    onFocus,
  } = props
  if (multiple) {
    const Fancy = Theme.widgets?.SelectWidget
    return Fancy ? <Fancy {...props} /> : null
  }
  const { enumOptions = [], enumDisabled, emptyValue } = options
  const index = enumOptionsIndexForValue<RJSFSchema>(value, enumOptions, false)
  const pick = (v: string) => enumOptionsValueForIndex<RJSFSchema>(v, enumOptions, emptyValue)
  return (
    <NativeSelect
      id={id}
      name={id}
      value={typeof index === 'string' ? index : ''}
      required={required}
      disabled={disabled || readonly}
      autoFocus={autofocus}
      aria-invalid={rawErrors.length > 0 || undefined}
      aria-describedby={ariaDescribedByIds(id)}
      onChange={(e) => onChange(pick(e.target.value))}
      onBlur={(e) => onBlur(id, pick(e.target.value))}
      onFocus={(e) => onFocus(id, pick(e.target.value))}
    >
      <option value="">{placeholder || 'Not set'}</option>
      {enumOptions.map((o, i) => (
        <option
          key={i}
          value={String(i)}
          disabled={Array.isArray(enumDisabled) && enumDisabled.includes(o.value)}
        >
          {o.label}
        </option>
      ))}
    </NativeSelect>
  )
}

const ThemedForm = withTheme<Values, RJSFSchema>({
  ...Theme,
  widgets: { ...Theme.widgets, SelectWidget },
})

// The form shows the values as they are. It must not add schema defaults:
// they would look like edits and be sent.
const NO_DEFAULTS: Experimental_DefaultFormStateBehavior = {
  emptyObjectFields: 'skipDefaults',
  arrayMinItems: { populate: 'never' },
  allOf: 'skipDefaults',
}

const UI_SCHEMA = { 'ui:submitButtonOptions': { norender: true } }

// formProblem says why the schema cannot be a form, or '' when it can.
export function formProblem(schema: unknown): string {
  const problem = schemaProblem(schema)
  if (problem) return problem
  try {
    createSchemaUtils(validator, schema as RJSFSchema, NO_DEFAULTS).getDefaultFormState(
      schema as RJSFSchema,
      {},
    )
  } catch (err) {
    return err instanceof Error ? err.message : 'The schema cannot be read.'
  }
  return ''
}

// hasSchema is false when a version has no usable values schema.
export function hasSchema(schema: unknown): boolean {
  return isMap(schema) && Object.keys(schema).length > 0
}

class FormBoundary extends Component<
  { children: ReactNode; onError: (err: Error) => void },
  { failed: boolean }
> {
  state = { failed: false }

  static getDerivedStateFromError() {
    return { failed: true }
  }

  componentDidCatch(err: Error) {
    this.props.onError(err)
  }

  render() {
    return this.state.failed ? null : this.props.children
  }
}

// ValuesForm draws a form from the JSON Schema. When the form throws while it
// renders, onBroken is called and the parent shows the YAML box instead. errors
// are shown at their fields.
export function ValuesForm({
  schema,
  value,
  errors,
  onChange,
  onBroken,
  disabled,
}: {
  schema: object
  value: Values
  errors?: ErrorSchema<Values>
  onChange: (v: Values) => void
  onBroken: () => void
  disabled?: boolean
}) {
  return (
    <FormBoundary onError={onBroken}>
      <ThemedForm
        tagName="div"
        schema={schema as RJSFSchema}
        uiSchema={UI_SCHEMA}
        validator={validator}
        formData={value}
        extraErrors={errors}
        onChange={(e) => onChange(isMap(e.formData) ? e.formData : {})}
        disabled={disabled}
        showErrorList={false}
        noHtml5Validate
        experimental_defaultFormStateBehavior={NO_DEFAULTS}
      />
    </FormBoundary>
  )
}

export function toYaml(v: unknown): string {
  if (isMap(v) && Object.keys(v).length === 0) return ''
  return stringify(v)
}

// parseYamlMap reads YAML that must be a map. Empty text is an empty map.
export function parseYamlMap(text: string): { value: Values | null; error: string } {
  if (text.trim() === '') return { value: {}, error: '' }
  try {
    const v: unknown = parse(text)
    if (v === null || v === undefined) return { value: {}, error: '' }
    if (!isMap(v)) return { value: null, error: 'The YAML must be a map of keys and values.' }
    return { value: v, error: '' }
  } catch (err) {
    const msg = err instanceof Error ? err.message : String(err)
    return { value: null, error: msg.split('\n')[0] ?? msg }
  }
}

// YamlBox is a monospace text box for YAML with its parse error below it.
export function YamlBox({
  label,
  hint,
  value,
  error,
  onChange,
  disabled,
}: {
  label: string
  hint?: ReactNode
  value: string
  error: string
  onChange: (text: string) => void
  disabled?: boolean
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
        disabled={disabled}
        spellCheck={false}
        rows={8}
        aria-invalid={error !== '' || undefined}
        aria-describedby={error ? `${id}-error` : undefined}
        className={cn(
          'border-input min-h-24 w-full rounded-md border bg-transparent px-3 py-2 font-mono text-sm shadow-xs',
          'focus-visible:ring-ring/50 focus-visible:border-ring focus-visible:ring-[3px] focus-visible:outline-none',
          'aria-invalid:border-destructive disabled:cursor-not-allowed disabled:opacity-50',
        )}
      />
      {hint && <p className="text-muted-foreground text-xs">{hint}</p>}
      {error && (
        <p id={`${id}-error`} role="alert" className="text-destructive text-sm">
          YAML error: {error}
        </p>
      )}
    </div>
  )
}
