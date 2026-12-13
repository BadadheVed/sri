'use client'

import { useId, type ComponentProps, type ReactNode } from 'react'
import { Check, Lock } from 'lucide-react'
import { cn } from '@/lib/cn'

export type CheckboxProps = Omit<ComponentProps<'input'>, 'checked' | 'onChange' | 'type' | 'children'> & {
  checked: boolean
  onChange: (checked: boolean) => void
  label: string
  description?: ReactNode
  /**
   * Shows a lock and refuses every change. Unlike `disabled` it stays in the
   * tab order, so keyboard and screen reader users can reach the reason in
   * `description`.
   */
  locked?: boolean
}

export function Checkbox({
  checked,
  onChange,
  label,
  description,
  disabled,
  locked,
  id: idProp,
  className,
  ...props
}: CheckboxProps) {
  const generated = useId()
  const id = idProp ?? generated
  const labelId = `${id}-label`
  const descriptionId = description ? `${id}-description` : undefined
  const Icon = locked ? Lock : Check
  return (
    <label
      className={cn(
        'flex min-h-10 items-start gap-3 py-1.5',
        disabled ? 'cursor-not-allowed opacity-60' : locked ? 'cursor-not-allowed' : 'cursor-pointer',
        className,
      )}
    >
      <span className="relative mt-px inline-grid shrink-0">
        <input
          {...props}
          id={id}
          type="checkbox"
          checked={checked}
          disabled={disabled}
          aria-disabled={locked ? true : undefined}
          aria-labelledby={labelId}
          aria-describedby={descriptionId}
          // The box stays controlled, so when a locked change is dropped here React
          // puts the DOM back to `checked` before the browser paints.
          onChange={(event) => {
            if (!locked) onChange(event.target.checked)
          }}
          className={cn(
            'peer size-5 cursor-[inherit] appearance-none rounded-chip border border-line-strong bg-surface transition-colors',
            'checked:border-accent checked:bg-accent',
            locked && 'bg-surface-2',
          )}
        />
        <Icon
          aria-hidden="true"
          className={cn(
            'pointer-events-none absolute inset-0 m-auto size-3.5',
            locked
              ? 'text-muted peer-checked:text-accent-ink'
              : 'text-accent-ink opacity-0 peer-checked:opacity-100',
          )}
        />
      </span>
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
