import type { ReactNode } from 'react'
import { CircleAlert, Info } from 'lucide-react'
import { cn } from '@/lib/cn'

type AuthMessageProps = {
  /** "error" is announced at once (role="alert"); "notice" is plain information. */
  tone: 'error' | 'notice'
  children: ReactNode
  /** Lets a field point at the message with aria-describedby. */
  id?: string
  className?: string
}

// The text keeps the main text colour so it passes contrast in both themes;
// only the border, tint and icon carry the tone.
export function AuthMessage({ tone, children, id, className }: AuthMessageProps) {
  const error = tone === 'error'
  const Icon = error ? CircleAlert : Info
  return (
    <div
      id={id}
      role={error ? 'alert' : undefined}
      className={cn(
        'flex gap-2.5 rounded-ctl border p-3 text-sm text-text',
        error ? 'border-bad/40 bg-bad/10' : 'border-line-strong bg-surface-2',
        className,
      )}
    >
      <Icon aria-hidden="true" className={cn('mt-0.5 size-4 shrink-0', error ? 'text-bad' : 'text-info')} />
      <p>{children}</p>
    </div>
  )
}
