import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import '@testing-library/jest-dom'
import { OAuthButtons } from '@/components/auth/OAuthButtons'
import { SignInForm } from '@/components/auth/SignInForm'
import { SignUpForm } from '@/components/auth/SignUpForm'
import { ApiError, auth } from '@/lib/api'
import { navigateTo } from '@/lib/navigate'
import type { Providers } from '@/lib/types'

const mockRouter = { replace: jest.fn(), refresh: jest.fn(), push: jest.fn() }

jest.mock('next/navigation', () => ({ useRouter: () => mockRouter }))
// Real ApiError (the forms branch on instanceof), fake network calls.
jest.mock('@/lib/api', () => ({
  ...jest.requireActual('@/lib/api'),
  auth: { login: jest.fn(), signup: jest.fn() },
}))
// jsdom does not allow replacing window.location, so navigation goes through
// a one-line helper that tests can replace.
jest.mock('@/lib/navigate', () => ({ navigateTo: jest.fn() }))

const login = auth.login as jest.MockedFunction<typeof auth.login>
const signup = auth.signup as jest.MockedFunction<typeof auth.signup>
const navigate = navigateTo as jest.MockedFunction<typeof navigateTo>

const user = { id: 'u1', email: 'a@example.com', name: 'Ada', role: 'admin' as const }

function providers(overrides: Partial<Providers> = {}): Providers {
  return { password: true, github: false, google: false, signup_open: true, needs_setup: false, ...overrides }
}

const UNREACHABLE = 'SAGE could not reach its backend. Check that it is running and try again.'
const BACKEND_NOTICE = 'SAGE could not reach its backend. Check that it is running, then reload this page.'

beforeEach(() => {
  jest.resetAllMocks()
})

