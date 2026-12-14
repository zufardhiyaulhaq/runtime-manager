// The order of addon versions. The API lists them by text, which puts 1.10.0
// before 1.9.0.

type Parsed = { core: bigint[]; pre: string[] }

// A leading v and a short version such as 1.2 are fine, as in Helm. Build data
// (+...) is not part of the order.
const SEMVER = /^v?(\d+)(?:\.(\d+))?(?:\.(\d+))?(?:-([0-9A-Za-z.-]+))?(?:\+[0-9A-Za-z.-]+)?$/

function parse(version: string): Parsed | null {
  const m = SEMVER.exec(version)
  if (!m) return null
  return { core: [m[1], m[2], m[3]].map((n) => BigInt(n ?? 0)), pre: m[4]?.split('.') ?? [] }
}

const order = <T extends bigint | string | number>(a: T, b: T) => (a < b ? -1 : a > b ? 1 : 0)

// precedence compares by the rules of semver: less than 0 when a is older.
function precedence(a: Parsed, b: Parsed): number {
  for (const [i, n] of a.core.entries()) {
    const d = order(n, b.core[i] ?? 0n)
    if (d !== 0) return d
  }
  // A pre-release is older than its release.
  if (a.pre.length === 0 || b.pre.length === 0) return order(b.pre.length, a.pre.length)
  for (const [i, x] of a.pre.entries()) {
    const y = b.pre[i]
    if (y === undefined) return 1
    const nx = /^\d+$/.test(x)
    const ny = /^\d+$/.test(y)
    // A number is older than a word.
    const d = nx && ny ? order(BigInt(x), BigInt(y)) : nx !== ny ? (nx ? -1 : 1) : order(x, y)
    if (d !== 0) return d
  }
  return order(a.pre.length, b.pre.length)
}

// sortVersions returns the items with the newest version first. A version that
// is not semver comes after the others, in text order.
export function sortVersions<T>(items: T[], versionOf: (item: T) => string): T[] {
  return items
    .map((item) => ({ item, text: versionOf(item), v: parse(versionOf(item)) }))
    .sort((a, b) => {
      if (a.v && b.v) return precedence(b.v, a.v) || order(a.text, b.text)
      if (a.v || b.v) return a.v ? -1 : 1
      return order(a.text, b.text)
    })
    .map((x) => x.item)
}

// isOlder is true when a is an older version than b. It is false when one of
// them is not semver, because nobody can tell.
export function isOlder(a: string, b: string): boolean {
  const pa = parse(a)
  const pb = parse(b)
  return pa !== null && pb !== null && precedence(pa, pb) < 0
}

// newestVersion is the newest release, or the newest version when there is no
// release.
export function newestVersion<T>(items: T[], versionOf: (item: T) => string): T | undefined {
  const sorted = sortVersions(items, versionOf)
  return sorted.find((i) => parse(versionOf(i))?.pre.length === 0) ?? sorted[0]
}
