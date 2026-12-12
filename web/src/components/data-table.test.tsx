import { render, screen } from '@testing-library/react'
import { describe, expect, it } from 'vitest'
import { DataTable } from './data-table'

type Row = { id: string; name: string }
const columns = [
  { id: 'name', header: 'Name', cell: (r: Row) => r.name },
  { id: 'id', header: 'Id', cell: (r: Row) => <span className="num">{r.id}</span> },
]

describe('DataTable', () => {
  it('renders headers and rows', () => {
    render(
      <DataTable
        label="Things"
        columns={columns}
        rows={[
          { id: '1', name: 'alpha' },
          { id: '2', name: 'beta' },
        ]}
        rowKey={(r) => r.id}
      />,
    )
    expect(screen.getByRole('table', { name: 'Things' })).toBeInTheDocument()
    expect(screen.getAllByRole('columnheader').map((h) => h.textContent)).toEqual(['Name', 'Id'])
    expect(screen.getAllByRole('row')).toHaveLength(3)
    expect(screen.getByText('beta')).toBeInTheDocument()
  })

  it('renders markup as text', () => {
    const { container } = render(
      <DataTable
        label="Things"
        columns={columns}
        rows={[{ id: '1', name: '<script>alert(1)</script>"quoted"' }]}
        rowKey={(r) => r.id}
      />,
    )
    expect(container.querySelector('script')).toBeNull()
    expect(screen.getByText('<script>alert(1)</script>"quoted"')).toBeInTheDocument()
  })

  it('shows the empty state with no rows', () => {
    render(
      <DataTable
        label="Things"
        columns={columns}
        rows={[]}
        rowKey={(r) => r.id}
        empty={<p>Nothing here</p>}
      />,
    )
    expect(screen.getByText('Nothing here')).toBeInTheDocument()
    expect(screen.queryByRole('table')).not.toBeInTheDocument()
  })
})