describe('SignInForm', () => {
  function setup(props: Partial<React.ComponentProps<typeof SignInForm>> = {}) {
    const events = userEvent.setup()
    render(<SignInForm providers={providers()} {...props} />)
    return events
  }

  const emailField = () => screen.getByLabelText('Email')
  const passwordField = () => screen.getByLabelText('Password')
  const submit = () => screen.getByRole('button', { name: 'Sign in' })

  test('has labelled email and password fields, a submit button and a link to create an account', () => {
    setup()
    expect(emailField()).toHaveAttribute('autocomplete', 'email')
    expect(passwordField()).toHaveAttribute('autocomplete', 'current-password')
    expect(passwordField()).toHaveAttribute('type', 'password')
    expect(screen.getByRole('button', { name: 'Show password' })).toBeInTheDocument()
    expect(submit()).toHaveAttribute('type', 'submit')
    expect(screen.getByRole('link', { name: 'Create an account' })).toHaveAttribute('href', '/sign-up')
  })

  test('names empty fields, focuses the first one and sends nothing', async () => {
    const events = setup()
    await events.click(submit())
    expect(emailField()).toHaveAccessibleDescription('Enter your email.')
    expect(passwordField()).toHaveAccessibleDescription('Enter your password.')
    expect(emailField()).toHaveAttribute('aria-invalid', 'true')
    expect(emailField()).toHaveFocus()
    expect(login).not.toHaveBeenCalled()
  })

  test('focuses the password when only the password is missing', async () => {
    const events = setup()
    await events.type(emailField(), 'a@example.com')
    await events.click(submit())
    expect(passwordField()).toHaveFocus()
    expect(screen.queryByText('Enter your email.')).not.toBeInTheDocument()
  })

  test('treats a whitespace-only email as empty', async () => {
    const events = setup()
    await events.type(emailField(), '   ')
    await events.type(passwordField(), 'secret')
    await events.click(submit())
    expect(screen.getByText('Enter your email.')).toBeInTheDocument()
    expect(login).not.toHaveBeenCalled()
  })

  test('a wrong email or password shows one exact message in an alert, keeps the input and refocuses', async () => {
    login.mockRejectedValue(new ApiError(401, 'invalid_credentials', 'invalid credentials'))
    const events = setup()
    await events.type(emailField(), 'a@example.com')
    await events.type(passwordField(), 'wrong-password')
    await events.click(submit())

    const alert = await screen.findByRole('alert')
    expect(alert).toHaveTextContent('Email or password is incorrect. Check both and try again.')
    expect(emailField()).toHaveFocus()
    // Focus lands on the field, so the alert has to be part of what the field announces.
    expect(alert).toHaveAttribute('id')
    expect(emailField()).toHaveAttribute('aria-describedby', alert.id)
    expect(emailField()).toHaveAccessibleDescription('Email or password is incorrect. Check both and try again.')
    expect(passwordField()).toHaveValue('wrong-password')
    expect(submit()).toBeEnabled()
    expect(mockRouter.replace).not.toHaveBeenCalled()
  })

  test('the email field stops pointing at the alert once it is gone', async () => {
    login.mockRejectedValueOnce(new ApiError(401, 'invalid_credentials', 'x'))
    login.mockReturnValueOnce(new Promise(() => {}))
    const events = setup()
    await events.type(emailField(), 'a@example.com')
    await events.type(passwordField(), 'pw')
    await events.click(submit())
    await screen.findByRole('alert')
    await events.click(submit())
    expect(emailField()).not.toHaveAttribute('aria-describedby')
  })

  test('clears the previous error when the next attempt starts', async () => {
    login.mockRejectedValueOnce(new ApiError(401, 'invalid_credentials', 'x'))
    login.mockReturnValueOnce(new Promise(() => {}))
    const events = setup()
    await events.type(emailField(), 'a@example.com')
    await events.type(passwordField(), 'pw')
    await events.click(submit())
    await screen.findByRole('alert')
    await events.click(submit())
    expect(screen.queryByRole('alert')).not.toBeInTheDocument()
  })

  test.each([
    ['rate limiting', new ApiError(429, 'rate_limited', 'slow down'), 'Too many attempts. Wait a minute and try again.'],
    ['the proxy reporting an unreachable backend', new ApiError(502, 'backend_unreachable', 'x'), UNREACHABLE],
    ['a network failure in the browser', new TypeError('Failed to fetch'), UNREACHABLE],
    [
      'a server error',
      new ApiError(500, 'internal', 'boom'),
      'SAGE hit an error on the server. Try again, and check the backend log if it keeps happening.',
    ],
    ['a rejected request', new ApiError(403, 'origin_not_allowed', 'Origin is not allowed.'), 'Origin is not allowed.'],
  ])('maps %s to a message that says what to do', async (_label, error, message) => {
    login.mockRejectedValue(error)
    const events = setup()
    await events.type(emailField(), 'a@example.com')
    await events.type(passwordField(), 'pw')
    await events.click(submit())
    expect(await screen.findByRole('alert')).toHaveTextContent(message)
  })

  test('while the request runs the button is disabled and busy, and a second submit is ignored', async () => {
    login.mockReturnValue(new Promise(() => {}))
    const events = setup()
    await events.type(emailField(), 'a@example.com')
    await events.type(passwordField(), 'pw')
    await events.click(submit())

    await waitFor(() => expect(submit()).toBeDisabled())
    expect(submit()).toHaveAttribute('aria-busy', 'true')
    await events.type(passwordField(), '{Enter}')
    expect(login).toHaveBeenCalledTimes(1)
  })

  test('on success sends the trimmed email and goes to the sanitized next, then refreshes', async () => {
    login.mockResolvedValue({ user })
    const events = setup({ next: '/clusters?x=1' })
    await events.type(emailField(), '  a@example.com ')
    await events.type(passwordField(), ' keep spaces ')
    await events.click(submit())

    await waitFor(() => expect(mockRouter.replace).toHaveBeenCalledWith('/clusters?x=1'))
    expect(login).toHaveBeenCalledWith({ email: 'a@example.com', password: ' keep spaces ' })
    expect(mockRouter.refresh).toHaveBeenCalledTimes(1)
    expect(mockRouter.replace.mock.invocationCallOrder[0]).toBeLessThan(mockRouter.refresh.mock.invocationCallOrder[0])
    // The button stays busy while the page changes, so it cannot be submitted twice.
    expect(submit()).toBeDisabled()
  })

  test.each([
    ['no next', undefined],
    ['a protocol-relative next', '//evil.com'],
    ['an absolute next', 'https://evil.com/overview'],
    ['a javascript next', 'javascript:alert(1)'],
  ])('falls back to /overview for %s', async (_label, next) => {
    login.mockResolvedValue({ user })
    const events = setup({ next })
    await events.type(emailField(), 'a@example.com')
    await events.type(passwordField(), 'pw')
    await events.click(submit())
    await waitFor(() => expect(mockRouter.replace).toHaveBeenCalledWith('/overview'))
  })

  test('shows no backend notice when the providers are known', () => {
    setup()
    expect(screen.queryByText(BACKEND_NOTICE)).not.toBeInTheDocument()
  })

  test('still renders the form, with a notice and disabled provider buttons, when the backend was unreachable', () => {
    setup({ providers: null })
    expect(screen.getByText(BACKEND_NOTICE)).toBeInTheDocument()
    expect(emailField()).toBeEnabled()
    expect(screen.getByRole('button', { name: 'Continue with GitHub' })).toHaveAttribute('aria-disabled', 'true')
    expect(screen.getByRole('button', { name: 'Continue with Google' })).toHaveAttribute('aria-disabled', 'true')
  })

  test('hands the sanitized next to the provider buttons', async () => {
    const events = setup({ providers: providers({ github: true }), next: '/clusters?x=1' })
    await events.click(screen.getByRole('button', { name: 'Continue with GitHub' }))
    expect(navigate).toHaveBeenCalledWith('/api/auth/oauth/github/start?next=%2Fclusters%3Fx%3D1')
  })
})

