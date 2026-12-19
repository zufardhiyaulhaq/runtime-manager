import type { ComponentProps, ReactNode } from 'react'
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from '@/components/ui/table'
import { cn } from '@/lib/utils'

export type Column<T> = {
  id: string
  header: string
  cell: (row: T) => ReactNode
  className?: string
}

// DataTable draws rows as text. React escapes every value, so markup in the
// data is shown as it is.
export function DataTable<T>({
  label,
  columns,
  rows,
  rowKey,
  rowProps,
  empty,
}: {
  label: string
  columns: Column<T>[]
  rows: T[]
  rowKey: (row: T) => string
  // rowProps gives extra props to the row of an item, such as a class.
  rowProps?: (row: T) => ComponentProps<'tr'>
  empty?: ReactNode
}) {
  if (rows.length === 0 && empty) return <>{empty}</>
  return (
    <Table aria-label={label}>
      <TableHeader>
        <TableRow>
          {columns.map((c) => (
            <TableHead key={c.id} className={c.className}>
              {c.header}
            </TableHead>
          ))}
        </TableRow>
      </TableHeader>
      <TableBody>
        {rows.map((r) => (
          <TableRow key={rowKey(r)} {...rowProps?.(r)}>
            {columns.map((c) => (
              <TableCell key={c.id} className={cn(c.className)}>
                {c.cell(r)}
              </TableCell>
            ))}
          </TableRow>
        ))}
      </TableBody>
    </Table>
  )
}
