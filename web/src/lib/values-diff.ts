// Values are the Helm values of an instance: a map of maps, lists and scalars.
export type Values = Record<string, unknown>

export function isMap(v: unknown): v is Values {
  return typeof v === 'object' && v !== null && !Array.isArray(v)
}

// same compares 2 values deeply. Lists compare item by item, in order.
export function same(a: unknown, b: unknown): boolean {
  if (a === b) return true
  if (Array.isArray(a) && Array.isArray(b)) {
    return a.length === b.length && a.every((v, i) => same(v, b[i]))
  }
  if (isMap(a) && isMap(b)) {
    const ka = present(a)
    const kb = present(b)
    return ka.length === kb.length && ka.every((k) => k in b && same(a[k], b[k]))
  }
  return false
}

// present lists the keys that hold a value. A key set to undefined is absent.
function present(v: Values): string[] {
  return Object.keys(v).filter((k) => v[k] !== undefined)
}

const has = (v: Values, k: string) => Object.hasOwn(v, k) && v[k] !== undefined

// diffValues returns the values to send for an instance (D10).
//
//   - Maps compare deeply. A list is one value: when it changed, it goes whole.
//   - A key of base that the user removed is sent as null.
//   - Every key of existing (the instance's own values) is sent with its
//     edited value, even when it equals base. This keeps a pinned value when
//     a new version changes its default.
//   - A key the user removed from existing is not sent, unless base has it:
//     then it is sent as null.
//
// It does not change its inputs.
export function diffValues(base: Values, edited: Values, existing: Values = {}): Values {
  const out: Values = {}
  const keys = new Set([...Object.keys(base), ...Object.keys(edited), ...Object.keys(existing)])
  for (const k of keys) {
    const inBase = has(base, k)
    const inEdited = has(edited, k)
    const inExisting = Object.hasOwn(existing, k) && existing[k] !== undefined
    if (!inEdited) {
      if (inBase) out[k] = null
      continue
    }
    const b = base[k]
    const e = edited[k]
    if (inExisting) {
      const x = existing[k]
      out[k] = isMap(e) && isMap(x) ? diffValues(isMap(b) ? b : {}, e, x) : e
      continue
    }
    if (!inBase) {
      out[k] = e
      continue
    }
    if (isMap(b) && isMap(e)) {
      const sub = diffValues(b, e)
      if (Object.keys(sub).length > 0) out[k] = sub
      continue
    }
    if (!same(b, e)) out[k] = e
  }
  return out
}

// applyValues lays patch over base, the way the server merges layers:
// maps merge deeply, lists and scalars replace, null deletes the key.
// It returns new objects and does not change its inputs.
export function applyValues(base: Values, patch: Values): Values {
  const out: Values = structuredClone(base)
  for (const [k, v] of Object.entries(patch)) {
    if (v === undefined) continue
    if (v === null) {
      delete out[k]
    } else if (isMap(v) && isMap(out[k])) {
      out[k] = applyValues(out[k], v)
    } else {
      out[k] = structuredClone(v)
    }
  }
  return out
}

// mergeValues lays b over a and keeps null, so a null still reaches the
// server. Used to put the free-form values on top of the form diff.
export function mergeValues(a: Values, b: Values): Values {
  const out: Values = structuredClone(a)
  for (const [k, v] of Object.entries(b)) {
    if (v === undefined) continue
    out[k] = isMap(v) && isMap(out[k]) ? mergeValues(out[k], v) : structuredClone(v)
  }
  return out
}
