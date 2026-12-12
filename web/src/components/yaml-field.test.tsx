import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { useState } from 'react'
import { describe, expect, it } from 'vitest'
import { checkYaml, YamlField } from './yaml-field'

describe('checkYaml', () => {
  it('accepts empty text as an empty map', () => {
    expect(checkYaml('')).toEqual({ value: {}, error: '' })
  })

  it('reads a map', () => {
    expect(checkYaml('a: 1\nb:\n  c: x').value).toEqual({ a: 1, b: { c: 'x' } })
  })

  it('rejects text that is not YAML', () => {
    expect(checkYaml('a: [1').error).not.toBe('')
  })

  it('rejects a list and a plain word', () => {
    expect(checkYaml('- a\n- b').error).toMatch(/map/)
    expect(checkYaml('hello').error).toMatch(/map/)
  })

  it('checks a JSON Schema only when asked', () => {
    expect(checkYaml('type: array', { schema: false }).error).toBe('')
    expect(checkYaml('type: array', { schema: true }).error).toMatch(/map of values/)
    expect(
      checkYaml('type: object\nproperties:\n  a:\n    type: string', { schema: true }).error,
    ).toBe('')
  })

  it('rejects a schema with a ref that does not exist', () => {
    expect(
      checkYaml('properties:\n  a:\n    $ref: "#/$defs/nope"', { schema: true }).error,
    ).toMatch(/does not exist/)
  })
})

function Host({ schema }: { schema?: boolean }) {
  const [text, setText] = useState('')
  return <YamlField label="Thing (YAML)" value={text} onChange={setText} schema={schema} />
}

describe('YamlField', () => {
  it('shows the error under the box while the user types', async () => {
    render(<Host />)
    const user = userEvent.setup()
    await user.type(screen.getByLabelText('Thing (YAML)'), '- a')
    expect(await screen.findByRole('alert')).toHaveTextContent(/map/)
  })

  it('shows a schema error', async () => {
    render(<Host schema />)
    const user = userEvent.setup()
    await user.type(screen.getByLabelText('Thing (YAML)'), 'type: array')
    expect(await screen.findByRole('alert')).toHaveTextContent(/map of values/)
  })
})
