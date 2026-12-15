import type { RJSFSchema } from '@rjsf/utils'
import { describe, expect, it } from 'vitest'
import {
  hasMissing,
  isMasked,
  schemaErrors,
  schemaHints,
  schemaProblem,
  validator,
} from './schema-validator'
import type { Values } from './values-diff'

// rjsf checks parts of the values too, such as one number.
const part = (v: unknown) => v as Values

const schema: RJSFSchema = {
  type: 'object',
  additionalProperties: false,
  definitions: { port: { type: 'integer', maximum: 65535 } },
  properties: {
    replicas: { type: 'integer', minimum: 1 },
    port: { $ref: '#/definitions/port' },
    image: { type: 'object', properties: { tag: { type: 'string' } } },
    hosts: { type: 'array', items: { type: 'string' } },
    mode: { anyOf: [{ type: 'string' }, { type: 'number' }] },
  },
}

describe('schemaHints', () => {
  it('gives no hints for valid values', () => {
    expect(schemaHints(schema, { replicas: 2, port: 80, image: { tag: 'v1' } })).toEqual([])
  })

  it('gives one hint per real problem, with its path', () => {
    const hints = schemaHints(schema, {
      replicas: 0,
      port: 70000,
      image: { tag: 3 },
      hosts: ['a', 2],
      mode: true,
      extra: 1,
    })
    expect(hints).toEqual([
      'replicas: 0 is less than 1.',
      'port: 70000 is greater than 65535.',
      'image.tag: Instance type "number" is invalid. Expected "string".',
      'hosts.1: Instance type "number" is invalid. Expected "string".',
      'mode: Instance does not match any subschemas.',
      'extra: This key is not allowed.',
    ])
  })

  it('uses the draft named in $schema', () => {
    const draft7 = { $schema: 'http://json-schema.org/draft-07/schema#', ...schema }
    expect(schemaHints(draft7, { replicas: 0 })).toEqual(['replicas: 0 is less than 1.'])
  })

  it('does not use eval, so it works under a strict CSP', () => {
    const spy = globalThis.Function
    let called = false
    globalThis.Function = new Proxy(spy, {
      construct() {
        called = true
        throw new EvalError('blocked')
      },
    })
    try {
      expect(schemaHints(schema, { replicas: 0 })).toHaveLength(1)
    } finally {
      globalThis.Function = spy
    }
    expect(called).toBe(false)
  })
})

describe('schemaProblem', () => {
  it('is empty for a good schema', () => {
    expect(schemaProblem(schema)).toBe('')
  })

  it('names a schema that cannot be used', () => {
    expect(schemaProblem({ properties: { a: { $ref: '#/definitions/missing' } } })).not.toBe('')
  })
})

describe('validator', () => {
  it('checks a part of the schema with the definitions of the root', () => {
    const ref = { $ref: '#/definitions/port' }
    expect(validator.isValid(ref, part(80), schema)).toBe(true)
    expect(validator.isValid(ref, part(70000), schema)).toBe(false)
  })

  it('says not valid when the schema cannot be used', () => {
    expect(validator.isValid({ $ref: '#/definitions/missing' }, part(1), {})).toBe(false)
  })

  it('returns rjsf errors and an error schema', () => {
    const { errors, errorSchema } = validator.validateFormData({ replicas: 0 }, schema)
    expect(errors).toHaveLength(1)
    expect(errors[0]?.property).toBe('.replicas')
    expect((errorSchema as Record<string, { __errors?: string[] }>).replicas?.__errors).toEqual([
      '0 is less than 1.',
    ])
  })
})

describe('schemaErrors', () => {
  const needs = {
    type: 'object',
    required: ['id'],
    properties: {
      id: { type: 'string' },
      size: { type: 'integer', minimum: 1 },
      auth: { type: 'object', required: ['user'], properties: { user: { type: 'string' } } },
    },
  }

  it('puts a missing value on its own field, and other problems on theirs', () => {
    expect(schemaErrors(needs, { size: 0, auth: {} })).toMatchObject({
      id: { __errors: ['This value is missing.'] },
      size: { __errors: ['0 is less than 1.'] },
      auth: { user: { __errors: ['This value is missing.'] } },
    })
  })

  it('is empty for valid values, and for a schema that cannot be used', () => {
    expect(schemaErrors(needs, { id: 'x' })).toEqual({})
    expect(schemaErrors({ $ref: '#/nope' }, {})).toEqual({})
  })
})

describe('hasMissing', () => {
  it('is true only for a missing value', () => {
    const needs = { required: ['id'], properties: { n: { type: 'integer' } } }
    expect(hasMissing(needs, { n: 1 })).toBe(true)
    expect(hasMissing(needs, { id: 1, n: 'x' })).toBe(false)
  })
})

describe('isMasked', () => {
  const secret = { type: 'string', format: 'password' }
  const masked = {
    definitions: { auth: { properties: { token: secret, next: { $ref: '#/definitions/auth' } } } },
    properties: {
      auth: { $ref: '#/definitions/auth' },
      users: { type: 'array', items: { properties: { pass: secret } } },
      one: { anyOf: [{ type: 'integer' }, secret] },
      free: { additionalProperties: secret },
      plain: { type: 'object', properties: { x: { type: 'string' } } },
      password: { type: 'string' },
      old: { dependencies: { mode: { properties: { pass: secret } }, port: ['mode'] } },
      new: { dependentSchemas: { mode: { properties: { pass: secret } } } },
    },
    dependencies: { one: { properties: { key: secret } } },
    dependentSchemas: { one: { properties: { pin: secret } } },
  }

  it.each([
    ['old.pass', true],
    ['old', true],
    ['old.port', false],
    ['new.pass', true],
    ['new', true],
    ['key', true],
    ['pin', true],
    ['auth.token', true],
    ['auth', true],
    ['auth.next.next.token', true],
    ['users', true],
    ['one', true],
    ['free.any', true],
    ['plain', false],
    ['plain.x', false],
    ['password', false],
    ['auth.other', false],
    ['nowhere', false],
  ])('%s: %s', (path, want) => {
    expect(isMasked(masked, path.split('.'))).toBe(want)
  })

  it('is false without a schema', () => {
    expect(isMasked(undefined, ['a'])).toBe(false)
  })
})
