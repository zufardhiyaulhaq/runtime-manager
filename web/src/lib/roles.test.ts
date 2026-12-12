import { describe, expect, it } from 'vitest'
import { can, type Me } from './roles'

const me = (roles: Me['roles']): Me => ({
  subject: 'user:a@example.com',
  groups: [],
  roles,
  csrf_token: 't',
})

describe('can', () => {
  it('lets a viewer read only', () => {
    const m = me(['viewer'])
    expect(can(m, 'read')).toBe(true)
    expect(can(m, 'write')).toBe(false)
    expect(can(m, 'admin')).toBe(false)
  })

  it('lets an operator read and write', () => {
    const m = me(['viewer', 'operator'])
    expect(can(m, 'read')).toBe(true)
    expect(can(m, 'write')).toBe(true)
    expect(can(m, 'admin')).toBe(false)
  })

  it('lets an admin do everything', () => {
    const m = me(['viewer', 'operator', 'admin'])
    expect(can(m, 'read')).toBe(true)
    expect(can(m, 'write')).toBe(true)
    expect(can(m, 'admin')).toBe(true)
    expect(can(me(['admin']), 'write')).toBe(true)
  })

  it('gives nothing to a user with no role, or no user', () => {
    for (const m of [me([]), undefined]) {
      expect(can(m, 'read')).toBe(false)
      expect(can(m, 'write')).toBe(false)
      expect(can(m, 'admin')).toBe(false)
    }
  })
})
