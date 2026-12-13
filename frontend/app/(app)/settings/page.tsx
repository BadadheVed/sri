import { redirect } from 'next/navigation'
import { withCluster } from '@/lib/cluster-context'

// Settings has no screen of its own; Mode and limits is the first tab. The
// chosen cluster rides along so the shell does not forget it.
export default async function SettingsPage({
  searchParams,
}: {
  searchParams: Promise<Record<string, string | string[] | undefined>>
}) {
  const { cluster } = await searchParams
  redirect(withCluster('/settings/remediation', typeof cluster === 'string' && cluster ? cluster : null))
}
