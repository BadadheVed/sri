'use client'

import { useEffect, useId, useRef, useState, type ReactNode } from 'react'
import { cn } from '@/lib/cn'

export type DialogProps = {
  open: boolean
  /** Called for Escape and for a click on the backdrop. The parent decides whether to close. */
  onClose: () => void
  title: string
  description?: ReactNode
  children?: ReactNode
  /** Footer, usually a cancel and a confirm Button. */
  actions: ReactNode
  className?: string
}

// jsdom and very old browsers lack showModal; those fall back to the plain
// `open` attribute so the dialog still renders and can be tested.
function hasModalSupport(): boolean {
  return typeof HTMLDialogElement !== 'undefined' && typeof HTMLDialogElement.prototype.showModal === 'function'
}

export function Dialog({ open, onClose, title, description, children, actions, className }: DialogProps) {
  const ref = useRef<HTMLDialogElement>(null)
  const titleId = useId()
  const descriptionId = useId()
  // True from a press that began inside the dialog until the click it ends in.
  const pressStartedInside = useRef(false)
  // Bumped when the browser closes the dialog by itself, to run the effect again.
  const [reshow, setReshow] = useState(0)

  useEffect(() => {
    const dialog = ref.current
    if (!dialog || !open) return
    const opener = document.activeElement
    if (hasModalSupport()) dialog.showModal()
    else dialog.setAttribute('open', '')
    return () => {
      if (hasModalSupport()) dialog.close()
      else dialog.removeAttribute('open')
      // Browsers restore focus on close; doing it here too covers the fallback
      // and a dialog that unmounts while open.
      if (opener instanceof HTMLElement && opener.isConnected) opener.focus()
    }
  }, [open, reshow])

  return (
    <dialog
      ref={ref}
      aria-labelledby={titleId}
      aria-describedby={description ? descriptionId : undefined}
      // Escape on a native modal arrives as `cancel`. Block the browser's own
      // close so the parent's `open` prop stays the single source of truth.
      onCancel={(event) => {
        event.preventDefault()
        onClose()
      }}
      onKeyDown={(event) => {
        if (event.key === 'Escape' && !hasModalSupport()) {
          event.preventDefault()
          onClose()
        }
      }}
      // A second Escape in a row is not cancelable: the browser closes the
      // dialog without asking. Tell the parent, and bump `reshow` in the same
      // batch; if the parent still has `open` set the effect shows it again.
      onClose={() => {
        if (!open) return
        onClose()
        setReshow((n) => n + 1)
      }}
      onMouseDown={(event) => {
        pressStartedInside.current = event.target !== event.currentTarget
      }}
      // The dialog has no padding, so a click whose target is the dialog itself
      // landed on the backdrop. Not when the press began inside it, though:
      // selecting text and letting go outside also ends in a click here.
      onClick={(event) => {
        const startedInside = pressStartedInside.current
        pressStartedInside.current = false
        if (event.target === event.currentTarget && !startedInside) onClose()
      }}
      className={cn(
        'm-auto w-[calc(100%-2rem)] max-w-lg rounded-panel border border-line bg-surface p-0 text-text backdrop:bg-black/60',
        className,
      )}
    >
      {open && (
        <div className="flex flex-col gap-4 p-5 sm:p-6">
          <div>
            <h2 id={titleId} className="text-xl">
              {title}
            </h2>
            {description && (
              <p id={descriptionId} className="mt-1.5 text-[15px] text-muted">
                {description}
              </p>
            )}
          </div>
          {children && <div className="text-[15px]">{children}</div>}
          <div className="flex flex-wrap justify-end gap-2 border-t border-line pt-4">{actions}</div>
        </div>
      )}
    </dialog>
  )
}
