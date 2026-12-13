'use client'

import { useEffect, useId, useRef, useState } from 'react'
import { Button, Dialog, PasswordField } from '@/components/ui'
import type { SecretStatus } from '@/lib/types'

// The backend never sends a secret back, only whether one is set and, for a
// long enough value, its last four characters. This component keeps to that:
// the only place a value ever exists is the box the person is typing in, and
// nothing here renders it as text.
export function secretStatusText(status: SecretStatus): string {
  if (!status.set) return 'Not set'
  if (status.source === 'env') return 'Set from the server environment'
  if (status.last4) return `Set, ends in …${status.last4}`
  return 'Set, value hidden'
}

type SecretFieldProps = {
  label: string
  status: SecretStatus
  hint?: string
  /** The replace box is showing. */
  open: boolean
  /** What has been typed in it. */
  value: string
  error?: string
  disabled?: boolean
  onOpen: () => void
  onCancel: () => void
  onChange: (value: string) => void
  /** Called once the person confirms removal; resolves with whether it worked. */
  onRemove: () => boolean | void | Promise<boolean | void>
}

export function SecretField({
  label,
  status,
  hint,
  open,
  value,
  error,
  disabled,
  onOpen,
  onCancel,
  onChange,
  onRemove,
}: SecretFieldProps) {
  const id = useId()
  const [confirming, setConfirming] = useState(false)
  const inputRef = useRef<HTMLInputElement>(null)
  const openRef = useRef<HTMLButtonElement>(null)
  const statusRef = useRef<HTMLParagraphElement>(null)
  const wasOpen = useRef(open)

  // The button the person pressed is replaced by the input and back, so focus
  // follows: into the input on open, onto the opening button on cancel. When a
  // save closes the box, the form moves focus on afterwards and wins.
  useEffect(() => {
    if (open && !wasOpen.current) inputRef.current?.focus()
    if (!open && wasOpen.current) openRef.current?.focus()
    wasOpen.current = open
  }, [open])
  // Only a value saved here can be removed here; one from the environment is not ours to clear.
  const removable = status.set && status.source === 'stored'

  return (
    <div role="group" aria-labelledby={`${id}-label`} className="flex flex-col gap-2">
      <div className="flex flex-wrap items-center justify-between gap-x-4 gap-y-2">
        <div className="min-w-0">
          <p id={`${id}-label`} className="text-sm font-medium text-text">
            {label}
          </p>
          <p ref={statusRef} tabIndex={-1} className="text-[15px] text-muted focus:outline-none">
            {secretStatusText(status)}
          </p>
        </div>
        {!open && (
          <div className="flex gap-2">
            <Button ref={openRef} type="button" size="sm" onClick={onOpen} disabled={disabled} aria-label={`${status.set ? 'Replace' : 'Add'} ${label}`}>
              {status.set ? 'Replace' : 'Add'}
            </Button>
            {removable && (
              <Button
                type="button"
                size="sm"
                variant="ghost"
                onClick={() => setConfirming(true)}
                disabled={disabled}
                aria-label={`Remove ${label}`}
              >
                Remove
              </Button>
            )}
          </div>
        )}
      </div>

      {open && (
        <div className="flex flex-col items-start gap-2">
          <PasswordField
            label={`New value for ${label}`}
            hint={hint}
            error={error}
            ref={inputRef}
            value={value}
            onChange={(event) => onChange(event.target.value)}
            autoComplete="off"
            spellCheck={false}
            disabled={disabled}
            className="w-full max-w-md"
          />
          <Button type="button" size="sm" variant="ghost" onClick={onCancel}>
            Cancel
          </Button>
        </div>
      )}

      <Dialog
        open={confirming}
        onClose={() => setConfirming(false)}
        title={`Remove ${label}?`}
        description="SAGE stops using the stored value. You can add a new one later."
        actions={
          <>
            <Button type="button" variant="secondary" onClick={() => setConfirming(false)}>
              Cancel
            </Button>
            <Button
              type="button"
              variant="danger"
              onClick={async () => {
                setConfirming(false)
                const removed = await onRemove()
                // The Remove button is gone once the value is cleared, so the
                // status line, which now reads "Not set", takes focus. After a
                // failure nothing changed and the Remove button is still there.
                if (removed !== false) statusRef.current?.focus()
              }}
            >
              Remove
            </Button>
          </>
        }
      />
    </div>
  )
}
