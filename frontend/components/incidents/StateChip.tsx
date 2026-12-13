import { Chip } from '@/components/ui'
import { incidentStateInfo } from '@/lib/incident-state'

// The state is always said in words; the tone only adds a dot and a tint.
export function StateChip({ state }: { state: string }) {
  const { label, tone } = incidentStateInfo(state)
  return <Chip tone={tone}>{label}</Chip>
}
