'use client'

import { Bricolage_Grotesque, Public_Sans } from 'next/font/google'
import { ErrorView } from '@/components/error/ErrorView'
import { Logo } from '@/components/ui'
import { themeInitScript } from '@/lib/theme'
import './globals.css'

// Only for an error in the root layout itself, which this replaces, so it has
// to bring its own <html> and the theme. It skips the mono font, which it does not use.
const display = Bricolage_Grotesque({ variable: '--font-bricolage', subsets: ['latin'], display: 'swap' })
const sans = Public_Sans({ variable: '--font-public-sans', subsets: ['latin'], display: 'swap' })

export default function GlobalError({
  error,
  unstable_retry,
}: {
  error: Error & { digest?: string }
  unstable_retry: () => void
}) {
  return (
    <html lang="en" data-theme="dark" suppressHydrationWarning className={`${display.variable} ${sans.variable}`}>
      <head>
        <title>Something went wrong · SAGE</title>
        <script dangerouslySetInnerHTML={{ __html: themeInitScript }} />
      </head>
      <body>
        <main id="main" className="mx-auto flex min-h-dvh max-w-md flex-col justify-center gap-8 px-4 py-10">
          <Logo />
          <ErrorView onRetry={unstable_retry} digest={error.digest} />
        </main>
      </body>
    </html>
  )
}
