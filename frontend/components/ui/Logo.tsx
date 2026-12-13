import type { ComponentProps } from 'react'
import { cn } from '@/lib/cn'

// A sprig: one stem, two offset leaves. Drawn here, not taken from an icon set.
function SprigMark({ className }: { className?: string }) {
  return (
    <svg
      aria-hidden="true"
      viewBox="0 0 24 24"
      width="20"
      height="20"
      fill="none"
      strokeLinecap="round"
      strokeLinejoin="round"
      className={className}
    >
      <path d="M12 21V9" stroke="currentColor" strokeWidth="1.75" />
      <path d="M12 16C7.5 16 5 13.5 5 9.5c4.5 0 7 2.5 7 6.5Z" fill="currentColor" stroke="currentColor" strokeWidth="1.25" />
      <path d="M12 11.5c0-4 2.5-6.5 7-6.5 0 4-2.5 6.5-7 6.5Z" fill="currentColor" stroke="currentColor" strokeWidth="1.25" />
    </svg>
  )
}

export type LogoProps = ComponentProps<'span'>

// role="img" gives the whole mark one name. Pass aria-hidden when it sits next to
// another "SAGE" heading and would only repeat it.
export function Logo({ className, ...props }: LogoProps) {
  return (
    <span
      role="img"
      aria-label="SAGE"
      {...props}
      className={cn('inline-flex items-center gap-2 font-display text-lg font-semibold text-text', className)}
    >
      <SprigMark className="shrink-0 text-accent" />
      <span aria-hidden="true">SAGE</span>
    </span>
  )
}
