import { AuthMessage } from '@/components/auth/AuthMessage'

// A plain anchor on purpose: a client-side link to the URL already shown would
// not fetch again, and a reload is what the person needs.
export function ClusterLoadError({ message, href }: { message: string; href: string }) {
  return (
    <AuthMessage tone="error" className="max-w-2xl">
      {message}{' '}
      <a href={href} className="font-medium underline underline-offset-4">
        Try again
      </a>
    </AuthMessage>
  )
}
