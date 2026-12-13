'use client'

import { useId, useRef, useState, type FormEvent } from 'react'
import Link from 'next/link'
import { useRouter } from 'next/navigation'
import { Button, PasswordField, TextField } from '@/components/ui'
import { ApiError, auth } from '@/lib/api'
import { safeNext } from '@/lib/safe-next'
import type { Providers } from '@/lib/types'
import { AuthMessage } from './AuthMessage'
import { failureMessage } from './auth-errors'
import { OAuthButtons } from './OAuthButtons'

type SignInFormProps = {
  /** The ?next= value from the address bar. Checked again here before it is used. */
  next?: string
  /** null when the server page could not load them. */
  providers: Providers | null
}

type FieldErrors = { email?: string; password?: string }

const WRONG_CREDENTIALS = 'Email or password is incorrect. Check both and try again.'

export function SignInForm({ next, providers }: SignInFormProps) {
  const router = useRouter()
  const alertId = useId()
  const emailRef = useRef<HTMLInputElement>(null)
  const passwordRef = useRef<HTMLInputElement>(null)
  const [email, setEmail] = useState('')
  const [password, setPassword] = useState('')
  const [fieldErrors, setFieldErrors] = useState<FieldErrors>({})
  const [formError, setFormError] = useState<string | null>(null)
  const [pending, setPending] = useState(false)

  async function onSubmit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    if (pending) return

    const problems: FieldErrors = {}
    if (!email.trim()) problems.email = 'Enter your email.'
    if (!password) problems.password = 'Enter your password.'
    setFormError(null)
    setFieldErrors(problems)
    if (problems.email || problems.password) {
      ;(problems.email ? emailRef : passwordRef).current?.focus()
      return
    }

    setPending(true)
    try {
      await auth.login({ email: email.trim(), password })
    } catch (error) {
      setPending(false)
      setFormError(
        error instanceof ApiError && error.status === 401
          ? WRONG_CREDENTIALS
          : failureMessage(error),
      )
      // Neither field is known to be the wrong one, so go back to the first.
      emailRef.current?.focus()
      return
    }
    // pending stays true: the page is about to change, and a second submit
    // would only start a second session.
    router.replace(safeNext(next) ?? '/overview')
    router.refresh()
  }

  return (
    <div className="flex flex-col gap-6">
      {providers === null && (
        <AuthMessage tone="notice">
          SAGE could not reach its backend. Check that it is running, then reload this page.
        </AuthMessage>
      )}

      <form noValidate onSubmit={onSubmit} className="flex flex-col gap-5">
        {formError && (
          <AuthMessage tone="error" id={alertId}>
            {formError}
          </AuthMessage>
        )}
        <TextField
          ref={emailRef}
          label="Email"
          type="email"
          name="email"
          autoComplete="email"
          autoCapitalize="none"
          spellCheck={false}
          // Focus goes to this field when the alert appears, so the field has to
          // carry the alert's text; the alert alone would not be read with it.
          aria-describedby={formError ? alertId : undefined}
          value={email}
          onChange={(event) => setEmail(event.target.value)}
          error={fieldErrors.email}
        />
        <PasswordField
          ref={passwordRef}
          label="Password"
          name="password"
          autoComplete="current-password"
          value={password}
          onChange={(event) => setPassword(event.target.value)}
          error={fieldErrors.password}
        />
        <Button type="submit" variant="primary" loading={pending} className="w-full">
          Sign in
        </Button>
      </form>

      <div className="flex items-center gap-3 text-sm text-muted" aria-hidden="true">
        <span className="h-px flex-1 bg-line" />
        or
        <span className="h-px flex-1 bg-line" />
      </div>

      <OAuthButtons providers={providers} next={next} />

      <p className="text-sm text-muted">
        New to SAGE?{' '}
        <Link href="/sign-up" className="font-medium text-text underline underline-offset-4 hover:text-accent">
          Create an account
        </Link>
      </p>
    </div>
  )
}
