import type { components } from '../api/schema'

export type Me = components['schemas']['Me']
export type Action = 'read' | 'write' | 'admin'

// can says what the UI may show. The server still checks every call.
export function can(me: Me | undefined, action: Action): boolean {
  const roles = me?.roles ?? []
  switch (action) {
    case 'read':
      return roles.length > 0
    case 'write':
      return roles.includes('operator') || roles.includes('admin')
    case 'admin':
      return roles.includes('admin')
  }
}
