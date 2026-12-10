'use client'

import { useEffect, useId, useSyncExternalStore } from 'react'
import { Monitor, Moon, Sun } from 'lucide-react'
import { cn } from '@/lib/cn'
import {
  readThemeChoice,
  saveThemeChoice,
  subscribeThemeChoice,
  watchSystemTheme,
  type ThemeChoice,
} from '@/lib/theme'

const options = [
  { value: 'system', label: 'System', Icon: Monitor },
  { value: 'light', label: 'Light', Icon: Sun },
  { value: 'dark', label: 'Dark', Icon: Moon },
] as const satisfies ReadonlyArray<{ value: ThemeChoice; label: string; Icon: typeof Sun }>

export function ThemeToggle({ className }: { className?: string }) {
  const name = useId()
  // The server cannot see localStorage, so it renders "system"; the client
  // snapshot takes over right after hydration without a mismatch error.
  const choice = useSyncExternalStore(subscribeThemeChoice, readThemeChoice, () => 'system' as const)

  useEffect(() => {
    if (choice === 'system') return watchSystemTheme()
  }, [choice])

  return (
    <div
      role="radiogroup"
      aria-label="Theme"
      className={cn('inline-flex rounded-ctl border border-line-strong p-0.5', className)}
    >
      {options.map(({ value, label, Icon }) => (
        <label key={value} title={label} className="relative cursor-pointer">
          <input
            type="radio"
            name={name}
            value={value}
            checked={choice === value}
            onChange={() => saveThemeChoice(value)}
            className="peer sr-only"
          />
          <span
            className={
              'flex size-10 items-center justify-center rounded-chip text-muted transition-colors sm:size-8 ' +
              'hover:text-text peer-checked:bg-surface-2 peer-checked:text-text ' +
              'peer-focus-visible:outline-2 peer-focus-visible:outline-offset-2 peer-focus-visible:outline-accent'
            }
          >
            <Icon aria-hidden="true" className="size-4" />
            <span className="sr-only">{label}</span>
          </span>
        </label>
      ))}
    </div>
  )
}
