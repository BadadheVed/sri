'use client'

import { ErrorView } from '@/components/error/ErrorView'

// Inside the shell: the rail stays, so the person can go elsewhere while this
// page recovers.
export default function Error({
  error,
  unstable_retry,
}: {
  error: Error & { digest?: string }
  unstable_retry: () => void
}) {
  return <ErrorView onRetry={unstable_retry} digest={error.digest} />
}
