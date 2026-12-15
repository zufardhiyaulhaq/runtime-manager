import { Validator, type OutputUnit, type Schema, type SchemaDraft } from '@cfworker/json-schema'
import {
  toErrorSchema,
  type ErrorSchema,
  type RJSFSchema,
  type RJSFValidationError,
  type ValidationData,
  type ValidatorType,
} from '@rjsf/utils'
import { isMap, type Values } from './values-diff'

// This module checks values against an addon version's JSON Schema.
//
// It does not use AJV. AJV builds its checks with new Function, and our CSP
// (script-src 'self', no 'unsafe-eval') blocks that in the browser. The
// checker used here reads the schema directly and never runs eval.

function draftOf(schema: object): SchemaDraft {
  const s = (schema as { $schema?: unknown }).$schema
  const url = typeof s === 'string' ? s : ''
  if (url.includes('draft-04')) return '4'
  if (url.includes('draft-06') || url.includes('draft-07')) return '7'
  if (url.includes('2020-12')) return '2020-12'
  return '2019-09'
}

const rootCache = new WeakMap<object, Validator>()
const partCache = new WeakMap<object, WeakMap<object, Validator>>()

function rootValidator(schema: object): Validator {
  let v = rootCache.get(schema)
  if (!v) {
    v = new Validator(schema as Schema, draftOf(schema), false)
    rootCache.set(schema, v)
  }
  return v
}

// These keywords only say that a part below them failed. The part below
// gives the real reason, so we drop them.
const WRAPPERS = new Set([
  'properties',
  'patternProperties',
  'additionalProperties',
  'unevaluatedProperties',
  'items',
  'prefixItems',
  'additionalItems',
  'unevaluatedItems',
  'allOf',
  '$ref',
  '$dynamicRef',
  '$recursiveRef',
  'if',
  'then',
  'else',
  'dependentSchemas',
  'propertyNames',
])

// One failed choice of anyOf or oneOf is not a problem by itself. The
// anyOf or oneOf line already says that no choice matched.
const IN_CHOICE = /\/(anyOf|oneOf)\/\d+(\/|$)/