describe('OAuthButtons', () => {
  test('are enabled only for providers the server has configured', () => {
    render(<OAuthButtons providers={providers({ github: true, google: false })} />)
    const github = screen.getByRole('button', { name: 'Continue with GitHub' })
    const google = screen.getByRole('button', { name: 'Continue with Google' })
    expect(github).not.toHaveAttribute('aria-disabled')
    expect(github).toHaveAttribute('type', 'button')
    expect(google).toHaveAttribute('aria-disabled', 'true')
    expect(google).toHaveAccessibleDescription('Not configured on this server')
    expect(github).not.toHaveAccessibleDescription('Not configured on this server')
  })

  test('both disabled stay visible, focusable and say why', () => {
    render(<OAuthButtons providers={providers()} />)
    for (const name of ['Continue with GitHub', 'Continue with Google']) {
      const button = screen.getByRole('button', { name })
      expect(button).toHaveAttribute('aria-disabled', 'true')
      expect(button).not.toBeDisabled()
      expect(button).toHaveAccessibleDescription('Not configured on this server')
    }
    expect(screen.getAllByText('Not configured on this server')).toHaveLength(2)
  })

  test('hides the marks from assistive technology', () => {
    render(<OAuthButtons providers={providers({ github: true, google: true })} />)
    for (const button of screen.getAllByRole('button')) {
      expect(button.querySelector('svg')).toHaveAttribute('aria-hidden', 'true')
    }
  })

  test('a click on an enabled button navigates the browser to the start URL', async () => {
    const events = userEvent.setup()
    render(<OAuthButtons providers={providers({ github: true, google: true })} />)
    await events.click(screen.getByRole('button', { name: 'Continue with GitHub' }))
    expect(navigate).toHaveBeenLastCalledWith('/api/auth/oauth/github/start')
    await events.click(screen.getByRole('button', { name: 'Continue with Google' }))
    expect(navigate).toHaveBeenLastCalledWith('/api/auth/oauth/google/start')
  })

  test('adds a safe next to the start URL and drops an unsafe one', async () => {
    const events = userEvent.setup()
    const { rerender } = render(<OAuthButtons providers={providers({ google: true })} next="/incidents/abc" />)
    await events.click(screen.getByRole('button', { name: 'Continue with Google' }))
    expect(navigate).toHaveBeenLastCalledWith('/api/auth/oauth/google/start?next=%2Fincidents%2Fabc')

    rerender(<OAuthButtons providers={providers({ google: true })} next="//evil.com" />)
    await events.click(screen.getByRole('button', { name: 'Continue with Google' }))
    expect(navigate).toHaveBeenLastCalledWith('/api/auth/oauth/google/start')
  })

  test('a click on a disabled button does nothing', async () => {
    const events = userEvent.setup()
    render(<OAuthButtons providers={providers()} />)
    await events.click(screen.getByRole('button', { name: 'Continue with GitHub' }))
    expect(navigate).not.toHaveBeenCalled()
  })

  test('are all disabled when the providers could not be loaded', () => {
    render(<OAuthButtons providers={null} />)
    for (const button of screen.getAllByRole('button')) {
      expect(button).toHaveAttribute('aria-disabled', 'true')
    }
  })
})

