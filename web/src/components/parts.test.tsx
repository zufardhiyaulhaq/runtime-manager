import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'
import { ApiError } from '../api/errors'
import { ConfirmDialog } from './confirm-dialog'
import { FilterBox } from './filter-box'
import { LoadMore } from './load-more'
import { Problem } from './problem'
import { RelativeTime } from './relative-time'

describe('RelativeTime', () => {
  const now = new Date('2026-12-12T10:00:00Z')
  it('shows a short relative time and keeps the exact time in the element', () => {
    render(<RelativeTime at="2026-12-12T09:57:00Z" now={now} />)
    const t = screen.getByText('3 minutes ago')
    expect(t.tagName).toBe('TIME')
    expect(t).toHaveAttribute('datetime', '2026-12-12T09:57:00.000Z')
  })
  it('handles days and a missing time', () => {
    const { rerender } = render(<RelativeTime at="2026-12-09T10:00:00Z" now={now} />)
    expect(screen.getByText('3 days ago')).toBeInTheDocument()
    rerender(<RelativeTime at={undefined} now={now} />)
    expect(screen.getByText('never')).toBeInTheDocument()
  })
})

describe('Problem', () => {
  it('shows the detail of an API error', () => {
    render(<Problem error={new ApiError(409, 'cluster is busy')} />)
    expect(screen.getByRole('alert')).toHaveTextContent('cluster is busy')
  })
  it('says the role is not enough on 403', () => {
    render(<Problem error={new ApiError(403, 'forbidden')} />)
    expect(screen.getByRole('alert')).toHaveTextContent('Your role does not allow this.')
  })
  it('asks for a reload on a CSRF 403 that the retry did not fix', () => {
    render(<Problem error={new ApiError(403, 'missing or wrong X-CSRF-Token header')} />)
    expect(screen.getByRole('alert')).toHaveTextContent('Your session changed. Reload the page.')
    expect(screen.getByRole('alert')).not.toHaveTextContent('Your role does not allow this.')
  })
  it('offers Retry on a network error', async () => {
    const retry = vi.fn()
    render(<Problem error={new TypeError('Failed to fetch')} onRetry={retry} />)
    expect(screen.getByRole('alert')).toHaveTextContent('Cannot reach the server')
    await userEvent.click(screen.getByRole('button', { name: 'Retry' }))
    expect(retry).toHaveBeenCalled()
  })
})

describe('ConfirmDialog', () => {
  it('confirms at once with no typed name', async () => {
    const onConfirm = vi.fn()
    render(
      <ConfirmDialog
        open
        onOpenChange={() => {}}
        title="Rotate token"
        description="This changes the token."
        confirmLabel="Rotate"
        onConfirm={onConfirm}
      />,
    )
    expect(screen.getByRole('dialog', { name: 'Rotate token' })).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'Rotate' }))
    expect(onConfirm).toHaveBeenCalledTimes(1)
  })
  it('keeps the button off until the name is typed', async () => {
    const onConfirm = vi.fn()
    render(
      <ConfirmDialog
        open
        onOpenChange={() => {}}
        title="Offboard"
        description="Type the name."
        confirmLabel="Offboard"
        typeToConfirm="prod-1"
        onConfirm={onConfirm}
      />,
    )
    const button = screen.getByRole('button', { name: 'Offboard' })
    expect(button).toBeDisabled()
    await userEvent.type(screen.getByLabelText('Type prod-1 to confirm'), 'prod-1')
    expect(button).toBeEnabled()
    await userEvent.click(button)
    expect(onConfirm).toHaveBeenCalledTimes(1)
  })
})

describe('FilterBox and LoadMore', () => {
  it('FilterBox is labelled and says it filters loaded rows only', async () => {
    const onChange = vi.fn()
    render(<FilterBox value="" onChange={onChange} />)
    await userEvent.type(screen.getByLabelText('Filter'), 'a')
    expect(onChange).toHaveBeenCalledWith('a')
    expect(screen.getByText('Filters the rows loaded so far.')).toBeInTheDocument()
  })
  it('LoadMore shows only when there is more', async () => {
    const onClick = vi.fn()
    const { rerender } = render(<LoadMore hasMore onClick={onClick} />)
    await userEvent.click(screen.getByRole('button', { name: 'Load more' }))
    expect(onClick).toHaveBeenCalled()
    rerender(<LoadMore hasMore={false} onClick={onClick} />)
    expect(screen.queryByRole('button')).not.toBeInTheDocument()
  })
})
