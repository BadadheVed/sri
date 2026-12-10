import type { ReactNode } from 'react'
import { Info } from 'lucide-react'
import { cn } from '@/lib/cn'

export const ADMIN_ONLY_CHANGE = 'Only admins can change settings.'

// A note, not an alert: it describes the page, it does not interrupt.
export function ReadOnlyNotice({ children = ADMIN_ONLY_CHANGE, className }: { children?: ReactNode; className?: string }) {
  return (
    <div
      role="note"
      className={cn('flex gap-2.5 rounded-ctl border border-line-strong bg-surface-2 p-3 text-sm text-text', className)}
    >
      <Info aria-hidden="true" className="mt-0.5 size-4 shrink-0 text-info" />
      <p>{children}</p>
    </div>
  )
}
