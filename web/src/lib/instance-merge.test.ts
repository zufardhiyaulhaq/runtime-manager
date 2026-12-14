import { describe, expect, it } from 'vitest'
import { changedPaths, conflictsOf, rebase } from './instance-merge'
import type { Values } from './values-diff'

describe('rebase', () => {
  it('keeps the edits and takes the rest of the newer values', () => {
    const before = { a: 1, b: 1, image: { tag: 'v1', pull: 'x' } }
    const after = { a: 1, b: 2, image: { tag: 'v1', pull: 'y' }, c: 3 }
    const sent = { a: 9, b: 1, image: { tag: 'v9', pull: 'x' } }
    expect(rebase(before, after, sent)).toEqual({
      a: 9,
      b: 2,
      c: 3,
      image: { tag: 'v9', pull: 'y' },
    })
  })

  it('keeps a removed value removed, and gives the newer values without an edit', () => {
    expect(rebase({ a: 1, b: 1 }, { a: 1, b: 2 }, { b: 1 })).toEqual({ a: null, b: 2 })
    expect(rebase({ a: 1 }, { b: 2 }, { a: 1 })).toEqual({ b: 2 })
  })
})

describe('changedPaths', () => {
  it('lists each value, a list as one, and a removed map', () => {
    expect(
      changedPaths(
        { a: 1, list: [1, 2], map: { x: 1 }, same: { y: 1 }, 'k.dot': 1 },
        { a: 1, list: [1], same: { y: 1, z: 2 }, 'k.dot': 2 },
      ),
    ).toEqual([['list'], ['map'], ['same', 'z'], ['k.dot']])
  })
})

describe('conflictsOf', () => {
  const run = (before: Values, after: Values, sent: Values, base: Values = {}) =>
    conflictsOf(base, after, rebase(before, after, sent), changedPaths(before, after))

  it('finds the same path, and a path inside the other one, both ways', () => {
    expect(run({ a: 1 }, { a: 2 }, { a: 3 })).toEqual([{ path: ['a'], mine: 3, theirs: 2 }])
    expect(run({ m: { x: 1, y: 1 } }, {}, { m: { x: 2, y: 1 } })).toEqual([
      { path: ['m'], mine: { x: 2 }, theirs: undefined },
    ])
    expect(run({ m: { x: 1 } }, { m: { x: 2 } }, { m: 5 })).toEqual([
      { path: ['m'], mine: 5, theirs: { x: 2 } },
    ])
  })

  it('finds none for other paths, for a like name, or for the same change', () => {
    expect(run({ a: 1, ab: 1 }, { a: 2, ab: 1 }, { a: 1, ab: 2 })).toEqual([])
    expect(run({ m: { x: 1, y: 1 } }, { m: { x: 2, y: 1 } }, { m: { x: 1, y: 2 } })).toEqual([])
    expect(run({ a: 1 }, { a: 2 }, { a: 2 })).toEqual([])
  })

  it('shows the default of the catalog for a value that is not set any more', () => {
    expect(run({ a: 5 }, {}, { a: 7 }, { a: 1 })).toEqual([{ path: ['a'], mine: 7, theirs: 1 }])
  })
})
