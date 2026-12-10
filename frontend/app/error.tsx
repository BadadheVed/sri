'use client'

import { ErrorView } from '@/components/error/ErrorView'
import { Logo } from '@/components/ui'

// Errors on the public pages (landing, sign-in, sign-up). Inside the shell,
// app/(app)/error.tsx keeps the rail around the message instead.
export default function Error({
  error,
  unstable_retry,
}: {
  error: Error & { digest?: string }
  unstable_retry: () => void
}) {
  return (
    <main id="main" className="mx-auto flex min-h-dvh max-w-md flex-col justify-center gap-8 px-4 py-10">
      <Logo />
      <ErrorView onRetry={unstable_retry} digest={error.digest} />
    </main>
  )
}
