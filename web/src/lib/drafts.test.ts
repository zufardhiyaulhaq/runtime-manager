import { afterEach, describe, expect, it, vi } from 'vitest'
import { clearDraft, clearDrafts, loadDraft, saveDraft } from './drafts'

afterEach(() => {
  sessionStorage.clear()
  vi.restoreAllMocks()
})

describe('drafts', () => {
  it('saves under rm-draft:<path> in sessionStorage', () => {
    saveDraft('/clusters/c1/install', { addon: 'podinfo', values: { a: 1 } })
    expect(JSON.parse(sessionStorage.getItem('rm-draft:/clusters/c1/install') ?? '')).toEqual({
      addon: 'podinfo',
      values: { a: 1 },
    })
    expect(localStorage.length).toBe(0)
  })

  it('loads what was saved', () => {
    saveDraft('/p', { name: 'demo' })
    expect(loadDraft('/p')).toEqual({ name: 'demo' })
  })

  it('returns null when there is no draft or it is broken', () => {
    expect(loadDraft('/none')).toBeNull()
    sessionStorage.setItem('rm-draft:/bad', '{not json')
    expect(loadDraft('/bad')).toBeNull()
  })

  it('keeps drafts of other pages apart', () => {
    saveDraft('/a', 1)
    saveDraft('/b', 2)
    clearDraft('/a')
    expect(loadDraft('/a')).toBeNull()
    expect(loadDraft('/b')).toBe(2)
  })

  it('clears every draft, and nothing else', () => {
    saveDraft('/a', 1)
    sessionStorage.setItem('other', 'x')
    saveDraft('/b', 2)
    saveDraft('/c', 3)
    clearDrafts()
    expect(Object.keys(sessionStorage)).toEqual(['other'])
  })

  it('does not throw when storage fails', () => {
    saveDraft('/old', 1)
    vi.spyOn(Storage.prototype, 'setItem').mockImplementation(() => {
      throw new Error('quota')
    })
    expect(() => saveDraft('/p', { a: 1 })).not.toThrow()
    vi.spyOn(Storage.prototype, 'removeItem').mockImplementation(() => {
      throw new Error('blocked')
    })
    expect(clearDrafts).not.toThrow()
  })
})
