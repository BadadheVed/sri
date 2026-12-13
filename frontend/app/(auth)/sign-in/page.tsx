import type { Metadata } from 'next'
import { redirect } from 'next/navigation'
import { SignInForm } from '@/components/auth/SignInForm'
import { safeNext } from '@/lib/safe-next'
import { loadProviders, signedInUser } from '../auth-data'

export const metadata: Metadata = { title: 'Sign in' }

export default async function SignInPage({
  searchParams,
}: {
  searchParams: Promise<Record<string, string | string[] | undefined>>
}) {
  // A repeated ?next=a&next=b is an array; that is not something the app
  // links to, so it counts as no destination.
  const { next } = await searchParams
  const destination = safeNext(typeof next === 'string' ? next : undefined)

  // The two questions do not depend on each other, so they go out together.
  // Both helpers swallow their own failures, so neither rejects.
  const [user, providers] = await Promise.all([signedInUser(), loadProviders()])
  // redirect() works by throwing, so it stays out of any try block.
  if (user) redirect(destination ?? '/overview')

  return (
    <>
      <h1 className="font-display text-3xl font-semibold tracking-[-0.02em]">Sign in</h1>
      <p className="mt-2 mb-8 text-muted">Sign in to see incidents, clusters and settings.</p>
      <SignInForm next={destination ?? undefined} providers={providers} />
    </>
  )
}
