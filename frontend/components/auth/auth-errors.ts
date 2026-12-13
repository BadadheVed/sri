// Wording and checks the sign-in and sign-up forms share, so the same failure
// reads the same on both. Messages say what happened and what to do next.

import { ApiError } from '@/lib/api'

export const BACKEND_UNREACHABLE = 'SAGE could not reach its backend. Check that it is running and try again.'
export const TOO_MANY_ATTEMPTS = 'Too many attempts. Wait a minute and try again.'
export const SERVER_FAILED = 'SAGE hit an error on the server. Try again, and check the backend log if it keeps happening.'

// The proxy answers 502 when the Go backend is down. A thrown fetch error, or a
// reply that is not JSON, is the same situation seen from the browser.
function isUnreachable(error: unknown): boolean {
  if (!(error instanceof ApiError)) return true
  return error.status === 502 || error.status === 503 || error.status === 504
}

// The failures that mean the same thing on every auth call. Returns null when
// the caller has to look at the error code itself.
export function commonErrorMessage(error: unknown): string | null {
  if (isUnreachable(error)) return BACKEND_UNREACHABLE
  if (error instanceof ApiError) {
    if (error.status === 429) return TOO_MANY_ATTEMPTS
    if (error.status >= 500) return SERVER_FAILED
  }
  return null
}

export const GENERIC_FAILURE = 'Something went wrong. Try again.'

// One line for any failed call, never an empty one. Callers that already
// handled their own error codes use it for the rest. A thrown value that is
// not an Error at all (a string, undefined) has nothing to say, so it gets the
// generic line instead of an empty alert.
export function failureMessage(error: unknown): string {
  if (!(error instanceof Error)) return GENERIC_FAILURE
  const shared = commonErrorMessage(error)
  if (shared) return shared
  return error.message.trim() || GENERIC_FAILURE
}

// The server limits passwords in bytes (bcrypt stops reading at 72), and a
// character outside ASCII takes more than one. TextEncoder is not available
// in every runtime these forms are tested in, so count the UTF-8 bytes by hand.
export function utf8Length(text: string): number {
  let bytes = 0
  for (const char of text) {
    const code = char.codePointAt(0) as number
    bytes += code < 0x80 ? 1 : code < 0x800 ? 2 : code < 0x10000 ? 3 : 4
  }
  return bytes
}

// Deliberately plain: it catches typos, and the server stays the judge.
const EMAIL = /^[^\s@]+@[^\s@]+\.[^\s@]+$/

export function isValidEmail(email: string): boolean {
  return email.length <= 254 && EMAIL.test(email)
}

export const PASSWORD_MIN_BYTES = 10
export const PASSWORD_MAX_BYTES = 72
export const NAME_MAX_LENGTH = 100
