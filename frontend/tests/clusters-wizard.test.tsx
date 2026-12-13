import { act, render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import '@testing-library/jest-dom'
import { ConnectWizard } from '@/components/clusters/ConnectWizard'
import { HeartbeatCommand } from '@/components/clusters/HeartbeatCommand'
import { TokenReveal } from '@/components/clusters/TokenReveal'
import { ApiError, clusters as clustersApi } from '@/lib/api'
import type { Cluster } from '@/lib/types'
import { makeCluster } from './shell-fixtures'

const mockRouter = { replace: jest.fn(), refresh: jest.fn(), push: jest.fn() }
jest.mock('next/navigation', () => ({
  useRouter: () => mockRouter,
}))

jest.mock('@/lib/api', () => {
  const actual = jest.requireActual('@/lib/api')
  return { ...actual, clusters: { list: jest.fn(), get: jest.fn(), create: jest.fn(), rotateToken: jest.fn(), remove: jest.fn() } }
})
const api = jest.mocked(clustersApi)

const TOKEN = 'sage_agent_AbC123xyz'
const created: Cluster = makeCluster({ id: 'new-1', name: 'prod-eu', environment: 'production', status: 'pending' })

const WARNING = 'Shown once. SAGE stores only a hash. If you lose it, rotate the token from the cluster page.'

function setClipboard(value: unknown) {
  Object.defineProperty(navigator, 'clipboard', { value, configurable: true })
}

beforeEach(() => {
  jest.resetAllMocks()
  window.localStorage.clear()
  window.sessionStorage.clear()
})

describe('TokenReveal', () => {
  test('shows the token in monospace with the shown-once warning', () => {
    render(<TokenReveal token={TOKEN} />)
    expect(screen.getByText(TOKEN)).toHaveClass('font-mono')
    expect(screen.getByText(WARNING)).toBeInTheDocument()
  })

  test('copies the token and says so', async () => {
    const writeText = jest.fn().mockResolvedValue(undefined)
    const events = userEvent.setup()
    setClipboard({ writeText })
    render(<TokenReveal token={TOKEN} />)
    await events.click(screen.getByRole('button', { name: 'Copy token' }))
    expect(writeText).toHaveBeenCalledWith(TOKEN)
    expect(await screen.findByText('Copied.')).toBeInTheDocument()
  })

  test('without a clipboard it says to copy by hand and the token stays selectable', async () => {
    const events = userEvent.setup()
    setClipboard(undefined)
    render(<TokenReveal token={TOKEN} />)
    await events.click(screen.getByRole('button', { name: 'Copy token' }))
    expect(screen.getByText(/Your browser did not allow copying/)).toBeInTheDocument()
    expect(screen.getByText(TOKEN)).toHaveClass('select-all')
  })

  test('a clipboard that rejects gives the same fallback message, not a crash', async () => {
    const events = userEvent.setup()
    setClipboard({ writeText: jest.fn().mockRejectedValue(new Error('denied')) })
    render(<TokenReveal token={TOKEN} />)
    await events.click(screen.getByRole('button', { name: 'Copy token' }))
    expect(await screen.findByText(/Your browser did not allow copying/)).toBeInTheDocument()
  })

  test('the copy button is not a submit button', () => {
    render(
      <form>
        <TokenReveal token={TOKEN} />
      </form>,
    )
    expect(screen.getByRole('button', { name: 'Copy token' })).toHaveAttribute('type', 'button')
  })
})

describe('HeartbeatCommand', () => {
  test('puts the token and the editable backend address into the curl command', async () => {
    const events = userEvent.setup()
    render(<HeartbeatCommand token={TOKEN} />)
    const field = screen.getByRole('textbox', { name: 'SAGE backend address' })
    expect(field).toHaveValue('https://sage.example.com')
    expect(screen.getByText('Use the address where the SAGE backend is reachable from that cluster.')).toBeInTheDocument()

    expect(screen.getByLabelText('Heartbeat command')).toHaveTextContent(`"https://sage.example.com/api/agent/v1/heartbeat"`)
    expect(screen.getByLabelText('Heartbeat command')).toHaveTextContent(`Authorization: Bearer ${TOKEN}`)

    await events.clear(field)
    await events.type(field, 'https://sage.acme.test:8080/')
    // The command is re-created while the half-typed address is invalid, so look it up again.
    expect(screen.getByLabelText('Heartbeat command')).toHaveTextContent(`"https://sage.acme.test:8080/api/agent/v1/heartbeat"`)
  })

  test('warns, without blocking, when the address is not https://', async () => {
    const events = userEvent.setup()
    render(<HeartbeatCommand token={TOKEN} />)
    const field = screen.getByRole('textbox', { name: 'SAGE backend address' })
    await events.clear(field)
    await events.type(field, 'http://sage.local:8080')
    expect(screen.getByText(/not https:\/\/, so the agent token would travel unencrypted/)).toBeInTheDocument()
    expect(field).not.toHaveAttribute('aria-invalid')
    expect(screen.getByLabelText('Heartbeat command')).toHaveTextContent('"http://sage.local:8080/api/agent/v1/heartbeat"')
  })

  test.each(['-o/tmp/x', 'sage.example.com'])('rejects %j: no command is built and copying is not offered', async (value) => {
    const events = userEvent.setup()
    render(<HeartbeatCommand token={TOKEN} />)
    const field = screen.getByRole('textbox', { name: 'SAGE backend address' })
    await events.clear(field)
    await events.type(field, value)
    expect(field).toHaveAttribute('aria-invalid', 'true')
    expect(screen.getByRole('alert')).toBeInTheDocument()
    expect(screen.queryByLabelText('Heartbeat command')).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Copy command' })).not.toBeInTheDocument()
    expect(document.body).not.toHaveTextContent(`Bearer ${TOKEN}`)
  })

  test('says plainly that SAGE ships no cluster agent yet', () => {
    render(<HeartbeatCommand token={TOKEN} />)
    expect(
      screen.getByText(
        'SAGE does not ship a cluster agent yet. This command simulates one heartbeat so you can see the connection work; a real agent will send it on a schedule.',
      ),
    ).toBeInTheDocument()
  })
})

describe('ConnectWizard', () => {
  async function fillAndCreate(events: ReturnType<typeof userEvent.setup>, name = 'prod-eu') {
    await events.type(screen.getByRole('textbox', { name: 'Name' }), name)
    await events.click(screen.getByRole('button', { name: 'Create cluster' }))
  }

  test('a viewer gets a notice and a link back instead of the form', () => {
    render(<ConnectWizard isAdmin={false} />)
    expect(screen.getByText('Only admins can connect clusters.')).toBeInTheDocument()
    expect(screen.getByRole('link', { name: 'Back to clusters' })).toHaveAttribute('href', '/clusters')
    expect(screen.queryByRole('textbox')).not.toBeInTheDocument()
  })

  describe('step 1, details', () => {
    test('is an ordered stepper with Details current', () => {
      render(<ConnectWizard isAdmin />)
      const steps = within(screen.getByRole('list', { name: 'Steps' })).getAllByRole('listitem')
      expect(steps.map((item) => item.textContent)).toEqual(['Details', 'Install', 'Verify'])
      expect(screen.getByRole('list', { name: 'Steps' }).tagName).toBe('OL')
      expect(steps[0]).toHaveAttribute('aria-current', 'step')
      expect(steps[1]).not.toHaveAttribute('aria-current')
    })

    test('offers the three environments, lowercase values', () => {
      render(<ConnectWizard isAdmin />)
      const options = within(screen.getByRole('combobox', { name: 'Environment' })).getAllByRole('option')
      expect(options.map((o) => [o.textContent, (o as HTMLOptionElement).value])).toEqual([
        ['Production', 'production'],
        ['Staging', 'staging'],
        ['Development', 'development'],
      ])
    })

    test('checks the name before calling the server', async () => {
      const events = userEvent.setup()
      render(<ConnectWizard isAdmin />)
      await fillAndCreate(events, '-bad')
      expect(screen.getByText(/Start with a letter or digit/)).toBeInTheDocument()
      expect(screen.getByRole('textbox', { name: 'Name' })).toHaveAttribute('aria-invalid', 'true')
      expect(api.create).not.toHaveBeenCalled()
    })

    test('an empty name asks for one', async () => {
      const events = userEvent.setup()
      render(<ConnectWizard isAdmin />)
      await events.click(screen.getByRole('button', { name: 'Create cluster' }))
      expect(screen.getByText('Enter a name for the cluster.')).toBeInTheDocument()
    })

    test('creates with the chosen name and environment and refreshes the shell list', async () => {
      const events = userEvent.setup()
      api.create.mockResolvedValue({ cluster: created, agent_token: TOKEN })
      render(<ConnectWizard isAdmin />)
      await events.selectOptions(screen.getByRole('combobox', { name: 'Environment' }), 'staging')
      await fillAndCreate(events)
      expect(api.create).toHaveBeenCalledWith({ name: 'prod-eu', environment: 'staging' })
      expect(await screen.findByRole('heading', { name: 'Install the agent' })).toBeInTheDocument()
      expect(mockRouter.refresh).toHaveBeenCalledTimes(1)
    })

    test('409 explains how to recover when an earlier attempt already created the cluster', async () => {
      const events = userEvent.setup()
      api.create.mockRejectedValue(new ApiError(409, 'cluster_exists', 'exists'))
      render(<ConnectWizard isAdmin />)
      await fillAndCreate(events)
      expect(
        await screen.findByText(/If a previous attempt created this cluster, open it from the list and rotate its token\./),
      ).toBeInTheDocument()
    })

    test.each([' prod-eu', 'prod-eu '])('rejects the name %j with a message about the spaces, without calling the server', async (name) => {
      const events = userEvent.setup()
      render(<ConnectWizard isAdmin />)
      await fillAndCreate(events, name)
      expect(screen.getByText('Remove the spaces at the start and end of the name.')).toBeInTheDocument()
      expect(api.create).not.toHaveBeenCalled()
    })

    test('a thrown value that is not an Error still gives a non-empty alert', async () => {
      const events = userEvent.setup()
      api.create.mockRejectedValue('boom')
      render(<ConnectWizard isAdmin />)
      await fillAndCreate(events)
      const alert = await screen.findByRole('alert')
      expect(alert.textContent).toBeTruthy()
    })

    test('409 cluster_exists is a message on the name field', async () => {
      const events = userEvent.setup()
      api.create.mockRejectedValue(new ApiError(409, 'cluster_exists', 'A cluster with that name already exists. Choose a different name.'))
      render(<ConnectWizard isAdmin />)
      await fillAndCreate(events)
      const field = screen.getByRole('textbox', { name: 'Name' })
      expect(await screen.findByText(/^A cluster with this name already exists\./)).toBeInTheDocument()
      expect(field).toHaveAttribute('aria-invalid', 'true')
      expect(screen.queryByRole('heading', { name: 'Install the agent' })).not.toBeInTheDocument()
      expect(mockRouter.refresh).not.toHaveBeenCalled()
    })

    test('400 invalid_name shows the server message on the name field', async () => {
      const events = userEvent.setup()
      api.create.mockRejectedValue(new ApiError(400, 'invalid_name', 'Enter a name of 2 to 63 characters.'))
      render(<ConnectWizard isAdmin />)
      await fillAndCreate(events)
      expect(await screen.findByText('Enter a name of 2 to 63 characters.')).toBeInTheDocument()
    })

    test('400 invalid_environment shows on the environment field', async () => {
      const events = userEvent.setup()
      api.create.mockRejectedValue(new ApiError(400, 'invalid_environment', 'Choose an environment: production, staging or development.'))
      render(<ConnectWizard isAdmin />)
      await fillAndCreate(events)
      expect(await screen.findByText(/Choose an environment/)).toBeInTheDocument()
      expect(screen.getByRole('combobox', { name: 'Environment' })).toHaveAttribute('aria-invalid', 'true')
    })

    test.each([
      [new ApiError(403, 'forbidden', 'Admins only.'), 'Only admins can connect clusters.'],
      [new ApiError(401, 'unauthorized', 'No session.'), 'Your session ended. Sign in again, then connect the cluster.'],
      [new ApiError(502, 'unknown', 'Bad Gateway'), 'SAGE could not reach its backend. Check that it is running and try again.'],
      [new TypeError('Failed to fetch'), 'SAGE could not reach its backend. Check that it is running and try again.'],
      [new ApiError(500, 'internal', 'boom'), 'SAGE hit an error on the server. Try again, and check the backend log if it keeps happening.'],
    ])('other failures read as a form alert (%#)', async (error, message) => {
      const events = userEvent.setup()
      api.create.mockRejectedValue(error)
      render(<ConnectWizard isAdmin />)
      await fillAndCreate(events)
      expect(await screen.findByRole('alert')).toHaveTextContent(message)
      expect(screen.getByRole('button', { name: 'Create cluster' })).toBeEnabled()
    })

    test('the button is busy while the request is in flight', async () => {
      const events = userEvent.setup()
      api.create.mockReturnValue(new Promise(() => {}))
      render(<ConnectWizard isAdmin />)
      await fillAndCreate(events)
      expect(screen.getByRole('button', { name: 'Create cluster' })).toHaveAttribute('aria-busy', 'true')
    })
  })

  describe('step 2, install', () => {
    async function toInstall() {
      const events = userEvent.setup()
      api.create.mockResolvedValue({ cluster: created, agent_token: TOKEN })
      render(<ConnectWizard isAdmin />)
      await fillAndCreate(events)
      await screen.findByRole('heading', { name: 'Install the agent' })
      return events
    }

    test('shows the token once, the warning, the command and the honest agent note', async () => {
      await toInstall()
      expect(screen.getByText(TOKEN)).toBeInTheDocument()
      expect(screen.getByText(WARNING)).toBeInTheDocument()
      expect(screen.getByLabelText('Heartbeat command')).toHaveTextContent(`Bearer ${TOKEN}`)
      expect(screen.getByText(/SAGE does not ship a cluster agent yet/)).toBeInTheDocument()
      const steps = screen.getAllByRole('listitem').filter((li) => li.closest('ol[aria-label="Steps"]'))
      expect(steps[1]).toHaveAttribute('aria-current', 'step')
    })

    test('the token is on the page only, never in storage or the URL', async () => {
      await toInstall()
      expect(window.localStorage.length).toBe(0)
      expect(window.sessionStorage.length).toBe(0)
      expect(window.location.href).not.toContain(TOKEN)
      expect(document.title).not.toContain(TOKEN)
    })

    test('the token field is not part of step 1', () => {
      render(<ConnectWizard isAdmin />)
      expect(screen.queryByText('Copy token')).not.toBeInTheDocument()
      expect(screen.queryByText(/Bearer/)).not.toBeInTheDocument()
    })

    test('continuing clears the token from the page', async () => {
      const events = await toInstall()
      api.get.mockResolvedValue(created)
      await events.click(screen.getByRole('button', { name: 'Continue' }))
      expect(await screen.findByRole('heading', { name: 'Verify the connection' })).toBeInTheDocument()
      expect(document.body).not.toHaveTextContent(TOKEN)
      expect(screen.queryByLabelText('Heartbeat command')).not.toBeInTheDocument()
      expect(window.localStorage.length).toBe(0)
    })

    test('does not start polling before step 3', async () => {
      await toInstall()
      expect(api.get).not.toHaveBeenCalled()
    })
  })
})

describe('ConnectWizard step 3, verify', () => {
  beforeEach(() => jest.useFakeTimers())
  afterEach(() => jest.useRealTimers())

  async function toVerify() {
    const events = userEvent.setup({ advanceTimers: jest.advanceTimersByTime })
    api.create.mockResolvedValue({ cluster: created, agent_token: TOKEN })
    const view = render(<ConnectWizard isAdmin />)
    await events.type(screen.getByRole('textbox', { name: 'Name' }), 'prod-eu')
    await events.click(screen.getByRole('button', { name: 'Create cluster' }))
    await screen.findByRole('heading', { name: 'Install the agent' })
    await events.click(screen.getByRole('button', { name: 'Continue' }))
    await screen.findByRole('heading', { name: 'Verify the connection' })
    return { events, ...view }
  }

  // Lets the promise a poll awaits settle, then moves the clock.
  async function tick(ms: number) {
    await act(async () => {
      await jest.advanceTimersByTimeAsync(ms)
    })
  }

  test('waits for the first heartbeat in a polite live region, with the status in words', async () => {
    api.get.mockResolvedValue(created)
    await toVerify()
    await tick(0)
    const live = screen.getByText('Waiting for the first heartbeat').closest('[aria-live]')
    expect(live).toHaveAttribute('aria-live', 'polite')
    expect(within(live as HTMLElement).getByText('Waiting for agent')).toBeInTheDocument()
    expect(screen.getByRole('link', { name: 'Finish later' })).toHaveAttribute('href', '/clusters/new-1')
  })

  test('asks the server for this cluster now and then every 3 seconds', async () => {
    api.get.mockResolvedValue(created)
    await toVerify()
    await tick(0)
    expect(api.get).toHaveBeenCalledTimes(1)
    expect(api.get).toHaveBeenCalledWith('new-1')
    await tick(2900)
    expect(api.get).toHaveBeenCalledTimes(1)
    await tick(100)
    expect(api.get).toHaveBeenCalledTimes(2)
    await tick(3000)
    expect(api.get).toHaveBeenCalledTimes(3)
  })

  test('says Connected, links to the cluster and stops polling once the heartbeat arrives', async () => {
    api.get.mockResolvedValueOnce(created).mockResolvedValue({ ...created, status: 'connected' })
    await toVerify()
    await tick(0)
    await tick(3000)
    const live = screen.getByText('Connected').closest('[aria-live]') as HTMLElement
    expect(live).toHaveAttribute('aria-live', 'polite')
    expect(screen.getByRole('link', { name: 'Open prod-eu' })).toHaveAttribute('href', '/clusters/new-1')
    expect(screen.queryByText('Waiting for the first heartbeat')).not.toBeInTheDocument()
    const calls = api.get.mock.calls.length
    await tick(30000)
    expect(api.get).toHaveBeenCalledTimes(calls)
  })

  test('stops polling when the wizard unmounts', async () => {
    api.get.mockResolvedValue(created)
    const { unmount } = await toVerify()
    await tick(0)
    const calls = api.get.mock.calls.length
    unmount()
    await tick(60000)
    expect(api.get).toHaveBeenCalledTimes(calls)
  })

  test('a poll that finishes after unmount does not update anything', async () => {
    let resolve: (value: Cluster) => void = () => {}
    api.get.mockReturnValue(new Promise<Cluster>((r) => (resolve = r)))
    const errors = jest.spyOn(console, 'error').mockImplementation(() => {})
    const { unmount } = await toVerify()
    await tick(0)
    unmount()
    await act(async () => resolve({ ...created, status: 'connected' }))
    await tick(10000)
    expect(api.get).toHaveBeenCalledTimes(1)
    expect(errors).not.toHaveBeenCalled()
    errors.mockRestore()
  })

  test('stops polling and says so when the cluster is gone (404)', async () => {
    api.get.mockRejectedValue(new ApiError(404, 'not_found', 'gone'))
    await toVerify()
    await tick(0)
    expect(screen.getByText('This cluster no longer exists.')).toBeInTheDocument()
    expect(screen.queryByText('Waiting for the first heartbeat')).not.toBeInTheDocument()
    expect(screen.queryByText('SAGE could not check the status. Trying again.')).not.toBeInTheDocument()
    const calls = api.get.mock.calls.length
    await tick(30000)
    expect(api.get).toHaveBeenCalledTimes(calls)
    expect(screen.getByRole('link', { name: 'Back to clusters' })).toHaveAttribute('href', '/clusters')
  })

  test('sends the person to sign-in and stops polling when the session ended (401)', async () => {
    api.get.mockRejectedValue(new ApiError(401, 'unauthorized', 'Sign in'))
    await toVerify()
    await tick(0)
    expect(mockRouter.replace).toHaveBeenCalledWith('/sign-in')
    const calls = api.get.mock.calls.length
    await tick(30000)
    expect(api.get).toHaveBeenCalledTimes(calls)
  })

  test('keeps trying after a failed check and says so', async () => {
    api.get.mockRejectedValueOnce(new ApiError(502, 'unknown', 'Bad Gateway')).mockResolvedValue(created)
    await toVerify()
    await tick(0)
    expect(screen.getByText('SAGE could not check the status. Trying again.')).toBeInTheDocument()
    await tick(3000)
    expect(api.get).toHaveBeenCalledTimes(2)
    expect(screen.queryByText('SAGE could not check the status. Trying again.')).not.toBeInTheDocument()
  })

  test('gives up after 10 minutes and says where to look instead', async () => {
    api.get.mockResolvedValue(created)
    await toVerify()
    await tick(10 * 60 * 1000 + 3000)
    expect(
      screen.getByText('SAGE stopped checking after 10 minutes. Open the cluster page to see its status.'),
    ).toBeInTheDocument()
    const calls = api.get.mock.calls.length
    await tick(60000)
    expect(api.get).toHaveBeenCalledTimes(calls)
    expect(calls).toBeGreaterThanOrEqual(190)
    expect(calls).toBeLessThanOrEqual(202)
  })

  test('is not still polling during step 2 even when time passes', async () => {
    api.create.mockResolvedValue({ cluster: created, agent_token: TOKEN })
    const events = userEvent.setup({ advanceTimers: jest.advanceTimersByTime })
    render(<ConnectWizard isAdmin />)
    await events.type(screen.getByRole('textbox', { name: 'Name' }), 'prod-eu')
    await events.click(screen.getByRole('button', { name: 'Create cluster' }))
    await screen.findByRole('heading', { name: 'Install the agent' })
    await tick(30000)
    expect(api.get).not.toHaveBeenCalled()
  })
})
