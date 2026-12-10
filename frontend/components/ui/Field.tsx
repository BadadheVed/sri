'use client'

import { useId, useState, type ComponentProps, type ReactNode } from 'react'
import { ChevronDown, Eye, EyeOff } from 'lucide-react'
import { cn } from '@/lib/cn'

type FieldProps = {
  label: string
  hint?: ReactNode
  error?: string
}

function useFieldIds(idProp: string | undefined, hint: ReactNode, error: string | undefined, extra?: string) {
  const generated = useId()
  const id = idProp ?? generated
  const hintId = hint ? `${id}-hint` : undefined
  const errorId = error ? `${id}-error` : undefined
  const describedBy = [extra, hintId, errorId].filter(Boolean).join(' ') || undefined
  return { id, hintId, errorId, describedBy }
}

const control =
  'block w-full min-h-10 rounded-ctl border bg-surface px-3 text-[15px] text-text ' +
  'placeholder:text-muted disabled:cursor-not-allowed disabled:opacity-50'

function controlBorder(invalid: boolean) {
  return invalid ? 'border-bad' : 'border-line-strong'
}

function FieldFrame({
  id,
  label,
  hint,
  hintId,
  error,
  errorId,
  className,
  children,
}: FieldProps & {
  id: string
  hintId?: string
  errorId?: string
  className?: string
  children: ReactNode
}) {
  return (
    <div className={cn('flex flex-col gap-1.5', className)}>
      <label htmlFor={id} className="text-sm font-medium text-text">
        {label}
      </label>
      {children}
      {hint && (
        <p id={hintId} className="text-sm text-muted">
          {hint}
        </p>
      )}
      {error && (
        <p id={errorId} role="alert" className="text-sm text-bad">
          {error}
        </p>
      )}
    </div>
  )
}

export type TextFieldProps = FieldProps & ComponentProps<'input'>

export function TextField({
  label,
  hint,
  error,
  id: idProp,
  className,
  'aria-describedby': describedByProp,
  ...props
}: TextFieldProps) {
  const { id, hintId, errorId, describedBy } = useFieldIds(idProp, hint, error, describedByProp)
  return (
    <FieldFrame id={id} label={label} hint={hint} hintId={hintId} error={error} errorId={errorId} className={className}>
      <input
        {...props}
        id={id}
        aria-describedby={describedBy}
        aria-invalid={error ? true : undefined}
        className={cn(control, controlBorder(!!error))}
      />
    </FieldFrame>
  )
}

export type PasswordFieldProps = FieldProps & Omit<ComponentProps<'input'>, 'type'>

export function PasswordField({
  label,
  hint,
  error,
  id: idProp,
  className,
  'aria-describedby': describedByProp,
  ...props
}: PasswordFieldProps) {
  const { id, hintId, errorId, describedBy } = useFieldIds(idProp, hint, error, describedByProp)
  const [visible, setVisible] = useState(false)
  const Icon = visible ? EyeOff : Eye
  // "Show password", "Show API key": the field is named so two toggles on one
  // page can be told apart. Only a leading capital is lowered, so an acronym stays.
  const name = `Show ${/^[A-Z][a-z]/.test(label) ? label[0].toLowerCase() + label.slice(1) : label}`
  return (
    <FieldFrame id={id} label={label} hint={hint} hintId={hintId} error={error} errorId={errorId} className={className}>
      <div className="relative">
        <input
          {...props}
          id={id}
          type={visible ? 'text' : 'password'}
          aria-describedby={describedBy}
          aria-invalid={error ? true : undefined}
          className={cn(control, controlBorder(!!error), 'pr-11')}
        />
        {/* The name does not change with the state; aria-pressed carries it. */}
        <button
          type="button"
          aria-label={name}
          aria-pressed={visible}
          onClick={() => setVisible((v) => !v)}
          className="absolute inset-y-0 right-0 flex w-10 cursor-pointer items-center justify-center rounded-r-ctl text-muted hover:text-text"
        >
          <Icon aria-hidden="true" className="size-4" />
        </button>
      </div>
    </FieldFrame>
  )
}

export type SelectFieldProps = FieldProps & ComponentProps<'select'>

export function SelectField({
  label,
  hint,
  error,
  id: idProp,
  className,
  children,
  'aria-describedby': describedByProp,
  ...props
}: SelectFieldProps) {
  const { id, hintId, errorId, describedBy } = useFieldIds(idProp, hint, error, describedByProp)
  return (
    <FieldFrame id={id} label={label} hint={hint} hintId={hintId} error={error} errorId={errorId} className={className}>
      <div className="relative">
        <select
          {...props}
          id={id}
          aria-describedby={describedBy}
          aria-invalid={error ? true : undefined}
          className={cn(control, controlBorder(!!error), 'appearance-none pr-10')}
        >
          {children}
        </select>
        <ChevronDown
          aria-hidden="true"
          className="pointer-events-none absolute top-1/2 right-3 size-4 -translate-y-1/2 text-muted"
        />
      </div>
    </FieldFrame>
  )
}
