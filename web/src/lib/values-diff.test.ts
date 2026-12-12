import { describe, expect, it } from 'vitest'
import { applyValues, diffValues, mergeValues } from './values-diff'

describe('diffValues', () => {
  it('sends only changed keys', () => {
    expect(diffValues({ a: 1, b: 'x', c: true }, { a: 1, b: 'y', c: true })).toEqual({ b: 'y' })
  })

  it('sends nothing when nothing changed', () => {
    const base = { a: 1, image: { tag: 'v1' }, hosts: ['a.example.com'] }
    expect(diffValues(base, structuredClone(base))).toEqual({})
  })

  it('sends a new key', () => {
    expect(diffValues({ a: 1 }, { a: 1, extra: { on: true } })).toEqual({ extra: { on: true } })
  })

  it('compares nested maps deeply and sends only the changed leaf', () => {
    const base = { image: { tag: 'v1', pull: 'Always', more: { a: 1, b: 2 } } }
    const edited = { image: { tag: 'v2', pull: 'Always', more: { a: 1, b: 3 } } }
    expect(diffValues(base, edited)).toEqual({ image: { tag: 'v2', more: { b: 3 } } })
  })

  it('does not send an empty map for an unchanged nested map', () => {
    expect(diffValues({ image: { tag: 'v1' }, a: 1 }, { image: { tag: 'v1' }, a: 2 })).toEqual({
      a: 2,
    })
  })

  it('sends a changed list whole', () => {
    const base = { hosts: ['a.example.com', 'b.example.com'] }
    expect(diffValues(base, { hosts: ['a.example.com', 'c.example.com'] })).toEqual({
      hosts: ['a.example.com', 'c.example.com'],
    })
  })

  it('sends a list of maps whole when one item changed', () => {
    const base = { rules: [{ host: 'a.example.com', port: 80 }] }
    const edited = { rules: [{ host: 'a.example.com', port: 81 }] }
    expect(diffValues(base, edited)).toEqual({ rules: [{ host: 'a.example.com', port: 81 }] })
  })

  it('does not send an unchanged list', () => {
    expect(diffValues({ hosts: ['a'] }, { hosts: ['a'] })).toEqual({})
  })

  it('sends null for a key the user removed from the base', () => {
    expect(diffValues({ a: 1, b: 2 }, { a: 1 })).toEqual({ b: null })
  })

  it('sends null for a nested key the user removed from the base', () => {
    const base = { image: { tag: 'v1', pull: 'Always' } }
    expect(diffValues(base, { image: { tag: 'v1' } })).toEqual({ image: { pull: null } })
  })

  it('sends a value whose type changed', () => {
    expect(diffValues({ a: { b: 1 } }, { a: 'flat' })).toEqual({ a: 'flat' })
    expect(diffValues({ a: 'flat' }, { a: { b: 1 } })).toEqual({ a: { b: 1 } })
  })

  it('sends an explicit null the user set', () => {
    expect(diffValues({ a: 1 }, { a: null })).toEqual({ a: null })
  })

  it('treats an undefined value as a removed key', () => {
    expect(diffValues({ a: 1, b: 2 }, { a: 1, b: undefined })).toEqual({ b: null })
  })

  it('keeps keys that exist in the instance values', () => {
    // The user pinned replicas to 1 when the default was 1. The new version
    // has a default of 2. The pin must still be sent, so it survives.
    const oldBase = { replicas: 1, image: { tag: 'v1' } }
    const existing = { replicas: 1 }
    expect(diffValues(oldBase, { replicas: 1, image: { tag: 'v1' } }, existing)).toEqual({
      replicas: 1,
    })

    const newBase = { replicas: 2, image: { tag: 'v2' } }
    const shown = applyValues(newBase, existing)
    expect(shown).toEqual({ replicas: 1, image: { tag: 'v2' } })
    expect(diffValues(newBase, shown, existing)).toEqual({ replicas: 1 })
  })

  it('keeps nested keys that exist in the instance values', () => {
    const base = { image: { tag: 'v1', pull: 'Always' } }
    const existing = { image: { tag: 'v1' } }
    expect(diffValues(base, { image: { tag: 'v1', pull: 'Always' } }, existing)).toEqual({
      image: { tag: 'v1' },
    })
    expect(diffValues(base, { image: { tag: 'v1', pull: 'Never' } }, existing)).toEqual({
      image: { tag: 'v1', pull: 'Never' },
    })
  })

  it('sends a pinned value with its edited value', () => {
    expect(diffValues({ replicas: 1 }, { replicas: 3 }, { replicas: 2 })).toEqual({ replicas: 3 })
  })

  it('keeps an existing key that is not in the base', () => {
    expect(diffValues({}, { extra: 'x' }, { extra: 'x' })).toEqual({ extra: 'x' })
  })

  it('does not send a key the user removed from the existing values', () => {
    expect(diffValues({ a: 1 }, { a: 1 }, { extra: 'x' })).toEqual({})
    expect(diffValues({}, { other: { b: 1 } }, { other: { b: 1, gone: 2 } })).toEqual({
      other: { b: 1 },
    })
  })

  it('sends null for a removed existing key that is also in the base', () => {
    expect(diffValues({ a: 1, b: 2 }, { a: 1 }, { b: 5 })).toEqual({ b: null })
  })

  it('keeps an existing null that removes a base key', () => {
    const base = { a: 1, b: 2 }
    const existing = { b: null }
    expect(applyValues(base, existing)).toEqual({ a: 1 })
    expect(diffValues(base, applyValues(base, existing), existing)).toEqual({ b: null })
  })

  it('does not change its inputs', () => {
    const base = { a: 1, image: { tag: 'v1' } }
    const edited = { a: 2, image: { tag: 'v2' } }
    const existing = { image: { tag: 'v0' } }
    const copies = structuredClone([base, edited, existing])
    diffValues(base, edited, existing)
    expect([base, edited, existing]).toEqual(copies)
  })
})

describe('applyValues', () => {
  it('merges maps deeply, replaces lists and deletes on null', () => {
    const base = { a: 1, image: { tag: 'v1', pull: 'Always' }, hosts: ['a', 'b'], gone: 1 }
    const patch = { image: { tag: 'v2' }, hosts: ['c'], gone: null, extra: true }
    expect(applyValues(base, patch)).toEqual({
      a: 1,
      image: { tag: 'v2', pull: 'Always' },
      hosts: ['c'],
      extra: true,
    })
    expect(base.image.tag).toBe('v1')
  })
})

describe('mergeValues', () => {
  it('merges maps deeply, replaces lists and keeps null', () => {
    const a = { image: { tag: 'v1', pull: 'Always' }, hosts: ['a'], b: 1 }
    const b = { image: { tag: 'v2' }, hosts: ['b'], b: null }
    expect(mergeValues(a, b)).toEqual({
      image: { tag: 'v2', pull: 'Always' },
      hosts: ['b'],
      b: null,
    })
  })
})
