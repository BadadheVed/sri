import type { Metadata } from 'next'
import { LoadError } from '@/components/incidents/LoadError'
import { TrustLadder } from '@/components/settings/TrustLadder'
import { loadOrRedirect } from '@/lib/incident-data'
import type { PermissionsSettings, RemediationSettings } from '@/lib/types'

export const metadata: Metadata = { title: 'Permissions · Settings' }

export default async function PermissionsPage() {
  const [permissions, remediation] = await Promise.all([
    loadOrRedirect<PermissionsSettings>('/settings/permissions'),
    // Only the mode is needed, to say what an enabled action will do.
    loadOrRedirect<RemediationSettings>('/settings/remediation'),
  ])
  if ('error' in permissions) return <LoadError status={permissions.error.status} reloadHref="/settings/permissions" />
  if ('error' in remediation) return <LoadError status={remediation.error.status} reloadHref="/settings/permissions" />

  // Go nil slices arrive as null.
  const data: PermissionsSettings = {
    actions: permissions.data.actions ?? [],
    read_tools: permissions.data.read_tools ?? [],
    safety_floor: permissions.data.safety_floor ?? [],
    read_tools_enforced: permissions.data.read_tools_enforced,
  }
  return <TrustLadder initial={data} mode={remediation.data.mode} />
}