function pathOf(location: string): string[] {
  const p = location.replace(/^#/, '')
  if (p === '') return []
  return p
    .split('/')
    .slice(1)
    .map((s) => {
      let d = s
      try {
        d = decodeURIComponent(s)
      } catch {
        // Keep it as it is.
      }
      return d.replace(/~1/g, '/').replace(/~0/g, '~')
    })
}

type Issue = { path: string[]; keyword: string; message: string; schemaPath: string }

function issues(units: OutputUnit[]): Issue[] {
  const seen = new Set<string>()
  const out: Issue[] = []
  for (const u of units) {
    if (WRAPPERS.has(u.keyword)) continue
    if (IN_CHOICE.test(u.keywordLocation)) continue
    const message = u.keyword === 'false' ? 'This key is not allowed.' : u.error
    const key = `${u.instanceLocation} ${message}`
    if (seen.has(key)) continue
    seen.add(key)
    out.push({
      path: pathOf(u.instanceLocation),
      keyword: u.keyword,
      message,
      schemaPath: u.keywordLocation,
    })
  }
  return out
}

function check(schema: object, data: unknown): Issue[] {
  return issues(rootValidator(schema).validate(data).errors)
}

// schemaHints checks values against the schema and returns one line per
// problem, such as "image.tag: Instance type ... is invalid.". It returns no
// hints when the schema itself cannot be used; schemaProblem says why.
export function schemaHints(schema: object, values: Values): string[] {
  try {
    return check(schema, values).map(
      (i) => `${i.path.length > 0 ? i.path.join('.') : '(root)'}: ${i.message}`,
    )
  } catch {
    return []
  }
}

const MISSING = /required property "(.*)"/

// schemaErrors gives the problems of values for the form, each on its own field.
// The checker reports a missing value on its parent, and here it is on the field
// that the user must fill. Like schemaHints, it is empty when the schema cannot
// be used.
export function schemaErrors(schema: object, values: Values): ErrorSchema<Values> {
  try {
    return toErrorSchema<Values>(
      check(schema, values).map((i) => {
        const missing = i.keyword === 'required' ? MISSING.exec(i.message)?.[1] : undefined
        if (missing === undefined) return toRjsf(i)
        return toRjsf({ ...i, path: [...i.path, missing], message: 'This value is missing.' })
      }),
    )
  } catch {
    return {}
  }
}

// hasMissing is true when a required value is not there.
export function hasMissing(schema: object, values: Values): boolean {
  try {
    return check(schema, values).some((i) => i.keyword === 'required')
  } catch {
    return false
  }
}

// isMasked is true when the form shows the value at path, or a part of it, as a
// password. Where the schema leaves a choice, one masked choice is enough.
export function isMasked(schema: unknown, path: string[]): boolean {
  const visit = (node: unknown, rest: string[], seen: Set<unknown>): boolean => {
    if (!isMap(node) || seen.has(node)) return false
    if (node.format === 'password') return true
    const next = new Set(seen).add(node)
    const here = ['allOf', 'anyOf', 'oneOf'].flatMap((k) => (Array.isArray(node[k]) ? node[k] : []))
    here.push(node.if, node.then, node.else)
    // dependencies (older drafts) can also hold a list of keys, which has no schema.
    for (const k of ['dependencies', 'dependentSchemas']) {
      if (isMap(node[k])) here.push(...Object.values(node[k]))
    }
    if (typeof node.$ref === 'string' && node.$ref.startsWith('#')) {
      here.push(nodeAt(schema, node.$ref))
    }
    if (here.some((n) => visit(n, rest, next))) return true
    const named = isMap(node.properties) ? node.properties : {}
    const others = [
      ...Object.values(isMap(node.patternProperties) ? node.patternProperties : {}),
      node.additionalProperties,
    ]
    const [key, ...deeper] = rest
    if (key !== undefined) {
      const own = Object.hasOwn(named, key) ? [named[key]] : []
      return [...own, ...others].some((n) => visit(n, deeper, new Set()))
    }
    const items = [node.items, node.prefixItems, node.additionalItems].flat()
    return [...Object.values(named), ...others, ...items].some((n) => visit(n, [], next))
  }
  return visit(schema, path, new Set())
}

function nodeAt(root: unknown, ref: string): unknown {
  let node: unknown = root
  for (const part of pathOf(ref)) {
    if (Array.isArray(node)) node = node[Number(part)]
    else if (isMap(node)) node = node[part]
    else return undefined
  }
  return node
}

function resolves(root: unknown, ref: string): boolean {
  return nodeAt(root, ref) !== undefined
}

function localRefs(node: unknown, out: string[] = []): string[] {
  if (Array.isArray(node)) {
    for (const v of node) localRefs(v, out)
  } else if (isMap(node)) {
    for (const [k, v] of Object.entries(node)) {
      if ((k === '$ref' || k === '$dynamicRef') && typeof v === 'string' && v.startsWith('#')) {
        out.push(v)
      } else {
        localRefs(v, out)
      }
    }
  }
  return out
}

// schemaProblem returns why the schema cannot be used, or '' when it can.
export function schemaProblem(schema: unknown): string {
  if (!isMap(schema)) return 'The schema is not an object.'
  if (schema.type !== undefined && schema.type !== 'object') {
    return 'The schema does not describe a map of values.'
  }
  for (const ref of localRefs(schema)) {
    if (!resolves(schema, ref)) return `The schema points to ${ref}, which does not exist.`
  }
  try {
    rootValidator(schema).validate({})
  } catch (err) {
    return err instanceof Error ? err.message : 'The schema cannot be read.'
  }
  return ''
}

// withRootDefs lets a part of the schema use the definitions of the root,
// so a "#/definitions/x" ref in the part still resolves.
function withRootDefs(schema: Values, root: Values): Values {
  const out: Values = { ...schema }
  for (const key of ['definitions', '$defs']) {
    const r = root[key]
    if (isMap(r)) out[key] = { ...r, ...(isMap(schema[key]) ? schema[key] : {}) }
  }
  return out
}

function partValidator(schema: Values, root: Values): Validator {
  let byRoot = partCache.get(root)
  if (!byRoot) {
    byRoot = new WeakMap()
    partCache.set(root, byRoot)
  }
  let v = byRoot.get(schema)
  if (!v) {
    v = new Validator(withRootDefs(schema, root) as Schema, draftOf(root), true)
    byRoot.set(schema, v)
  }
  return v
}

function toRjsf(i: Issue): RJSFValidationError {
  const property = i.path.length > 0 ? '.' + i.path.join('.') : ''
  return {
    name: i.keyword,
    property,
    message: i.message,
    stack: `${property} ${i.message}`.trim(),
    schemaPath: i.schemaPath,
  }
}

// validator is what rjsf uses to check values and to pick anyOf/oneOf
// choices. A custom validate function is not supported: we do not use one.
export const validator: ValidatorType<Values, RJSFSchema> = {
  validateFormData(formData, schema, _customValidate, transformErrors, uiSchema) {
    let errors: RJSFValidationError[]
    try {
      errors = check(schema, formData).map(toRjsf)
    } catch (err) {
      const message = err instanceof Error ? err.message : 'The schema cannot be read.'
      errors = [{ property: '', message, stack: message }]
    }
    if (transformErrors) errors = transformErrors(errors, uiSchema)
    return { errors, errorSchema: toErrorSchema<Values>(errors) } as ValidationData<Values>
  },

  isValid(schema, formData, rootSchema) {
    if (typeof schema === 'boolean') return schema
    try {
      return partValidator(schema as Values, rootSchema as Values).validate(formData).valid
    } catch {
      return false
    }
  },

  rawValidation(schema, formData) {
    try {
      return { errors: check(schema, formData) as never[] }
    } catch (err) {
      return { validationError: err instanceof Error ? err : new Error(String(err)) }
    }
  },
}
