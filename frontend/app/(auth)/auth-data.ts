// What the sign-in and sign-up pages ask the backend before they render.
// Neither question may take the page down: with the backend unreachable a
// person still gets the form, and the form says what is wrong.

import { getMe, getProviders } from '@/lib/api-server'
import type { Providers, User } from '@/lib/types'

// getMe() already maps 401 to null. Any other failure (backend down, 500)
// also leaves the visitor on the form, which is the only place to retry from.
export async function signedInUser(): Promise<User | null> {
  try {
    return await getMe()
  } catch {
    return null
  }
}

// null means "could not find out": the forms then disable the provider
// buttons and show a notice instead of guessing.
export async function loadProviders(): Promise<Providers | null> {
  try {
    return await getProviders()
  } catch {
    return null
  }
}
