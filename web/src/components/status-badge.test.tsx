import { render, screen } from '@testing-library/react'
import { describe, expect, it } from 'vitest'
import { StatusBadge } from './status-badge'

const cases: [string, string, string][] = [
  ['RUNNING', 'blue', 'Running'],
  ['ONBOARDING', 'blue', 'Onboarding'],
  ['SUCCEEDED', 'green', 'Succeeded'],
  ['READY', 'green', 'Ready'],
  ['Successful', 'green', 'Successful'],
  ['healthy', 'green', 'Healthy'],
  ['WAITING_APPROVAL', 'amber', 'Waiting approval'],
  ['degraded', 'amber', 'Degraded'],
  ['deprecated', 'amber', 'Deprecated'],
  ['FAILED', 'red', 'Failed'],
  ['blocked', 'red', 'Blocked'],
  ['CANCELLED', 'grey', 'Cancelled'],
  ['SUPERSEDED', 'grey', 'Superseded'],
  ['OFFBOARDED', 'grey', 'Offboarded'],
  ['missing', 'grey', 'Missing'],
  ['SOMETHING_NEW', 'grey', 'Something new'],
]

describe('StatusBadge', () => {
  it.each(cases)('%s is %s and shows text', (value, tone, text) => {
    render(<StatusBadge value={value} />)
    const badge = screen.getByText(text)
    expect(badge).toBeVisible()
    expect(badge.closest('[data-tone]')).toHaveAttribute('data-tone', tone)
    const colour = tone === 'grey' ? 'text-neutral-' : `text-${tone}-`
    expect(badge.closest('[data-tone]')?.className).toContain(colour)
  })

  it('renders markup as text', () => {
    const { container } = render(<StatusBadge value={'<img src=x onerror=alert(1)>'} />)
    expect(container.querySelector('img')).toBeNull()
    expect(container).toHaveTextContent('<img src=x onerror=alert(1)>')
  })

  it('shows nothing odd for an empty value', () => {
    render(<StatusBadge value="" />)
    expect(screen.getByText('Unknown')).toBeInTheDocument()
  })
})
