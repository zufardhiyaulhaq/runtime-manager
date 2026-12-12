import { beforeEach, describe, expect, it, vi } from 'vitest'
import { loadWithReload } from './chunk-reload'
import { reloadPage } from './reload'

vi.mock('./reload', () => ({ reloadPage: vi.fn() }))

beforeEach(() => {
  sessionStorage.clear()
  vi.mocked(reloadPage).mockClear()
})

describe('loadWithReload', () => {
  it('reloads the page once when the import fails', async () => {
    const load = () => Promise.reject(new Error('Failed to fetch dynamically imported module'))
    // The promise stays pending while the page reloads.
    void loadWithReload(load)
    await vi.waitFor(() => expect(reloadPage).toHaveBeenCalledTimes(1))
    expect(sessionStorage.getItem('rm-chunk-reload')).toBe('1')
  })

  it('does not reload a second time and throws the error', async () => {
    sessionStorage.setItem('rm-chunk-reload', '1')
    await expect(loadWithReload(() => Promise.reject(new Error('still broken')))).rejects.toThrow(
      'still broken',
    )
    expect(reloadPage).not.toHaveBeenCalled()
  })

  it('clears the guard after a good load', async () => {
    sessionStorage.setItem('rm-chunk-reload', '1')
    const mod = { default: () => null }
    await expect(loadWithReload(() => Promise.resolve(mod))).resolves.toBe(mod)
    expect(sessionStorage.getItem('rm-chunk-reload')).toBeNull()
    expect(reloadPage).not.toHaveBeenCalled()
  })
})
