import type { ComponentProps } from 'react'
import { cn } from '@/lib/cn'
import type { ChipTone } from '@/lib/tone'

export type { ChipTone }

// The label always uses the text token so it passes contrast in both themes;
// the tone shows in the dot, the rule and a faint tint. Callers must still say
// the state in words, since colour alone is never enough.
const tones: Record<ChipTone, { chip: string; dot: string | null }> = {
  neutral: { chip: 'border-line bg-surface-2 text-muted', dot: null },
  good: { chip: 'border-good/40 bg-good/10 text-text', dot: 'bg-good' },
  warn: { chip: 'border-warn/40 bg-warn/10 text-text', dot: 'bg-warn' },
  bad: { chip: 'border-bad/40 bg-bad/10 text-text', dot: 'bg-bad' },
  info: { chip: 'border-info/40 bg-info/10 text-text', dot: 'bg-info' },
}

export type ChipProps = ComponentProps<'span'> & { tone?: ChipTone }

export function Chip({ tone = 'neutral', className, children, ...props }: ChipProps) {
  const { chip, dot } = tones[tone]
  return (
    <span
      {...props}
      data-tone={tone}
      className={cn(
        'inline-flex items-center gap-1.5 rounded-chip border px-2 py-0.5 text-meta leading-5 font-medium whitespace-nowrap',
        chip,
        className,
      )}
    >
      {dot && <span aria-hidden="true" className={cn('size-1.5 rounded-full', dot)} />}
      {children}
    </span>
  )
}
