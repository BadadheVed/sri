import { Chip, type ChipTone } from '@/components/ui'
import type { StreamStatus } from '@/hooks/useTopologyStream'

const WORDS: Record<StreamStatus, { label: string; tone: ChipTone }> = {
  open: { label: 'Live', tone: 'good' },
  connecting: { label: 'Connecting', tone: 'info' },
  reconnecting: { label: 'Reconnecting', tone: 'warn' },
  closed: { label: 'Closed', tone: 'neutral' },
}

// The wrapper stays mounted so a screen reader hears the word change; the chip
// says the state in words, never by colour alone.
export function ConnectionChip({ status }: { status: StreamStatus }) {
  const { label, tone } = WORDS[status]
  return (
    <span aria-live="polite" data-testid="status">
      <span className="sr-only">Connection: </span>
      <Chip tone={tone}>{label}</Chip>
    </span>
  )
}
