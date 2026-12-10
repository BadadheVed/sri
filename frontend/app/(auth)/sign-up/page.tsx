import type { Metadata } from 'next'
import { redirect } from 'next/navigation'
import { SignUpForm } from '@/components/auth/SignUpForm'
import type { Providers } from '@/lib/types'
import { loadProviders, signedInUser } from '../auth-data'

export const metadata: Metadata = { title: 'Create account' }

function subtitle(providers: Providers | null): string | null {
  if (providers?.needs_setup) return 'This server has no accounts yet. Create the first one to set it up.'
  if (providers?.signup_open) return 'New accounts can view incidents and clusters but not change anything.'
  return null
}

export default async function SignUpPage() {
  // The two questions do not depend on each other, so they go out together.
  // Both helpers swallow their own failures, so neither rejects.
  const [user, providers] = await Promise.all([signedInUser(), loadProviders()])
  // redirect() works by throwing, so it stays out of any try block.
  if (user) redirect('/overview')

  const intro = subtitle(providers)

  return (
    <>
      <h1 className="font-display text-3xl font-semibold tracking-[-0.02em]">Create your account</h1>
      {intro && <p className="mt-2 text-muted">{intro}</p>}
      <div className="mt-8">
        <SignUpForm providers={providers} />
      </div>
    </>
  )
}
