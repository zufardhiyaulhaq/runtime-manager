import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { openLoginPage, redirectToLogin } from './redirect'

const assign = vi.fn()

function setConfig(login: boolean) {
  document.head.querySelector('meta[name="rm-config"]')?.remove()
  const m = document.createElement('meta')
  m.name = 'rm-config'
  m.content = JSON.stringify({ login, version: 'v1' })
  document.head.appendChild(m)
}

beforeEach(() => {
  assign.mockClear()
  vi.stubGlobal('location', { assign })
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

  it('goes to login in dev even without the config', () => {
    vi.stubEnv('DEV', true)
    setConfig(false)
    redirectToLogin('/')
    expect(assign).toHaveBeenCalledWith('/auth/login?return_to=%2F')
  })
})

describe('openLoginPage', () => {
  it('loads the login page', () => {
    openLoginPage()
    expect(assign).toHaveBeenCalledWith('/auth/login')
  })
})
