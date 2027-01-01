import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { localPath, openLoginPage, redirectToLogin } from './redirect'

const assign = vi.fn()

beforeEach(() => {
  assign.mockClear()
  vi.stubGlobal('location', { assign, pathname: '/clusters' })
})
afterEach(() => vi.unstubAllGlobals())

describe('redirectToLogin', () => {
  it('goes to the login page with the encoded return path', () => {
    redirectToLogin('/clusters/a b?x=1&y=2')
    expect(assign).toHaveBeenCalledWith('/login?return_to=%2Fclusters%2Fa%20b%3Fx%3D1%26y%3D2')
  })

  it('stays on the login page', () => {
    vi.stubGlobal('location', { assign, pathname: '/login' })
    redirectToLogin('/login')
    expect(assign).not.toHaveBeenCalled()
  })
})

describe('openLoginPage', () => {
  it('opens the login page', () => {
    openLoginPage()
    expect(assign).toHaveBeenCalledWith('/login')
  })
})

describe('localPath', () => {
  it('keeps a path of this site', () => {
    for (const p of ['/', '/clusters/a?x=1&y=2']) expect(localPath(p)).toBe(p)
  })

  it('refuses another site and the login page itself', () => {
    const bad = [
      null,
      '',
      'clusters',
      'https://evil.example.com',
      '//evil.example.com',
      '/\\evil.example.com',
      '/\t/evil.example.com',
      'javascript:alert(1)',
      '/login',
      '/login?return_to=/login',
    ]
    for (const p of bad) expect(localPath(p)).toBe('/')
  })
})
