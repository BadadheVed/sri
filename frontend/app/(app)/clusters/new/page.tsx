import type { Metadata } from 'next'
import { redirect } from 'next/navigation'
import { ConnectWizard } from '@/components/clusters/ConnectWizard'
import { PageHeader } from '@/components/shell/PageHeader'
import { getMe } from '@/lib/api-server'

export const metadata: Metadata = { title: 'Connect a cluster' }

export default async function NewClusterPage() {
  const me = await getMe()
  if (!me) redirect('/sign-in')

  return (
    <>
      <PageHeader title="Connect a cluster" description="Register a cluster, then send it a first heartbeat." />
      <ConnectWizard isAdmin={me.role === 'admin'} />
    </>
  )
}
