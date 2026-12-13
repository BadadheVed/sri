import { render, screen, within } from '@testing-library/react'
import '@testing-library/jest-dom'
import AuthLayout from '@/app/(auth)/layout'
import SignInPage, { metadata as signInMetadata } from '@/app/(auth)/sign-in/page'
import SignUpPage, { metadata as signUpMetadata } from '@/app/(auth)/sign-up/page'
import { ApiError } from '@/lib/api'
import { getMe, getProviders } from '@/lib/api-server'
import type { Providers, User } from '@/lib/types'

// Next's redirect() throws to stop rendering; do the same so a test sees the target.
class Redirect extends Error {
  constructor(readonly to: string) {
    super(`NEXT_REDIRECT ${to}`)
  }
}

jest.mock('next/navigation', () => ({
  redirect: (to: string) => {
    throw new Redirect(to)
  },
  useRouter: () => ({ replace: jest.fn(), refresh: jest.fn(), push: jest.fn() }),
}))
jest.mock('@/lib/api-server', () => ({ getMe: jest.fn(), getProviders: jest.fn() }))

const me = getMe as jest.MockedFunction<typeof getMe>
const providersCall = getProviders as jest.MockedFunction<typeof getProviders>

const user: User = { id: 'u1', email: 'a@example.com', name: 'Ada', role: 'viewer' }
const providers: Providers = { password: true, github: true, google: false, signup_open: true, needs_setup: false }

const BACKEND_NOTICE = 'SAGE could not reach its backend. Check that it is running, then reload this page.'

type Search = Record<string, string | string[] | undefined>
const search = (value: Search = {}) => ({ searchParams: Promise.resolve(value) })

async function redirectTarget(render: () => Promise<unknown>): Promise<string | null> {
  try {
    await render()
  } catch (error) {
    if (error instanceof Redirect) return error.to
    throw error
  }
  return null
}

beforeEach(() => {
  jest.resetAllMocks()
  me.mockResolvedValue(null)
  providersCall.mockResolvedValue(providers)
})

describe('AuthLayout', () => {
  test('starts with a skip link to the main region', () => {
    render(<AuthLayout>form</AuthLayout>)
    const link = screen.getByRole('link', { name: 'Skip to content' })
    expect(link).toHaveAttribute('href', '#main')
    expect(screen.getByRole('main')).toHaveAttribute('id', 'main')
    expect(screen.getByRole('main')).toHaveAttribute('tabindex', '-1')
    // First in the document, so first in the tab order.
    expect(document.body.querySelector('a, button')).toBe(link)
  })

  test('links the logo home, offers the theme toggle and shows the recorded heal beside the form', () => {
    render(<AuthLayout>form goes here</AuthLayout>)
    expect(screen.getByRole('link', { name: 'SAGE home' })).toHaveAttribute('href', '/')
    expect(screen.getByRole('radiogroup', { name: 'Theme' })).toBeInTheDocument()
    expect(screen.getByRole('main')).toHaveTextContent('form goes here')

    const panel = screen.getByRole('complementary')
    const rows = within(within(panel).getByRole('list', { name: 'Recorded self-heal timeline' })).getAllByRole('listitem')
    expect(rows).toHaveLength(5)
    expect(
      within(panel).getByText(
        'The recorded heal above ran with these exact controls: mode, permissions and a hard safety floor.',
      ),
    ).toBeInTheDocument()
  })

  test('the side panel does not animate: the landing hero is the only reveal', () => {
    const { container } = render(<AuthLayout>x</AuthLayout>)
    expect(container.querySelector('style')).toBeNull()
    expect(container.querySelector('.sage-heal-row')).toBeNull()
  })
})

