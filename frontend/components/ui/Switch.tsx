'use client'

import { useId, type ComponentProps, type ReactNode } from 'react'
import { cn } from '@/lib/cn'

export type SwitchProps = Omit<
  ComponentProps<'input'>,
  'checked' | 'onChange' | 'type' | 'role' | 'children'
> & {
  checked: boolean
  onChange: (checked: boolean) => void
  label: string
  description?: ReactNode
}

// A native checkbox with role="switch", restyled. The browser supplies focus,
// Space to toggle, and form behaviour; only the look is custom.
export function Switch({
  checked,
  onChange,
  label,
  description,
  disabled,
  id: idProp,
  className,
  ...props
}: SwitchProps) {
  const generated = useId()
  const id = idProp ?? generated
  const labelId = `${id}-label`
  const descriptionId = description ? `${id}-description` : undefined
  return (
    <label
      className={cn(
        'flex min-h-10 items-start gap-3 py-1.5',
        disabled ? 'cursor-not-allowed opacity-60' : 'cursor-pointer',
        className,
      )}
    >
      <input
        {...props}
        id={id}
        type="checkbox"
        role="switch"
        checked={checked}
        disabled={disabled}
        onChange={(event) => onChange(event.target.checked)}
        aria-labelledby={labelId}
        aria-describedby={descriptionId}
        className={
          'h-6 w-11 shrink-0 cursor-[inherit] appearance-none rounded-full border border-line-strong bg-surface-2 ' +
          "transition-colors before:block before:size-4 before:translate-x-[3px] before:translate-y-[3px] before:rounded-full before:bg-muted before:transition-transform before:content-[''] " +
          'checked:border-accent checked:bg-accent checked:before:translate-x-[23px] checked:before:bg-accent-ink'
        }
      />
      <span className="min-w-0">
        <span id={labelId} className="block text-[15px] font-medium text-text">
          {label}
        </span>
        {description && (
          <span id={descriptionId} className="block text-sm text-muted">
            {description}
          </span>
        )}
      </span>
    </label>
  )
}
