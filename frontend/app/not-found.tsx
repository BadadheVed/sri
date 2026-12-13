import type { Metadata } from 'next'
import { ButtonLink, Logo } from '@/components/ui'

export const metadata: Metadata = { title: 'Page not found' }

// Any address that matches no page. It sits inside the root layout, so it takes
// the saved theme. Signed-in people get the shell version from app/(app)/not-found.tsx.
export default function NotFound() {
  return (
    <main id="main" className="mx-auto flex min-h-dvh max-w-md flex-col justify-center gap-8 px-4 py-10">
      <Logo />
      <div className="flex flex-col items-start gap-4">
        <h1 className="font-display text-3xl font-semibold tracking-[-0.02em]">Page not found</h1>
        <p className="text-muted">This page does not exist or has moved. Check the address, or start from the home page.</p>
        <ButtonLink href="/" variant="primary">
          Go to the home page
        </ButtonLink>
      </div>
    </main>
  )
}
