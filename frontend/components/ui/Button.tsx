import type { ComponentProps } from 'react'
import Link from 'next/link'
import { LoaderCircle } from 'lucide-react'
import { cn } from '@/lib/cn'

export type ButtonVariant = 'primary' | 'secondary' | 'ghost' | 'danger'
export type ButtonSize = 'sm' | 'md'

type VisualProps = {
  variant?: ButtonVariant
  size?: ButtonSize
}

const base =
  'inline-flex cursor-pointer items-center justify-center gap-2 rounded-ctl border font-medium whitespace-nowrap ' +
  'transition-colors disabled:cursor-not-allowed disabled:not-aria-busy:opacity-50 aria-busy:cursor-progress'

const variants: Record<ButtonVariant, string> = {
  primary: 'border-transparent bg-accent text-accent-ink hover:bg-accent/90',
  secondary: 'border-line-strong bg-transparent text-text hover:bg-surface-2',
  ghost: 'border-transparent bg-transparent text-muted hover:bg-surface-2 hover:text-text',
  // Solid so the destructive choice reads as the heavy one; accent-ink is the
  // dark/white ink that already passes contrast on the saturated fills.
  danger: 'border-transparent bg-bad text-accent-ink hover:bg-bad/90',
}

// Every size keeps a 40px target on touch screens; sm shrinks from the sm breakpoint up.
const sizes: Record<ButtonSize, string> = {
  sm: 'min-h-10 px-3 text-sm sm:min-h-8',
  md: 'min-h-10 px-4 text-[15px]',
}

function buttonClasses({ variant = 'secondary', size = 'md' }: VisualProps, className?: string) {
  return cn(base, variants[variant], sizes[size], className)
}

export type ButtonProps = ComponentProps<'button'> &
  VisualProps & {
    /** Disables the button, sets aria-busy and shows a spinner. The label stays. */
    loading?: boolean
  }

export function Button({ variant, size, loading, className, disabled, children, ...props }: ButtonProps) {
  return (
    <button
      {...props}
      disabled={disabled || loading}
      aria-busy={loading || undefined}
      className={buttonClasses({ variant, size }, className)}
    >
      {loading && <LoaderCircle aria-hidden="true" className="size-4 animate-spin" />}
      {children}
    </button>
  )
}

export type ButtonLinkProps = ComponentProps<typeof Link> & VisualProps

export function ButtonLink({ variant, size, className, ...props }: ButtonLinkProps) {
  return <Link {...props} className={buttonClasses({ variant, size }, className)} />
}