describe('SignUpForm', () => {
  function setup(p: Providers | null = providers()) {
    const events = userEvent.setup()
    render(<SignUpForm providers={p} />)
    return events
  }

  const nameField = () => screen.getByLabelText('Name')
  const emailField = () => screen.getByLabelText('Email')
  const passwordField = () => screen.getByLabelText('Password')
  const tokenField = () => screen.getByLabelText('Setup token')
  const submit = () => screen.getByRole('button', { name: 'Create account' })

  async function fill(
    events: ReturnType<typeof userEvent.setup>,
    values: { name?: string; email?: string; password?: string; token?: string } = {},
  ) {
    const { name = 'Ada Lovelace', email = 'ada@example.com', password = 'correct horse battery' } = values
    await events.type(nameField(), name)
    await events.type(emailField(), email)
    await events.type(passwordField(), password)
    if (values.token !== undefined) await events.type(tokenField(), values.token)
  }

  describe('which form it shows', () => {
    test('open sign-up: name, email and password, with the length hint, and no setup token', () => {
      setup(providers({ signup_open: true, needs_setup: false }))
      expect(nameField()).toHaveAttribute('autocomplete', 'name')
      expect(emailField()).toHaveAttribute('autocomplete', 'email')
      expect(passwordField()).toHaveAttribute('autocomplete', 'new-password')
      expect(passwordField()).toHaveAccessibleDescription('At least 10 characters')
      expect(screen.queryByLabelText('Setup token')).not.toBeInTheDocument()
      expect(screen.getByRole('link', { name: 'Sign in' })).toHaveAttribute('href', '/sign-in')
    })

    test('first start: asks for the setup token and explains where it comes from', () => {
      setup(providers({ needs_setup: true, signup_open: false }))
      expect(tokenField()).toBeInTheDocument()
      // The optional space is dom-accessibility-api putting one around the <code>; browsers add none.
      expect(tokenField()).toHaveAccessibleDescription(
        /^Printed in the backend log on first start, or set as SETUP_TOKEN ?\. Whoever creates the first account becomes the admin\.$/,
      )
      expect(screen.getByText('SETUP_TOKEN').tagName).toBe('CODE')
    })

    test('closed: shows the notice and a way back instead of the form', () => {
      setup(providers({ signup_open: false, needs_setup: false }))
      expect(screen.getByText('Sign-up is closed. Ask an admin to create your account.')).toBeInTheDocument()
      expect(screen.getByRole('link', { name: 'Back to sign in' })).toHaveAttribute('href', '/sign-in')
      expect(screen.queryByLabelText('Email')).not.toBeInTheDocument()
      expect(screen.queryByRole('button', { name: 'Create account' })).not.toBeInTheDocument()
    })

    test('backend unreachable: keeps the form, adds the notice, and has no setup token to ask for yet', () => {
      setup(null)
      expect(screen.getByText(BACKEND_NOTICE)).toBeInTheDocument()
      expect(emailField()).toBeEnabled()
      expect(screen.queryByLabelText('Setup token')).not.toBeInTheDocument()
    })
  })

  describe('client validation', () => {
    test('names every empty field and focuses the first', async () => {
      const events = setup(providers({ needs_setup: true }))
      await events.click(submit())
      expect(nameField()).toHaveAccessibleDescription('Enter your name.')
      expect(emailField()).toHaveAccessibleDescription('Enter your email.')
      expect(passwordField()).toHaveAccessibleDescription(
        'At least 10 characters Enter a password.',
      )
      expect(tokenField()).toHaveAccessibleDescription(/Enter the setup token\.$/)
      expect(nameField()).toHaveFocus()
      expect(signup).not.toHaveBeenCalled()
    })

    test('rejects an email that is not an address, and focuses it', async () => {
      const events = setup()
      await fill(events, { email: 'not-an-email' })
      await events.click(submit())
      expect(screen.getByText('Enter a valid email address.')).toBeInTheDocument()
      expect(emailField()).toHaveFocus()
      expect(signup).not.toHaveBeenCalled()
    })

    test('rejects a name over 100 characters', async () => {
      const events = setup()
      await fill(events, { name: 'n'.repeat(101) })
      await events.click(submit())
      expect(screen.getByText('Use 100 characters or fewer.')).toBeInTheDocument()
      expect(nameField()).toHaveFocus()
    })

    test('accepts a name of exactly 100 characters', async () => {
      signup.mockResolvedValue({ user })
      const events = setup()
      await fill(events, { name: 'n'.repeat(100) })
      await events.click(submit())
      await waitFor(() => expect(signup).toHaveBeenCalled())
    })

    test('rejects a password shorter than 10 characters', async () => {
      const events = setup()
      await fill(events, { password: '123456789' })
      await events.click(submit())
      expect(screen.getByText('Use at least 10 characters.')).toBeInTheDocument()
      expect(passwordField()).toHaveFocus()
    })

    test('accepts a password of exactly 10 characters', async () => {
      signup.mockResolvedValue({ user })
      const events = setup()
      await fill(events, { password: '1234567890' })
      await events.click(submit())
      await waitFor(() => expect(signup).toHaveBeenCalled())
    })

    test('measures the password in bytes: 36 two-byte characters fit, 37 do not', async () => {
      signup.mockResolvedValue({ user })
      const events = setup()
      await fill(events, { password: 'é'.repeat(37) })
      await events.click(submit())
      expect(screen.getByText(/^Use 72 bytes or fewer\./)).toBeInTheDocument()
      expect(signup).not.toHaveBeenCalled()

      await events.clear(passwordField())
      await events.type(passwordField(), 'é'.repeat(36))
      await events.click(submit())
      await waitFor(() => expect(signup).toHaveBeenCalled())
    })

    test('requires the setup token when the form asks for one', async () => {
      const events = setup(providers({ needs_setup: true }))
      await fill(events)
      await events.click(submit())
      expect(tokenField()).toHaveFocus()
      expect(signup).not.toHaveBeenCalled()
    })
  })

  describe('submitting', () => {
    test('sends trimmed details, with the setup token on first start, then goes to the overview', async () => {
      signup.mockResolvedValue({ user })
      const events = setup(providers({ needs_setup: true }))
      await fill(events, { name: ' Ada Lovelace ', email: ' ada@example.com ', token: ' tok-123 ' })
      await events.click(submit())

      await waitFor(() => expect(mockRouter.replace).toHaveBeenCalledWith('/overview'))
      expect(signup).toHaveBeenCalledWith({
        name: 'Ada Lovelace',
        email: 'ada@example.com',
        password: 'correct horse battery',
        setup_token: 'tok-123',
      })
    })

    test('does not send a setup_token key when there is no setup token field', async () => {
      signup.mockResolvedValue({ user })
      const events = setup()
      await fill(events)
      await events.click(submit())
      await waitFor(() => expect(mockRouter.replace).toHaveBeenCalledWith('/overview'))
      expect(signup.mock.calls[0][0]).toEqual({
        name: 'Ada Lovelace',
        email: 'ada@example.com',
        password: 'correct horse battery',
      })
      expect(signup.mock.calls[0][0]).not.toHaveProperty('setup_token')
    })

    test('is disabled and busy while the request runs, and ignores a second submit', async () => {
      signup.mockReturnValue(new Promise(() => {}))
      const events = setup()
      await fill(events)
      await events.click(submit())
      await waitFor(() => expect(submit()).toBeDisabled())
      expect(submit()).toHaveAttribute('aria-busy', 'true')
      await events.type(passwordField(), '{Enter}')
      expect(signup).toHaveBeenCalledTimes(1)
    })
  })

  describe('server errors', () => {
    async function submitWith(error: unknown, p: Providers | null = providers()) {
      signup.mockRejectedValue(error)
      const events = setup(p)
      await fill(events, p?.needs_setup ? { token: 'tok' } : {})
      await events.click(submit())
    }

    // The backend answers this the same way whether or not the email is
    // registered, so the page must not turn it into "this email already exists".
    const ACCOUNT_EXISTS =
      'Could not create the account. If you already have one, sign in instead.'

    test('409 account_exists: shows the server message verbatim with a link to sign in, and never says the email exists', async () => {
      await submitWith(new ApiError(409, 'account_exists', ACCOUNT_EXISTS))
      const alert = await screen.findByRole('alert')
      expect(alert).toHaveTextContent(ACCOUNT_EXISTS)
      expect(within(alert).getByRole('link', { name: 'Sign in' })).toHaveAttribute('href', '/sign-in')
      expect(document.body.textContent).not.toMatch(/already exists/i)
      expect(document.body.textContent).not.toMatch(/with this email/i)
      // Not pinned on the email field as if that value were the problem.
      expect(emailField()).not.toHaveAttribute('aria-invalid', 'true')
      // Focus returns to the email in case it was a typo, and the field announces the alert.
      await waitFor(() => expect(emailField()).toHaveFocus())
      expect(emailField()).toHaveAttribute('aria-describedby', alert.id)
    })

    test('409 account_exists with an empty message falls back to the same neutral sentence', async () => {
      await submitWith(new ApiError(409, 'account_exists', ''))
      const alert = await screen.findByRole('alert')
      expect(alert).toHaveTextContent(ACCOUNT_EXISTS)
      expect(within(alert).getByRole('link', { name: 'Sign in' })).toHaveAttribute('href', '/sign-in')
    })

    test('the account_exists alert and its link are gone on the next attempt', async () => {
      signup.mockRejectedValueOnce(new ApiError(409, 'account_exists', ACCOUNT_EXISTS))
      signup.mockReturnValueOnce(new Promise(() => {}))
      const events = setup()
      await fill(events)
      await events.click(submit())
      await screen.findByRole('alert')
      await events.click(submit())
      expect(screen.queryByRole('alert')).not.toBeInTheDocument()
      expect(emailField()).not.toHaveAttribute('aria-describedby')
    })

    // The three messages backend/internal/api/auth_handlers.go sends, all under one code.
    const SETUP_TOKEN_MESSAGES = [
      [
        'the server has no setup token',
        'This server has no setup token, so the first admin cannot be created. Set SETUP_TOKEN on the backend and restart it.',
      ],
      [
        'no token was entered',
        'Enter the setup token from your server configuration to create the first admin.',
      ],
      ['a wrong token was entered', 'That setup token does not match the one configured on the server.'],
    ] as const

    test.each(SETUP_TOKEN_MESSAGES)(
      '403 setup_token_required (%s): shows the server message verbatim on the token field, which appears if it was hidden',
      async (_case, message) => {
        await submitWith(new ApiError(403, 'setup_token_required', message))
        const field = await screen.findByLabelText('Setup token')
        expect(field).toHaveAccessibleDescription(expect.stringContaining(message))
        expect(field).toHaveAttribute('aria-invalid', 'true')
        await waitFor(() => expect(field).toHaveFocus())
        // Not replaced by a canned line that could contradict the server.
        expect(screen.queryByText(/Enter the setup token\. It is printed in the backend log/)).not.toBeInTheDocument()
      },
    )

    test.each(SETUP_TOKEN_MESSAGES)(
      '403 setup_token_required (%s) with the field already shown: same message on the same field',
      async (_case, message) => {
        await submitWith(new ApiError(403, 'setup_token_required', message), providers({ needs_setup: true }))
        await waitFor(() => expect(tokenField()).toHaveFocus())
        expect(tokenField()).toHaveAttribute('aria-invalid', 'true')
        expect(screen.getByText(message)).toBeInTheDocument()
        expect(screen.queryByText(/Enter the setup token\. It is printed in the backend log/)).not.toBeInTheDocument()
      },
    )

    test('403 setup_token_required with an empty message falls back to the canned instruction', async () => {
      await submitWith(new ApiError(403, 'setup_token_required', ''), providers({ needs_setup: true }))
      await waitFor(() => expect(tokenField()).toHaveFocus())
      expect(
        screen.getByText(
          'Enter the setup token. It is printed in the backend log on first start, or set as SETUP_TOKEN.',
        ),
      ).toBeInTheDocument()
    })

    test('invalid_name: shows the server message on the name field and focuses it', async () => {
      await submitWith(new ApiError(400, 'invalid_name', 'Enter your name, up to 100 characters.'))
      expect(nameField()).toHaveAccessibleDescription('Enter your name, up to 100 characters.')
      expect(nameField()).toHaveAttribute('aria-invalid', 'true')
      await waitFor(() => expect(nameField()).toHaveFocus())
    })

    test('403 setup_closed: names the setup token and what to do instead', async () => {
      await submitWith(new ApiError(403, 'setup_closed', 'setup closed'), providers({ needs_setup: true }))
      expect(await screen.findByRole('alert')).toHaveTextContent(
        'The setup token is no longer accepted because the first account already exists. Ask an admin to create your account.',
      )
    })

    test('403 signup_closed: says sign-up is closed', async () => {
      await submitWith(new ApiError(403, 'signup_closed', 'closed'))
      expect(await screen.findByRole('alert')).toHaveTextContent(
        'Sign-up is closed. Ask an admin to create your account.',
      )
    })

    test('429: asks the person to wait', async () => {
      await submitWith(new ApiError(429, 'rate_limited', 'x'))
      expect(await screen.findByRole('alert')).toHaveTextContent('Too many attempts. Wait a minute and try again.')
    })

    test('weak_password: shows the server message on the password field', async () => {
      await submitWith(new ApiError(400, 'weak_password', 'Password is too common. Pick another.'))
      expect(passwordField()).toHaveAccessibleDescription('At least 10 characters Password is too common. Pick another.')
      await waitFor(() => expect(passwordField()).toHaveFocus())
    })

    test('invalid_email: shows the server message on the email field', async () => {
      await submitWith(new ApiError(400, 'invalid_email', 'That address cannot receive mail.'))
      expect(emailField()).toHaveAccessibleDescription('That address cannot receive mail.')
      await waitFor(() => expect(emailField()).toHaveFocus())
    })

    test.each([
      ['a 502 from the proxy', new ApiError(502, 'backend_unreachable', 'x')],
      ['a network failure', new TypeError('Failed to fetch')],
    ])('%s: says the backend could not be reached', async (_label, error) => {
      await submitWith(error)
      expect(await screen.findByRole('alert')).toHaveTextContent(UNREACHABLE)
    })

    test('any other rejection shows the server message', async () => {
      await submitWith(new ApiError(400, 'invalid_request', 'The request body is not valid JSON.'))
      expect(await screen.findByRole('alert')).toHaveTextContent('The request body is not valid JSON.')
    })

    test('lets the person try again after an error', async () => {
      await submitWith(new ApiError(429, 'rate_limited', 'x'))
      await screen.findByRole('alert')
      expect(submit()).toBeEnabled()
      expect(mockRouter.replace).not.toHaveBeenCalled()
    })
  })
})
