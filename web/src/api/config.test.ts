import { afterEach, describe, expect, it } from 'vitest'
import { readConfig } from './config'

function setMeta(content: string | null) {
  document.head.querySelector('meta[name="rm-config"]')?.remove()
  if (content === null) return
  const m = document.createElement('meta')
  m.name = 'rm-config'
  m.content = content
  document.head.appendChild(m)
}

afterEach(() => setMeta(null))

describe('readConfig', () => {
  it('reads the version', () => {
    setMeta('{"version":"v1.2.3"}')
    expect(readConfig()).toEqual({ version: 'v1.2.3' })
  })

  it('falls back when the tag is missing, still a placeholder or broken', () => {
    for (const c of [null, '__RM_CONFIG__', '{broken', '[]', '5']) {
      setMeta(c)
      expect(readConfig()).toEqual({ version: 'dev' })
    }
  })

  it('ignores a version of the wrong type', () => {
    setMeta('{"version":7}')
    expect(readConfig()).toEqual({ version: 'dev' })
  })
})
