import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import '@testing-library/jest-dom'
import { RemediationForm } from '@/components/settings/RemediationForm'
import { ApiError, settings as settingsApi } from '@/lib/api'
import type { RemediationSettings } from '@/lib/types'
import { admin, Shell, viewer } from './shell-fixtures'

jest.mock('next/navigation', () => ({
  usePathname: () => '/settings/remediation',
  useRouter: () => ({ replace: jest.fn(), refresh: jest.fn(), push: jest.fn() }),
  useSearchParams: () => new URLSearchParams(),
}))
jest.mock('@/lib/api', () => {
  const actual = jest.requireActual('@/lib/api')
  return { ...actual, settings: { putRemediation: jest.fn() } }
})
const api = jest.mocked(settingsApi)

const manual: RemediationSettings = { mode: 'manual', max_auto_remediations: 5, source: 'default' }
const SAVE = { name: 'Save changes' }

function setup(
  initial: RemediationSettings = manual,
  { role = admin, enabled = ['restart_pod', 'rollback_deployment'], alwaysAsk = [] as string[] } = {},
) {
  const user = userEvent.setup()
  render(
    <Shell me={role}>
      <RemediationForm initial={initial} enabledActions={enabled} alwaysAskActions={alwaysAsk} />
    </Shell>,
  )
  return user
}

beforeEach(() => jest.resetAllMocks())

