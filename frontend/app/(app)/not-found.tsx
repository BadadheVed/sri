import { PageHeader } from '@/components/shell/PageHeader'
import { ButtonLink } from '@/components/ui'

// Shown inside the shell when a page calls notFound() (a cluster or incident
// that does not exist). The rail stays, so the person can go anywhere.
export default function NotFound() {
  return (
    <>
      <PageHeader title="Page not found" description="This page does not exist, or it was removed." />
      <ButtonLink href="/overview" variant="primary">
        Go to Overview
      </ButtonLink>
    </>
  )
}
