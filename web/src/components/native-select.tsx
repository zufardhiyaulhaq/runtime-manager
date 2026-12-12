import type { ComponentProps } from 'react'
import { cn } from '@/lib/utils'

// NativeSelect is a plain <select> with the look of our inputs. A native
// select works with the keyboard and screen readers out of the box.
export function NativeSelect({ className, ...props }: ComponentProps<'select'>) {
  return (
    <select
      {...props}
      className={cn(
        'border-input bg-background h-9 w-full rounded-md border px-3 text-sm shadow-xs',
        'focus-visible:ring-ring/50 focus-visible:border-ring focus-visible:ring-[3px] focus-visible:outline-none',
        'disabled:cursor-not-allowed disabled:opacity-50',
        className,
      )}
    />
  )
}
