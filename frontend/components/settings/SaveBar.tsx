import { AuthMessage } from '@/components/auth/AuthMessage'
import { Button } from '@/components/ui'

type SaveBarProps = {
  /** How many things differ from what is saved. */
  changes: number
  saveLabel: string
  saving?: boolean
  /** A failed save, announced at once and kept next to the button that failed. */
  error?: string | null
  onSave: () => void
  onDiscard: () => void
}

// Sticks to the bottom of the viewport while there is something to save, so the
// way to save or back out is never scrolled away from a long list.
export function SaveBar({ changes, saveLabel, saving = false, error, onSave, onDiscard }: SaveBarProps) {
  return (
    <div className="sticky bottom-0 z-10 border-t border-line-strong bg-bg py-3">
      {error && (
        <AuthMessage tone="error" className="mb-3">
          {error}
        </AuthMessage>
      )}
      <div className="flex flex-wrap items-center justify-between gap-3">
        <p className="text-[15px] font-medium text-text">{changes === 1 ? '1 change' : `${changes} changes`}</p>
        <div className="flex gap-2">
          <Button type="button" variant="ghost" onClick={onDiscard} disabled={saving}>
            Discard
          </Button>
          <Button type="button" variant="primary" onClick={onSave} loading={saving}>
            {saveLabel}
          </Button>
        </div>
      </div>
    </div>
  )
}
