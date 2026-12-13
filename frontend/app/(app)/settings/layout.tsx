import type { ReactNode } from 'react'
import { SettingsNav } from '@/components/settings/SettingsNav'
import { PageHeader } from '@/components/shell/PageHeader'

export default function SettingsLayout({ children }: { children: ReactNode }) {
  return (
    <>
      <PageHeader title="Settings" description="How SAGE fixes problems, what it may touch and which credentials it uses." />
      <div className="flex flex-col gap-6 lg:flex-row lg:gap-12">
        <SettingsNav />
        <div className="min-w-0 flex-1">{children}</div>
      </div>
    </>
  )
}
