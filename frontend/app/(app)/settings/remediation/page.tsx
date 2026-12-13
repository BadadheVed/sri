import type { Metadata } from 'next'
import { LoadError } from '@/components/incidents/LoadError'
import { RemediationForm } from '@/components/settings/RemediationForm'
import { loadOrRedirect } from '@/lib/incident-data'
import type { PermissionsSettings, RemediationSettings } from '@/lib/types'

export const metadata: Metadata = { title: 'Mode and limits · Settings' }

export default async function RemediationPage() {
  const [remediation, permissions] = await Promise.all([
    loadOrRedirect<RemediationSettings>('/settings/remediation'),
    // The enabled actions are listed in the confirmation for switching to auto.
    loadOrRedirect<PermissionsSettings>('/settings/permissions'),
  ])
  if ('error' in remediation) return <LoadError status={remediation.error.status} reloadHref="/settings/remediation" />
  if ('error' in permissions) return <LoadError status={permissions.error.status} reloadHref="/settings/remediation" />

  const on = (permissions.data.actions ?? []).filter((a) => a.enabled)
  const enabled = on.map((a) => a.name)
  const alwaysAsk = on.filter((a) => a.approval_only).map((a) => a.name)
  return <RemediationForm initial={remediation.data} enabledActions={enabled} alwaysAskActions={alwaysAsk} />
}
