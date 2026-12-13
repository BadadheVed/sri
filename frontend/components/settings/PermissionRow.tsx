import type { ReactNode } from 'react'
import { Checkbox } from '@/components/ui'

type PermissionRowProps = {
  name: string
  description?: ReactNode
  checked: boolean
  onChange: (checked: boolean) => void
  disabled?: boolean
  /** A safety-floor row: lock icon, always unchecked, still reachable by keyboard. */
  locked?: boolean
  /** The effective behaviour, shown to the right of the name. */
  chip?: ReactNode
}

// The name is the thing the AI calls, so it is set in mono; the description
// goes back to the body face.
export function PermissionRow({ name, description, checked, onChange, disabled, locked, chip }: PermissionRowProps) {
  return (
    <li className="flex flex-col sm:flex-row sm:items-start sm:justify-between sm:gap-x-4 border-t border-line/60 py-1 first:border-t-0">
      <Checkbox
        label={name}
        description={description}
        checked={checked}
        onChange={onChange}
        disabled={disabled}
        locked={locked}
        className="min-w-0 sm:flex-1 font-mono [&_[id$='-description']]:font-sans"
      />
      {chip && <span className="shrink-0 self-start pb-2 pl-8 sm:py-2.5 sm:pl-0">{chip}</span>}
    </li>
  )
}