describe('RemediationForm', () => {
  test('shows two native radios in a fieldset and the descriptions', () => {
    setup()
    const group = screen.getByRole('group', { name: 'Remediation mode' })
    const radios = within(group).getAllByRole('radio')
    expect(radios.map((r) => (r as HTMLInputElement).type)).toEqual(['radio', 'radio'])
    expect(screen.getByRole('radio', { name: /Manual/ })).toBeChecked()
    expect(screen.getByRole('radio', { name: /Auto/ })).not.toBeChecked()
    expect(
      screen.getByText(
        'SAGE diagnoses a failure and asks on Slack before every enabled fix; approving there runs it. The one exception is cleanup_failed_pod, which does nothing in manual mode.',
      ),
    ).toBeInTheDocument()
    expect(
      screen.getByText(
        'SAGE runs the enabled fixes as soon as it diagnoses them, except the ones that always ask on Slack first (loosen_probes, suspend_cronjob, set_image_pull_secret).',
      ),
    ).toBeInTheDocument()
    // Approving does run the fix now: the old "recorded, does not run" claim is gone.
    expect(screen.queryByText(/does not run on its own/)).not.toBeInTheDocument()
  })

  test('the limit field has its bounds and hint', () => {
    setup()
    const field = screen.getByRole('spinbutton', { name: 'Automatic fixes per workload' })
    expect(field).toHaveValue(5)
    expect(field).toHaveAttribute('min', '1')
    expect(field).toHaveAttribute('max', '20')
    expect(
      screen.getByText('After this many, SAGE stops acting on that workload and reports it. Resets when the backend restarts. Default 5.'),
    ).toBeInTheDocument()
  })

  test('says where the value comes from', () => {
    const { unmount } = render(
      <Shell>
        <RemediationForm initial={manual} enabledActions={[]} />
      </Shell>,
    )
    expect(screen.getByText('Using the server default')).toBeInTheDocument()
    unmount()
    render(
      <Shell>
        <RemediationForm initial={{ ...manual, source: 'stored' }} enabledActions={[]} />
      </Shell>,
    )
    expect(screen.getByText('Using the stored setting')).toBeInTheDocument()
  })

  test('Save changes is disabled until something changes, and again when it is changed back', async () => {
    const user = setup()
    expect(screen.getByRole('button', SAVE)).toBeDisabled()
    const field = screen.getByRole('spinbutton', { name: 'Automatic fixes per workload' })
    await user.clear(field)
    await user.type(field, '7')
    expect(screen.getByRole('button', SAVE)).toBeEnabled()
    await user.clear(field)
    await user.type(field, '5')
    expect(screen.getByRole('button', SAVE)).toBeDisabled()
  })

  test('saving the limit sends both fields, shows Saved and goes clean', async () => {
    api.putRemediation.mockResolvedValue({ mode: 'manual', max_auto_remediations: 7, source: 'stored' })
    const user = setup()
    const field = screen.getByRole('spinbutton', { name: 'Automatic fixes per workload' })
    await user.clear(field)
    await user.type(field, '7')
    await user.click(screen.getByRole('button', SAVE))
    expect(api.putRemediation).toHaveBeenCalledWith({ mode: 'manual', max_auto_remediations: 7 })
    expect(await screen.findByRole('status')).toHaveTextContent('Saved')
    expect(screen.getByRole('button', SAVE)).toBeDisabled()
    expect(screen.getByText('Using the stored setting')).toBeInTheDocument()
  })

  test('Saved goes away when the form is edited again', async () => {
    api.putRemediation.mockResolvedValue({ mode: 'manual', max_auto_remediations: 7, source: 'stored' })
    const user = setup()
    const field = screen.getByRole('spinbutton', { name: 'Automatic fixes per workload' })
    await user.clear(field)
    await user.type(field, '7')
    await user.click(screen.getByRole('button', SAVE))
    await screen.findByText('Saved')
    await user.type(field, '1')
    expect(screen.queryByText('Saved')).not.toBeInTheDocument()
  })

  test('rejects a limit outside 1 to 20 without calling the API', async () => {
    const user = setup()
    const field = screen.getByRole('spinbutton', { name: 'Automatic fixes per workload' })
    await user.clear(field)
    await user.type(field, '21')
    await user.click(screen.getByRole('button', SAVE))
    expect(api.putRemediation).not.toHaveBeenCalled()
    expect(screen.getByRole('alert')).toHaveTextContent('Enter a whole number from 1 to 20.')
    await user.clear(field)
    await user.click(screen.getByRole('button', SAVE))
    expect(screen.getByRole('alert')).toHaveTextContent('Enter a whole number from 1 to 20.')
  })

  describe('switching to auto', () => {
    test('opens a confirmation listing the enabled actions before saving', async () => {
      const user = setup()
      await user.click(screen.getByRole('radio', { name: /Auto/ }))
      await user.click(screen.getByRole('button', SAVE))
      const dialog = await screen.findByRole('dialog', { name: 'Switch to automatic remediation?' })
      expect(api.putRemediation).not.toHaveBeenCalled()
      expect(within(dialog).getByText('restart_pod')).toBeInTheDocument()
      expect(within(dialog).getByText('rollback_deployment')).toBeInTheDocument()
      expect(within(dialog).queryByText('scale_deployment')).not.toBeInTheDocument()
      expect(dialog).toHaveTextContent('SAGE will run these without asking.')
      expect(dialog).toHaveTextContent(
        'The safety floor still applies: deleting volumes, scaling to zero and deleting a node always need a person.',
      )
    })

    test('approval-only actions are not listed as running without asking; they are listed as still asking', async () => {
      const user = setup(manual, {
        enabled: ['restart_pod', 'suspend_cronjob', 'set_image_pull_secret', 'cleanup_failed_pod'],
        alwaysAsk: ['suspend_cronjob', 'set_image_pull_secret'],
      })
      await user.click(screen.getByRole('radio', { name: /Auto/ }))
      await user.click(screen.getByRole('button', SAVE))
      const dialog = await screen.findByRole('dialog')
      expect(dialog).toHaveTextContent('SAGE will run these without asking.')
      expect(dialog).toHaveTextContent('These still ask on Slack first, in auto mode too:')
      const items = within(dialog).getAllByRole('listitem').map((li) => li.textContent)
      // The ones that run by themselves come first, then the ones that still ask.
      expect(items).toEqual(['restart_pod', 'cleanup_failed_pod', 'suspend_cronjob', 'set_image_pull_secret'])
      const lists = within(dialog).getAllByRole('list')
      expect(within(lists[0]).queryByText('suspend_cronjob')).not.toBeInTheDocument()
      expect(within(lists[1]).getByText('suspend_cronjob')).toBeInTheDocument()
    })

    test('when every enabled action asks, it does not promise any will run without asking', async () => {
      const user = setup(manual, { enabled: ['loosen_probes'], alwaysAsk: ['loosen_probes'] })
      await user.click(screen.getByRole('radio', { name: /Auto/ }))
      await user.click(screen.getByRole('button', SAVE))
      const dialog = await screen.findByRole('dialog')
      expect(dialog).toHaveTextContent('No enabled action will run without asking.')
      expect(dialog).not.toHaveTextContent('SAGE will run these without asking.')
      expect(dialog).toHaveTextContent('These still ask on Slack first, in auto mode too:')
    })

    test('says so when no action is enabled', async () => {
      const user = setup(manual, { enabled: [] })
      await user.click(screen.getByRole('radio', { name: /Auto/ }))
      await user.click(screen.getByRole('button', SAVE))
      const dialog = await screen.findByRole('dialog')
      expect(dialog).toHaveTextContent('No actions are enabled, so SAGE will not run any fix by itself.')
    })

    test('Keep manual closes the dialog, puts the choice back and does not call the API', async () => {
      const user = setup()
      await user.click(screen.getByRole('radio', { name: /Auto/ }))
      await user.click(screen.getByRole('button', SAVE))
      await user.click(await screen.findByRole('button', { name: 'Keep manual' }))
      expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
      expect(api.putRemediation).not.toHaveBeenCalled()
      expect(screen.getByRole('radio', { name: /Manual/ })).toBeChecked()
      expect(screen.getByRole('button', SAVE)).toBeDisabled()
    })

    test('Switch to auto saves the whole form', async () => {
      api.putRemediation.mockResolvedValue({ mode: 'auto', max_auto_remediations: 5, source: 'stored' })
      const user = setup()
      await user.click(screen.getByRole('radio', { name: /Auto/ }))
      await user.click(screen.getByRole('button', SAVE))
      await user.click(await screen.findByRole('button', { name: 'Switch to auto' }))
      expect(api.putRemediation).toHaveBeenCalledWith({ mode: 'auto', max_auto_remediations: 5 })
      expect(await screen.findByRole('status')).toHaveTextContent('Saved')
      expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
      expect(screen.getByRole('radio', { name: /Auto/ })).toBeChecked()
    })

    test('changing only the limit while already in auto needs no confirmation', async () => {
      api.putRemediation.mockResolvedValue({ mode: 'auto', max_auto_remediations: 3, source: 'stored' })
      const user = setup({ mode: 'auto', max_auto_remediations: 5, source: 'stored' })
      const field = screen.getByRole('spinbutton', { name: 'Automatic fixes per workload' })
      await user.clear(field)
      await user.type(field, '3')
      await user.click(screen.getByRole('button', SAVE))
      expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
      expect(api.putRemediation).toHaveBeenCalledWith({ mode: 'auto', max_auto_remediations: 3 })
    })
  })

  test('switching back to manual saves without a confirmation', async () => {
    api.putRemediation.mockResolvedValue({ mode: 'manual', max_auto_remediations: 5, source: 'stored' })
    const user = setup({ mode: 'auto', max_auto_remediations: 5, source: 'stored' })
    await user.click(screen.getByRole('radio', { name: /Manual/ }))
    await user.click(screen.getByRole('button', SAVE))
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    expect(api.putRemediation).toHaveBeenCalledWith({ mode: 'manual', max_auto_remediations: 5 })
  })

  describe('server errors', () => {
    test('invalid_max_auto_remediations lands on the field', async () => {
      api.putRemediation.mockRejectedValue(new ApiError(400, 'invalid_max_auto_remediations', 'max_auto_remediations must be 1 to 20'))
      const user = setup()
      const field = screen.getByRole('spinbutton', { name: 'Automatic fixes per workload' })
      await user.clear(field)
      await user.type(field, '9')
      await user.click(screen.getByRole('button', SAVE))
      await waitFor(() => expect(field).toBeInvalid())
      expect(screen.getByRole('alert')).toHaveTextContent('max_auto_remediations must be 1 to 20')
      expect(screen.queryByText('Saved')).not.toBeInTheDocument()
    })

    test('invalid_mode shows in an alert for the form', async () => {
      api.putRemediation.mockRejectedValue(new ApiError(400, 'invalid_mode', 'mode must be auto or manual'))
      const user = setup()
      await user.click(screen.getByRole('radio', { name: /Auto/ }))
      await user.click(screen.getByRole('button', SAVE))
      await user.click(await screen.findByRole('button', { name: 'Switch to auto' }))
      expect(await screen.findByRole('alert')).toHaveTextContent('mode must be auto or manual')
      expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    })

    test('a forbidden answer says only admins can change settings', async () => {
      api.putRemediation.mockRejectedValue(new ApiError(403, 'forbidden', 'forbidden'))
      const user = setup()
      const field = screen.getByRole('spinbutton', { name: 'Automatic fixes per workload' })
      await user.clear(field)
      await user.type(field, '9')
      await user.click(screen.getByRole('button', SAVE))
      expect(await screen.findByRole('alert')).toHaveTextContent('Only admins can change settings.')
    })

    test('an unreachable backend is explained', async () => {
      api.putRemediation.mockRejectedValue(new ApiError(502, 'backend_unreachable', 'x'))
      const user = setup()
      const field = screen.getByRole('spinbutton', { name: 'Automatic fixes per workload' })
      await user.clear(field)
      await user.type(field, '9')
      await user.click(screen.getByRole('button', SAVE))
      expect(await screen.findByRole('alert')).toHaveTextContent('SAGE could not reach its backend')
    })
  })

  test('a viewer sees every control disabled and the read-only notice', () => {
    setup(manual, { role: viewer })
    expect(screen.getByRole('note')).toHaveTextContent('Only admins can change settings.')
    for (const radio of screen.getAllByRole('radio')) expect(radio).toBeDisabled()
    expect(screen.getByRole('spinbutton', { name: 'Automatic fixes per workload' })).toBeDisabled()
    expect(screen.getByRole('button', SAVE)).toBeDisabled()
  })

  test('an admin sees no read-only notice', () => {
    setup()
    expect(screen.queryByRole('note')).not.toBeInTheDocument()
  })

  describe('focus', () => {
    test('after saving, which disables Save changes, focus moves to the Saved line', async () => {
      api.putRemediation.mockResolvedValue({ mode: 'manual', max_auto_remediations: 7, source: 'stored' })
      const user = setup()
      const field = screen.getByRole('spinbutton', { name: 'Automatic fixes per workload' })
      await user.clear(field)
      await user.type(field, '7')
      await user.click(screen.getByRole('button', SAVE))
      expect(await screen.findByText('Saved')).toHaveFocus()
    })

    test('after confirming auto, focus moves to the Saved line', async () => {
      api.putRemediation.mockResolvedValue({ mode: 'auto', max_auto_remediations: 5, source: 'stored' })
      const user = setup()
      await user.click(screen.getByRole('radio', { name: /Auto/ }))
      await user.click(screen.getByRole('button', SAVE))
      await user.click(await screen.findByRole('button', { name: 'Switch to auto' }))
      expect(await screen.findByText('Saved')).toHaveFocus()
    })

    test('Keep manual leaves focus on the Manual radio, not on the now disabled Save button', async () => {
      const user = setup()
      await user.click(screen.getByRole('radio', { name: /Auto/ }))
      await user.click(screen.getByRole('button', SAVE))
      await user.click(await screen.findByRole('button', { name: 'Keep manual' }))
      expect(screen.getByRole('radio', { name: /Manual/ })).toHaveFocus()
    })
  })
})
