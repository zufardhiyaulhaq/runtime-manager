// Fails when the JavaScript that the first page loads is over 300 KB gzipped.
// It counts the entry script and the modulepreload links of the built
// index.html. CSS and fonts are not counted. Run it after `npm run build`.
import { readFileSync } from 'node:fs'
import { gzipSync } from 'node:zlib'
import path from 'node:path'
import { fileURLToPath } from 'node:url'

const LIMIT = 300 * 1024
const dist = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '../../internal/ui/dist')

let html
try {
  html = readFileSync(path.join(dist, 'index.html'), 'utf8')
} catch {
  console.error(`size: ${dist}/index.html not found. Run npm run build first.`)
  process.exit(1)
}

const files = new Set()
for (const m of html.matchAll(/<script\b[^>]*\bsrc="([^"]+)"[^>]*>/g)) files.add(m[1])
for (const m of html.matchAll(/<link\b[^>]*>/g)) {
  const tag = m[0]
  if (/rel="modulepreload"/.test(tag)) {
    const href = /href="([^"]+)"/.exec(tag)
    if (href) files.add(href[1])
  }
}
if (files.size === 0) {
  console.error('size: index.html loads no script')
  process.exit(1)
}

let total = 0
for (const f of [...files].sort()) {
  const gz = gzipSync(readFileSync(path.join(dist, f.replace(/^\//, '')))).length
  total += gz
  console.log(`${(gz / 1024).toFixed(1).padStart(8)} KB  ${f}`)
}
console.log(`${(total / 1024).toFixed(1).padStart(8)} KB  total gzipped (limit ${LIMIT / 1024} KB)`)
if (total > LIMIT) {
  console.error('size: over the limit')
  process.exit(1)
}
