'use client'

import { useEffect, useId, useRef, useState, type FormEvent } from 'react'
import Link from 'next/link'
import { useRouter } from 'next/navigation'
import { Button, ButtonLink, PasswordField, TextField } from '@/components/ui'
import { ApiError, auth } from '@/lib/api'
import type { Providers, SignUpInput } from '@/lib/types'
import { AuthMessage } from './AuthMessage'
import {
  commonErrorMessage,
  isValidEmail,
  NAME_MAX_LENGTH,
  PASSWORD_MAX_BYTES,
  PASSWORD_MIN_BYTES,
  utf8Length,
} from './auth-errors'

type SignUpFormProps = {
  /** null when the server page could not load them: the form shows, and the server decides. */
  providers: Providers | null
}

type Field = 'name' | 'email' | 'password' | 'token'
type FieldErrors = Partial<Record<Field, string>>

// Top to bottom, which is the order focus moves to the first problem.
const FIELD_ORDER: Field[] = ['name', 'email', 'password', 'token']

const SIGNUP_CLOSED = 'Sign-up is closed. Ask an admin to create your account.'
const TOKEN_REQUIRED =
  'Enter the setup token. It is printed in the backend log on first start, or set as SETUP_TOKEN.'
// The backend gives this answer whether or not the email is registered, so the
// form must not turn it into "this email already exists". Used when the reply
// carries no message of its own.
const ACCOUNT_NOT_CREATED = 'Could not create the account. If you already have one, sign in instead.'
const INVALID_NAME = 'Enter your name, up to 100 characters.'
const SETUP_CLOSED =
  'The setup token is no longer accepted because the first account already exists. Ask an admin to create your account.'

