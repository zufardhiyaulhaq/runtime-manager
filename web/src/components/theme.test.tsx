import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { getTheme } from '../lib/theme'
import { ThemeToggle } from './theme-toggle'

function stubSystem(dark: boolean) {
  vi.stubGlobal(
    'matchMedia',
    vi.fn().mockImplementation(() => ({
      matches: dark,
      addEventListener: vi.fn(),
      removeEventListener: vi.fn(),
    })),
  )
}

beforeEach(() => {
  localStorage.clear()
  document.documentElement.classList.remove('dark')
})
afterEach(() => vi.unstubAllGlobals())

describe('theme', () => {
  it('defaults to system', () => {
    stubSystem(false)
    expect(getTheme()).toBe('system')
  })

  it('saves dark and light in localStorage and sets the dark class', async () => {
    stubSystem(false)
    render(<ThemeToggle />)
    await userEvent.click(screen.getByRole('button', { name: 'Dark' }))
    expect(localStorage.getItem('rm-theme')).toBe('dark')
    expect(document.documentElement).toHaveClass('dark')
    expect(screen.getByRole('button', { name: 'Dark' })).toHaveAttribute('aria-pressed', 'true')
    await userEvent.click(screen.getByRole('button', { name: 'Light' }))
    expect(localStorage.getItem('rm-theme')).toBe('light')
    expect(document.documentElement).not.toHaveClass('dark')
  })

  it('system follows the colour scheme of the browser', async () => {
    stubSystem(true)
    render(<ThemeToggle />)
    await userEvent.click(screen.getByRole('button', { name: 'System' }))
    expect(localStorage.getItem('rm-theme')).toBe('system')
    expect(document.documentElement).toHaveClass('dark')
  })

  it('ignores a bad saved value', () => {
    stubSystem(false)
    localStorage.setItem('rm-theme', 'purple')
    expect(getTheme()).toBe('system')
  })
})
