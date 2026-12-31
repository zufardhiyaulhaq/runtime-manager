import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { useState } from 'react'
import { beforeEach, describe, expect, it } from 'vitest'
import {
  EMPTY_KUBECONFIG,
  KubeconfigField,
  pickedContext,
  type KubeconfigValue,
} from './kubeconfig-field'

const ctx = (n: string) => ({ name: n, context: { cluster: n, user: `${n}-admin` } })
const cluster = (n: string) => ({
  name: n,
  cluster: { server: `https://${n}.example.com`, 'certificate-authority-data': 'YWJj' },
})
const user = (n: string) => ({ name: `${n}-admin`, user: { token: `${n}-tok` } })
const file = (current: string, ...names: string[]) =>
  JSON.stringify({
    'current-context': current,
    contexts: names.map(ctx),
    clusters: names.map(cluster),
    users: names.map(user),
  })

let last: KubeconfigValue = EMPTY_KUBECONFIG

function Harness() {
  const [v, setV] = useState(EMPTY_KUBECONFIG)
  return (
    <KubeconfigField
      value={v}
      onChange={(next) => {
        last = next
        setV(next)
      }}
      hint="A hint."
    />
  )
}

async function paste(text: string) {
  const u = userEvent.setup()
  render(<Harness />)
  await u.click(screen.getByLabelText('Kubeconfig'))
  await u.paste(text)
  return u
}

beforeEach(() => {
  last = EMPTY_KUBECONFIG
})

describe('KubeconfigField', () => {
  it('shows what it found, and not the login', async () => {
    await paste(file('a', 'a'))
    const found = screen.getByRole('status')
    expect(found).toHaveTextContent('https://a.example.com')
    expect(found).toHaveTextContent('CA included')
    expect(found).toHaveTextContent('a-admin')
    expect(found).not.toHaveTextContent('a-tok')
    expect(screen.queryByLabelText('Context')).not.toBeInTheDocument()
    expect(pickedContext(last)?.server).toBe('https://a.example.com')
  })

  it('asks for the context when there is more than one', async () => {
    const u = await paste(file('b', 'a', 'b'))
    const select = screen.getByLabelText('Context')
    expect(select).toHaveValue('b')
    await u.selectOptions(select, 'a')
    expect(pickedContext(last)?.server).toBe('https://a.example.com')
  })

  it('forgets the chosen context when the text changes', async () => {
    const u = await paste(file('b', 'a', 'b'))
    await u.selectOptions(screen.getByLabelText('Context'), 'a')
    await u.clear(screen.getByLabelText('Kubeconfig'))
    await u.click(screen.getByLabelText('Kubeconfig'))
    await u.paste(file('b', 'a', 'b'))
    expect(screen.getByLabelText('Context')).toHaveValue('b')
  })

  it('shows an error as an alert, and gives no context', async () => {
    await paste('SECRET-MARK')
    expect(screen.getByRole('alert')).toHaveTextContent('This is not a kubeconfig.')
    expect(screen.getByLabelText('Kubeconfig')).toHaveAttribute('aria-invalid', 'true')
    expect(pickedContext(last)).toBeNull()
  })

  it('reads a file', async () => {
    const u = userEvent.setup()
    render(<Harness />)
    await u.upload(screen.getByLabelText('Choose a file'), new File([file('a', 'a')], 'config'))
    expect(await screen.findByRole('status')).toHaveTextContent('https://a.example.com')
  })

  it('refuses a file over 1 MiB', async () => {
    const u = userEvent.setup()
    render(<Harness />)
    const big = new File([new Uint8Array(1024 * 1024 + 1)], 'config')
    await u.upload(screen.getByLabelText('Choose a file'), big)
    expect(await screen.findByRole('alert')).toHaveTextContent('larger than 1 MiB')
    expect(last).toEqual(EMPTY_KUBECONFIG)
  })

  it('keeps the text away from the browser', () => {
    render(<Harness />)
    const box = screen.getByLabelText('Kubeconfig')
    expect(box).toHaveAttribute('autocomplete', 'off')
    expect(box).toHaveAttribute('spellcheck', 'false')
    expect(screen.getByText('A hint.')).toBeInTheDocument()
  })
})
