import type { ComponentProps } from 'react'
import { cn } from '@/lib/cn'

export type TableProps = ComponentProps<'table'> & {
  /**
   * Names the scroll area. When set, the wrapper becomes a focusable region so
   * keyboard users can scroll a table that overflows on narrow screens.
   */
  label?: string
}

export function Table({ label, className, children, ...props }: TableProps) {
  return (
    <div
      className="w-full overflow-x-auto"
      {...(label ? { role: 'region', 'aria-label': label, tabIndex: 0 } : {})}
    >
      <table {...props} className={cn('w-full border-collapse text-left text-sm', className)}>
        {children}
      </table>
    </div>
  )
}

export function THead({ className, ...props }: ComponentProps<'thead'>) {
  return <thead {...props} className={cn('border-b border-line-strong', className)} />
}

export function TBody({ className, ...props }: ComponentProps<'tbody'>) {
  return <tbody {...props} className={className} />
}

// Rules between rows, no zebra stripes.
export function TR({ className, ...props }: ComponentProps<'tr'>) {
  return <tr {...props} className={cn('border-b border-line last:border-b-0', className)} />
}

type CellProps = { numeric?: boolean }

export function TH({ numeric, className, scope = 'col', ...props }: ComponentProps<'th'> & CellProps) {
  return (
    <th
      {...props}
      scope={scope}
      className={cn(
        'px-3 py-2 font-medium whitespace-nowrap text-muted first:pl-0 last:pr-0',
        numeric ? 'text-right tabular-nums' : 'text-left',
        className,
      )}
    />
  )
}

export function TD({ numeric, className, ...props }: ComponentProps<'td'> & CellProps) {
  return (
    <td
      {...props}
      className={cn(
        'px-3 py-3 align-top first:pl-0 last:pr-0',
        numeric ? 'text-right tabular-nums' : 'text-left',
        className,
      )}
    />
  )
}
