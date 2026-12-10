import type { Metadata } from 'next'
import { redirect } from 'next/navigation'
import { LoadError } from '@/components/incidents/LoadError'
import { CredentialsForm } from '@/components/settings/CredentialsForm'
import { getMe } from '@/lib/api-server'
import { loadOrRedirect } from '@/lib/incident-data'
import type { CredentialsSettings } from '@/lib/types'

export const metadata: Metadata = { title: 'API keys and integrations · Settings' }

export default async function CredentialsPage() {
  const me = await getMe()
  if (!me) redirect('/sign-in')
  // The backend answers a viewer with 403, so a viewer's page does not ask.
  if (me.role !== 'admin') return <CredentialsForm initial={null} />

  const loaded = await loadOrRedirect<CredentialsSettings>('/settings/credentials')
  if ('error' in loaded) {
    if (loaded.error.status === 403) return <CredentialsForm initial={null} />
    return <LoadError status={loaded.error.status} reloadHref="/settings/credentials" />
  }
  return <CredentialsForm initial={loaded.data} />
}
