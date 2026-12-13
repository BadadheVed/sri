import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import '@testing-library/jest-dom'
import { UserMenu } from '@/components/shell/UserMenu'
import { ApiError, auth } from '@/lib/api'
import type { User } from '@/lib/types'
import { admin, Shell, viewer } from './shell-fixtures'

const mockRouter = { replace: jest.fn(), refresh: jest.fn(), push: jest.fn() }

jest.mock('next/navigation', () => ({
  useRouter: () => mockRouter,
  useSearchParams: () => new URLSearchParams(),
}))
// Real ApiError (the menu branches on instanceof), fake network call.
jest.mock('@/lib/api', () => ({
  ...jest.requireActual('@/lib/api'),
  auth: { logout: jest.fn() },
}))

const logout = auth.logout as jest.MockedFunction<typeof auth.logout>

function setup(me: User = admin) {
  const events = userEvent.setup()
  render(
    <Shell me={me}>
      <UserMenu />
    </Shell>,
  )
  return events
}

const signOut = () => screen.getByRole('button', { name: 'Sign out' })

beforeEach(() => {
  jest.resetAllMocks()
  logout.mockResolvedValue(undefined)
})

describe('UserMenu', () => {
  test('shows the name, the email and the theme toggle', () => {
    setup()
    expect(screen.getByText('Ada Lovelace')).toBeInTheDocument()
    expect(screen.getByText('ada@example.com')).toBeInTheDocument()
    expect(screen.getByRole('radiogroup', { name: 'Theme' })).toBeInTheDocument()
  })

  test('an admin gets an Admin chip', () => {
    setup(admin)
    expect(screen.getByText('Admin')).toHaveAttribute('data-tone')
    expect(screen.queryByText('Viewer')).not.toBeInTheDocument()
  })

  test('a viewer gets a Viewer chip', () => {
    setup(viewer)
    expect(screen.getByText('Viewer')).toHaveAttribute('data-tone')
    expect(screen.queryByText('Admin')).not.toBeInTheDocument()
  })

  test('Sign out is a plain button, not a submit', () => {
    setup()
    expect(signOut()).toHaveAttribute('type', 'button')
  })

  describe('signing out', () => {
    test('calls the API, then goes to /sign-in and refreshes so server data is dropped', async () => {
      const order: string[] = []
      logout.mockImplementation(async () => {
        order.push('logout')
      })
      mockRouter.replace.mockImplementation(() => order.push('replace'))
      mockRouter.refresh.mockImplementation(() => order.push('refresh'))

      const events = setup()
      await events.click(signOut())

      await waitFor(() => expect(mockRouter.replace).toHaveBeenCalledWith('/sign-in'))
      expect(logout).toHaveBeenCalledTimes(1)
      expect(mockRouter.refresh).toHaveBeenCalledTimes(1)
      expect(order).toEqual(['logout', 'replace', 'refresh'])
      expect(screen.queryByRole('alert')).not.toBeInTheDocument()
    })

    test('stays busy and ignores a second click while the request is out and after it succeeds', async () => {
      let finish!: () => void
      logout.mockReturnValue(new Promise<void>((resolve) => (finish = resolve)))

      const events = setup()
      await events.click(signOut())
      expect(signOut()).toBeDisabled()
      expect(signOut()).toHaveAttribute('aria-busy', 'true')
      await events.click(signOut())
      expect(logout).toHaveBeenCalledTimes(1)

      finish()
      await waitFor(() => expect(mockRouter.replace).toHaveBeenCalledWith('/sign-in'))
      expect(signOut()).toBeDisabled()
    })

    test('a 401 from logout means the session was already over: it counts as signed out', async () => {
      logout.mockRejectedValue(new ApiError(401, 'unauthorized', 'Sign in'))

      const events = setup()
      await events.click(signOut())

      await waitFor(() => expect(mockRouter.replace).toHaveBeenCalledWith('/sign-in'))
      expect(mockRouter.refresh).toHaveBeenCalledTimes(1)
      expect(screen.queryByRole('alert')).not.toBeInTheDocument()
    })

    test('a failure keeps the person on the page and says what happened', async () => {
      logout.mockRejectedValue(new ApiError(502, 'backend_unreachable', 'proxy text'))

      const events = setup()
      await events.click(signOut())

      expect(await screen.findByRole('alert')).toHaveTextContent(
        'Could not sign out. SAGE could not reach its backend. Check that it is running and try again.',
      )
      expect(mockRouter.replace).not.toHaveBeenCalled()
      expect(mockRouter.refresh).not.toHaveBeenCalled()
      expect(signOut()).toBeEnabled()
      expect(signOut()).not.toHaveAttribute('aria-busy')
    })

    test('an error the backend explained is shown with its own message', async () => {
      logout.mockRejectedValue(new ApiError(403, 'forbidden_origin', 'The request origin is not allowed.'))

      const events = setup()
      await events.click(signOut())

      expect(await screen.findByRole('alert')).toHaveTextContent(
        'Could not sign out. The request origin is not allowed.',
      )
    })

    test('a thrown network error reads as an unreachable backend', async () => {
      logout.mockRejectedValue(new TypeError('Failed to fetch'))

      const events = setup()
      await events.click(signOut())

      expect(await screen.findByRole('alert')).toHaveTextContent('SAGE could not reach its backend.')
    })

    test('the alert goes away when the next attempt starts, and a retry can succeed', async () => {
      logout.mockRejectedValueOnce(new ApiError(500, 'internal', 'boom'))

      const events = setup()
      await events.click(signOut())
      expect(await screen.findByRole('alert')).toBeInTheDocument()

      await events.click(signOut())
      await waitFor(() => expect(mockRouter.replace).toHaveBeenCalledWith('/sign-in'))
      expect(screen.queryByRole('alert')).not.toBeInTheDocument()
      expect(logout).toHaveBeenCalledTimes(2)
    })
  })
})
