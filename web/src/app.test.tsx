import { render, screen, within } from '@testing-library/react'
import { afterEach, describe, expect, it } from 'vitest'
import { App } from './app'

function setMeta(content: string | null) {
  document.head.querySelector('meta[name="rm-config"]')?.remove()
  if (content === null) return
  const m = document.createElement('meta')
  m.name = 'rm-config'
  m.content = content
  document.head.appendChild(m)
}

afterEach(() => setMeta(null))

describe('App shell', () => {
  it('renders the brand, the main navigation and a main area', () => {
    render(<App />)
    const nav = screen.getByRole('navigation', { name: 'Main' })
    expect(within(nav).getByText('runtime-manager')).toBeInTheDocument()
    expect(screen.getByRole('main')).toBeInTheDocument()
  })

  it('shows the version from the page config in the footer', () => {
    setMeta('{"login":true,"version":"v1.2.3"}')
    render(<App />)
    expect(screen.getByText('v1.2.3')).toBeInTheDocument()
  })
})

describe('hostile config', () => {
  it('keeps hostile text as plain text', () => {
    setMeta(JSON.stringify({ login: true, version: '"><script>x</script>' }))
    render(<App />)
    expect(screen.getByText('"><script>x</script>')).toBeInTheDocument()
    expect(document.querySelector('script')).toBeNull()
  })
})