describe('sign-in page', () => {
  test('is titled Sign in', () => {
    expect(signInMetadata.title).toBe('Sign in')
  })

  test('shows the heading and the form to a signed-out visitor, with the providers it was given', async () => {
    render(await SignInPage(search()))
    expect(screen.getByRole('heading', { level: 1, name: 'Sign in' })).toBeInTheDocument()
    expect(screen.getByLabelText('Email')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Continue with GitHub' })).not.toHaveAttribute('aria-disabled')
    expect(screen.getByRole('button', { name: 'Continue with Google' })).toHaveAttribute('aria-disabled', 'true')
    expect(screen.queryByText(BACKEND_NOTICE)).not.toBeInTheDocument()
  })

  test('sends a signed-in visitor to their next path', async () => {
    me.mockResolvedValue(user)
    expect(await redirectTarget(async () => SignInPage(search({ next: '/clusters?x=1' })))).toBe('/clusters?x=1')
  })

  test.each([
    ['no next', {}],
    ['an offsite next', { next: 'https://evil.com' }],
    ['a protocol-relative next', { next: '//evil.com' }],
    ['a repeated next', { next: ['/overview', '/settings'] }],
  ])('sends a signed-in visitor to /overview for %s', async (_label, params: Search) => {
    me.mockResolvedValue(user)
    expect(await redirectTarget(async () => SignInPage(search(params)))).toBe('/overview')
  })

  test('asks who the visitor is and which providers exist at the same time, not one after the other', async () => {
    let finishMe!: (value: User | null) => void
    me.mockReturnValue(new Promise<User | null>((resolve) => (finishMe = resolve)))
    const page = SignInPage(search())
    await Promise.resolve()
    await Promise.resolve()
    expect(me).toHaveBeenCalledTimes(1)
    expect(providersCall).toHaveBeenCalledTimes(1)
    finishMe(null)
    await page
  })

  test('a signed-in visitor is still redirected when the providers call fails', async () => {
    me.mockResolvedValue(user)
    providersCall.mockRejectedValue(new ApiError(502, 'backend_unreachable', 'down'))
    expect(await redirectTarget(async () => SignInPage(search()))).toBe('/overview')
  })

  test('renders the form with a notice and disabled provider buttons when the providers cannot be loaded', async () => {
    providersCall.mockRejectedValue(new ApiError(502, 'backend_unreachable', 'down'))
    render(await SignInPage(search()))
    expect(screen.getByText(BACKEND_NOTICE)).toBeInTheDocument()
    expect(screen.getByLabelText('Email')).toBeEnabled()
    expect(screen.getByRole('button', { name: 'Continue with GitHub' })).toHaveAttribute('aria-disabled', 'true')
  })

  test('treats a failing session check as signed out instead of showing an error page', async () => {
    me.mockRejectedValue(new ApiError(502, 'backend_unreachable', 'down'))
    providersCall.mockRejectedValue(new ApiError(502, 'backend_unreachable', 'down'))
    render(await SignInPage(search({ next: '/clusters' })))
    expect(screen.getByRole('heading', { level: 1, name: 'Sign in' })).toBeInTheDocument()
    expect(screen.getByText(BACKEND_NOTICE)).toBeInTheDocument()
  })
})

describe('sign-up page', () => {
  test('is titled Create account', () => {
    expect(signUpMetadata.title).toBe('Create account')
  })

  test('asks who the visitor is and which providers exist at the same time, not one after the other', async () => {
    let finishMe!: (value: User | null) => void
    me.mockReturnValue(new Promise<User | null>((resolve) => (finishMe = resolve)))
    const page = SignUpPage()
    await Promise.resolve()
    await Promise.resolve()
    expect(me).toHaveBeenCalledTimes(1)
    expect(providersCall).toHaveBeenCalledTimes(1)
    finishMe(null)
    await page
  })

  test('shows the heading and the form to a signed-out visitor', async () => {
    render(await SignUpPage())
    expect(screen.getByRole('heading', { level: 1, name: 'Create your account' })).toBeInTheDocument()
    expect(screen.getByLabelText('Name')).toBeInTheDocument()
    expect(screen.queryByLabelText('Setup token')).not.toBeInTheDocument()
  })

  test('asks for the setup token on first start', async () => {
    providersCall.mockResolvedValue({ ...providers, needs_setup: true, signup_open: false })
    render(await SignUpPage())
    expect(screen.getByLabelText('Setup token')).toBeInTheDocument()
  })

  test('shows the closed notice when sign-up is closed', async () => {
    providersCall.mockResolvedValue({ ...providers, signup_open: false })
    render(await SignUpPage())
    expect(screen.getByText('Sign-up is closed. Ask an admin to create your account.')).toBeInTheDocument()
    expect(screen.queryByLabelText('Email')).not.toBeInTheDocument()
  })

  test('sends a signed-in visitor to the overview', async () => {
    me.mockResolvedValue(user)
    expect(await redirectTarget(async () => SignUpPage())).toBe('/overview')
  })

  test('renders the form with a notice when the providers cannot be loaded', async () => {
    providersCall.mockRejectedValue(new ApiError(502, 'backend_unreachable', 'down'))
    render(await SignUpPage())
    expect(screen.getByText(BACKEND_NOTICE)).toBeInTheDocument()
    expect(screen.getByLabelText('Email')).toBeEnabled()
  })

  test('treats a failing session check as signed out', async () => {
    me.mockRejectedValue(new ApiError(500, 'internal', 'boom'))
    render(await SignUpPage())
    expect(screen.getByRole('heading', { level: 1, name: 'Create your account' })).toBeInTheDocument()
  })
})
