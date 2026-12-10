// How the three settings screens word a failed save, so the same failure reads
// the same everywhere.

import { failureMessage } from '@/components/auth/auth-errors'
import { ApiError } from '@/lib/api'

export const CREDENTIALS_OFF_MESSAGE =
  'Credential storage is off. Set SETTINGS_ENCRYPTION_KEY on the backend to keep keys here. Keys already provided through the server environment keep working.'

export const SERVER_SAVE_FAILED = "The server couldn't save this. Try again."

// Codes the screen maps onto a field are handled by the caller first; this is
// the text for everything else.
export function settingsErrorMessage(error: unknown): string {
  if (error instanceof ApiError) {
    if (error.code === 'credentials_disabled') return CREDENTIALS_OFF_MESSAGE
    if (error.status === 403) return 'Only admins can change settings.'
    if (error.status === 401) return 'Your session has ended. Sign in again, then repeat the change.'
    // A gateway error is the backend being down, which the shared wording covers.
    if (error.status >= 500 && ![502, 503, 504].includes(error.status)) return SERVER_SAVE_FAILED
  }
  return failureMessage(error)
}
