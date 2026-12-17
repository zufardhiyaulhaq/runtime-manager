import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { localPath, openLoginPage, redirectToLogin } from './redirect'

const assign = vi.fn()

function setConfig(login: boolean, tokenLogin = false) {
  document.head.querySelector('meta[name="rm-config"]')?.remove()
  const m = document.createElement('meta')
  m.name = 'rm-config'
  m.content = JSON.stringify({ login, token_login: tokenLogin, version: 'v1' })
  document.head.appendChild(m)
}

beforeEach(() => {
  assign.mockClear()
  vi.stubGlobal('location', { assign, pathname: '/clusters' })
  vi.stubEnv('DEV', false)
})
afterEach(() => {
  vi.unstubAllGlobals()
  vi.unstubAllEnvs()
  document.head.querySelector('meta[name="rm-config"]')?.remove()
})

describe('redirectToLogin', () => {
  it('does not navigate when the server has no browser login', () => {
    setConfig(false)
    redirectToLogin('/clusters')
    expect(assign).not.toHaveBeenCalled()
  })

  it('goes to the login page with the encoded return path', () => {
    setConfig(true)
    redirectToLogin('/clusters/a b?x=1&y=2')
    expect(assign).toHaveBeenCalledWith('/auth/login?return_to=%2Fclusters%2Fa%20b%3Fx%3D1%26y%3D2')
  })

  it('goes to the login page of the UI when only a token works', () => {
    setConfig(false, true)
    redirectToLogin('/clusters?x=1')
    expect(assign).toHaveBeenCalledWith('/login?return_to=%2Fclusters%3Fx%3D1')
  })

  it('goes to the provider when both logins work', () => {
    setConfig(true, true)
    redirectToLogin('/')
    expect(assign).toHaveBeenCalledWith('/auth/login?return_to=%2F')
  })

  it('stays on the login page', () => {
    vi.stubGlobal('location', { assign, pathname: '/login' })
    for (const login of [true, false]) {
      setConfig(login, true)
      redirectToLogin('/login')
    }
    expect(assign).not.toHaveBeenCalled()
  })

  it('goes to login in dev even without the config', () => {
    vi.stubEnv('DEV', true)
    setConfig(false)
    redirectToLogin('/')
    expect(assign).toHaveBeenCalledWith('/auth/login?return_to=%2F')
  })
})

describe('openLoginPage', () => {
  it('starts the login with the provider', () => {
    setConfig(true, true)
    openLoginPage()
    expect(assign).toHaveBeenCalledWith('/auth/login')
  })

  it('opens the login page of the UI when only a token works', () => {
    setConfig(false, true)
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