export function SignUpForm({ providers }: SignUpFormProps) {
  const router = useRouter()
  const nameRef = useRef<HTMLInputElement>(null)
  const emailRef = useRef<HTMLInputElement>(null)
  const passwordRef = useRef<HTMLInputElement>(null)
  const tokenRef = useRef<HTMLInputElement>(null)
  const [name, setName] = useState('')
  const [email, setEmail] = useState('')
  const [password, setPassword] = useState('')
  const [token, setToken] = useState('')
  // Set when the server asks for a token the form did not know it needed.
  const [tokenRequired, setTokenRequired] = useState(false)
  const [fieldErrors, setFieldErrors] = useState<FieldErrors>({})
  const [formError, setFormError] = useState<string | null>(null)
  // True while the form-level error is the account_exists one: it carries a
  // link to sign in and is tied to the email field, where focus returns.
  const [accountExists, setAccountExists] = useState(false)
  const alertId = useId()
  const [pending, setPending] = useState(false)

  // Focus is requested by the handler and applied after the render, because
  // the field to focus (the setup token) may only exist after that render.
  const focusRequest = useRef<Field | null>(null)
  useEffect(() => {
    const field = focusRequest.current
    if (!field) return
    focusRequest.current = null
    const inputs = { name: nameRef, email: emailRef, password: passwordRef, token: tokenRef }
    inputs[field].current?.focus()
  })

  const showToken = providers?.needs_setup === true || tokenRequired

  if (providers && !providers.needs_setup && !providers.signup_open) {
    return (
      <div className="flex flex-col items-start gap-5">
        <AuthMessage tone="notice">{SIGNUP_CLOSED}</AuthMessage>
        <ButtonLink href="/sign-in" variant="secondary">
          Back to sign in
        </ButtonLink>
      </div>
    )
  }

  function fail(errors: FieldErrors, form: string | null = null) {
    setFieldErrors(errors)
    setFormError(form)
    focusRequest.current = FIELD_ORDER.find((field) => errors[field]) ?? null
  }

  function validate(): FieldErrors {
    const errors: FieldErrors = {}
    if (!name.trim()) errors.name = 'Enter your name.'
    else if ([...name.trim()].length > NAME_MAX_LENGTH) errors.name = `Use ${NAME_MAX_LENGTH} characters or fewer.`

    if (!email.trim()) errors.email = 'Enter your email.'
    else if (!isValidEmail(email.trim())) errors.email = 'Enter a valid email address.'

    const bytes = utf8Length(password)
    if (!password) errors.password = 'Enter a password.'
    else if (bytes < PASSWORD_MIN_BYTES) errors.password = `Use at least ${PASSWORD_MIN_BYTES} characters.`
    else if (bytes > PASSWORD_MAX_BYTES) {
      errors.password = `Use ${PASSWORD_MAX_BYTES} bytes or fewer. Accented and non-Latin characters count as more than one.`
    }

    if (showToken && !token.trim()) errors.token = 'Enter the setup token.'
    return errors
  }

  function describe(error: unknown): { errors: FieldErrors; form: string | null; accountExists?: true } {
    const shared = commonErrorMessage(error)
    if (shared) return { errors: {}, form: shared }
    const { code, message } = error as ApiError
    switch (code) {
      case 'account_exists':
        return { errors: {}, form: message.trim() || ACCOUNT_NOT_CREATED, accountExists: true }
      // One code, three different situations (no token configured, none
      // entered, a wrong one). The server's message says which, so it wins;
      // the canned line is only for a reply that carries no message.
      case 'setup_token_required':
        return { errors: { token: message.trim() || TOKEN_REQUIRED }, form: null }
      case 'setup_closed':
        return { errors: {}, form: SETUP_CLOSED }
      case 'signup_closed':
        return { errors: {}, form: SIGNUP_CLOSED }
      case 'invalid_name':
        return { errors: { name: message.trim() || INVALID_NAME }, form: null }
      case 'weak_password':
        return { errors: { password: message }, form: null }
      case 'invalid_email':
        return { errors: { email: message }, form: null }
      default:
        return { errors: {}, form: message }
    }
  }

  async function onSubmit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    if (pending) return

    const problems = validate()
    if (Object.keys(problems).length > 0) {
      fail(problems)
      return
    }

    // setup_token is left out entirely when there is no such field.
    const input: SignUpInput = { name: name.trim(), email: email.trim(), password }
    if (showToken) input.setup_token = token.trim()

    setFieldErrors({})
    setFormError(null)
    setAccountExists(false)
    setPending(true)
    try {
      await auth.signup(input)
    } catch (error) {
      setPending(false)
      const { errors, form, accountExists: exists } = describe(error)
      if (errors.token) setTokenRequired(true)
      setAccountExists(exists === true)
      fail(errors, form)
      // A form-level error has no field of its own: go back to the top, except
      // for account_exists, where the email is the likely thing to change.
      if (form) focusRequest.current = exists ? 'email' : 'name'
      return
    }
    router.replace('/overview')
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
            {accountExists && (
              <>
                {' '}
                <Link href="/sign-in" className="font-medium underline underline-offset-4 hover:text-accent">
                  Sign in
                </Link>
              </>
            )}
          </AuthMessage>
        )}
        <TextField
          ref={nameRef}
          label="Name"
          name="name"
          autoComplete="name"
          value={name}
          onChange={(event) => setName(event.target.value)}
          error={fieldErrors.name}
        />
        <TextField
          ref={emailRef}
          label="Email"
          type="email"
          name="email"
          autoComplete="email"
          autoCapitalize="none"
          spellCheck={false}
          aria-describedby={accountExists && formError ? alertId : undefined}
          value={email}
          onChange={(event) => setEmail(event.target.value)}
          error={fieldErrors.email}
        />
        <PasswordField
          ref={passwordRef}
          label="Password"
          name="password"
          autoComplete="new-password"
          hint="At least 10 characters"
          value={password}
          onChange={(event) => setPassword(event.target.value)}
          error={fieldErrors.password}
        />
        {showToken && (
          <TextField
            ref={tokenRef}
            label="Setup token"
            name="setup_token"
            autoComplete="off"
            autoCapitalize="none"
            spellCheck={false}
            hint={
              <>
                Printed in the backend log on first start, or set as <code>SETUP_TOKEN</code>. Whoever creates the
                first account becomes the admin.
              </>
            }
            value={token}
            onChange={(event) => setToken(event.target.value)}
            error={fieldErrors.token}
          />
        )}
        <Button type="submit" variant="primary" loading={pending} className="w-full">
          Create account
        </Button>
      </form>

      <p className="text-sm text-muted">
        Already have an account?{' '}
        <Link href="/sign-in" className="font-medium text-text underline underline-offset-4 hover:text-accent">
          Sign in
        </Link>
      </p>
    </div>
  )
}
