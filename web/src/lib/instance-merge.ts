import { applyValues, diffValues, isMap, mergeValues, same, type Values } from './values-diff'

// This module answers what happened to an instance while the user edited it:
// what changed on the server, and which of it the edits would overwrite.

type Path = string[]

// Copy is what the editor keeps of an instance to compare it later.
export type Copy = { values: Values; version: string; namespace: string; desired: boolean }

export function isCopy(v: unknown): v is Copy {
  return (
    isMap(v) &&
    isMap(v.values) &&
    typeof v.version === 'string' &&
    typeof v.namespace === 'string' &&
    typeof v.desired === 'boolean'
  )
}

// leaves lists the paths of a patch. A list is one value.
function leaves(v: Values, at: Path = []): Path[] {
  return Object.entries(v).flatMap(([k, x]) => {
    const path = [...at, k]
    return isMap(x) && Object.keys(x).length > 0 ? leaves(x, path) : [path]
  })
}

function valueAt(v: unknown, path: Path): unknown {
  return path.reduce((node, k) => (isMap(node) && Object.hasOwn(node, k) ? node[k] : undefined), v)
}

const inside = (outer: Path, p: Path) => outer.every((k, i) => p[i] === k)

// rebase moves edits to a newer copy of the instance. sent is what a write
// sends when the instance has the values before. The result is what it sends
// with the same edits when the instance has the values after.
export const rebase = (before: Values, after: Values, sent: Values): Values =>
  mergeValues(after, diffValues(before, sent))

// changedPaths lists the values of the instance that are not the same.
export const changedPaths = (before: Values, after: Values): Path[] =>
  leaves(diffValues(before, after))

export type Conflict = { path: Path; mine: unknown; theirs: unknown }

// conflictsOf lists the changed paths that a write of sent would overwrite. A
// path is also in conflict with one that is inside it. base is the catalog's
// part of the values, so a value that is not set any more shows its default.
export function conflictsOf(
  base: Values,
  after: Values,
  sent: Values,
  changed: Path[],
): Conflict[] {
  const mine = applyValues(base, sent)
  const theirs = applyValues(base, after)
  const out = new Map<string, Conflict>()
  for (const edit of leaves(diffValues(after, sent))) {
    for (const c of changed) {
      const path = edit.length < c.length ? edit : c
      if (!inside(path, edit) || !inside(path, c)) continue
      const found = { path, mine: valueAt(mine, path), theirs: valueAt(theirs, path) }
      if (!same(found.mine ?? null, found.theirs ?? null)) out.set(JSON.stringify(path), found)
    }
  }
  return [...out.values()]
}
