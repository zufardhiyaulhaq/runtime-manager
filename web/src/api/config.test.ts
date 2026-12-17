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
  it('reads login, token_login and version', () => {
    setMeta('{"login":true,"token_login":true,"version":"v1.2.3"}')
    expect(readConfig()).toEqual({ login: true, tokenLogin: true, version: 'v1.2.3' })
  })

  it('falls back when the tag is missing, still a placeholder or broken', () => {
    for (const c of [null, '__RM_CONFIG__', '{broken', '[]', '5']) {
      setMeta(c)
      expect(readConfig()).toEqual({ login: false, tokenLogin: false, version: 'dev' })
    }
  })

  it('ignores fields of the wrong type', () => {
    setMeta('{"login":"yes","token_login":1,"version":7}')
    expect(readConfig()).toEqual({ login: false, tokenLogin: false, version: 'dev' })
  })
})
