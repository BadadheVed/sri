import { render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import '@testing-library/jest-dom'
import { TrustLadder } from '@/components/settings/TrustLadder'
import { ApiError, settings as settingsApi } from '@/lib/api'
import type { PermissionsSettings, RemediationMode } from '@/lib/types'
import { admin, Shell, viewer } from './shell-fixtures'

jest.mock('next/navigation', () => ({
  usePathname: () => '/settings/permissions',
  useRouter: () => ({ replace: jest.fn(), refresh: jest.fn(), push: jest.fn() }),
  useSearchParams: () => new URLSearchParams(),
}))
jest.mock('@/lib/api', () => {
  const actual = jest.requireActual('@/lib/api')
  return { ...actual, settings: { putPermissions: jest.fn() } }
})
const api = jest.mocked(settingsApi)

function permissions(overrides: Partial<PermissionsSettings> = {}): PermissionsSettings {
  return {
    actions: [
      { name: 'restart_pod', enabled: true, effective: 'approval' },
      { name: 'scale_deployment', enabled: false, effective: 'disabled' },
      { name: 'patch_resources', enabled: false, effective: 'disabled' },
      { name: 'rollback_deployment', enabled: true, effective: 'approval' },
    ],
    read_tools: [
      { name: 'get_pod_logs', enabled: true },
      { name: 'get_pod_events', enabled: true },
      { name: 'describe_pod', enabled: true },
      { name: 'describe_deployment', enabled: false },
    ],
    safety_floor: ['delete_pvc', 'scale_to_zero', 'delete_node'],
    ...overrides,
  }
}

function ui(mode: RemediationMode, initial = permissions(), role = admin) {
  return (
    <Shell me={role}>
      <TrustLadder initial={initial} mode={mode} />
    </Shell>
  )
}

function setup(mode: RemediationMode = 'manual', initial = permissions(), role = admin) {
  const user = userEvent.setup()
  const view = render(ui(mode, initial, role))
  return { user, ...view }
}

function row(name: string): HTMLInputElement {
  return screen.getByRole('checkbox', { name })
}

// The chip sits in the same list item as its checkbox.
function chipFor(name: string): HTMLElement {
  const item = row(name).closest('li') as HTMLElement
  return within(item).getByText(/Runs automatically|Held for approval|Always asks on Slack|Does nothing in manual mode|Disabled/)
}

beforeEach(() => jest.resetAllMocks())

describe('action descriptions', () => {
  test('use the label the API sends, so a new action needs no frontend change', () => {
    setup(
      'manual',
      permissions({
        actions: [
          { name: 'restart_pod', label: 'Label from the server', enabled: true, effective: 'approval' },
          { name: 'brand_new_action', label: 'An action this build has never heard of', enabled: false, effective: 'disabled' },
        ],
      }),
    )
    expect(screen.getByText('Label from the server')).toBeInTheDocument()
    expect(screen.queryByText('Restart one crash-looping pod so its controller recreates it')).not.toBeInTheDocument()
    expect(screen.getByText('An action this build has never heard of')).toBeInTheDocument()
  })

  test('fall back to the built-in text when the API sends no label', () => {
    setup('manual', permissions({ actions: [{ name: 'rollout_restart', enabled: true, effective: 'approval' }] }))
    expect(screen.getByText('Restart all pods of a deployment, one batch at a time')).toBeInTheDocument()
  })
})

describe('approval-only actions', () => {
  const loosen = (enabled: boolean): PermissionsSettings['actions'][number] => ({
    name: 'loosen_probes',
    label: "Relax a deployment's health-check timing (always asks first)",
    enabled,
    effective: enabled ? 'approval' : 'disabled',
    approval_only: true,
  })
  const withLoosen = (enabled: boolean) => permissions({ actions: [...permissions().actions, loosen(enabled)] })

  test('the chip says it always asks on Slack, in auto and in manual mode', () => {
    for (const mode of ['auto', 'manual'] as const) {
      const { unmount } = setup(mode, withLoosen(true))
      expect(chipFor('loosen_probes')).toHaveTextContent('Always asks on Slack')
      expect(chipFor('loosen_probes')).toHaveAttribute('data-tone', 'warn')
      unmount()
    }
  })

  test('other actions keep their chips, and a switched-off one is just Disabled', () => {
    setup('auto', withLoosen(false))
    expect(chipFor('loosen_probes')).toHaveTextContent('Disabled')
    expect(chipFor('restart_pod')).toHaveTextContent('Runs automatically')
  })

  test('the chip follows the checkbox before saving', async () => {
    const { user } = setup('auto', withLoosen(false))
    await user.click(row('loosen_probes'))
    expect(chipFor('loosen_probes')).toHaveTextContent('Always asks on Slack')
    await user.click(row('loosen_probes'))
    expect(chipFor('loosen_probes')).toHaveTextContent('Disabled')
  })

  test('shows the label the API sends', () => {
    setup('auto', withLoosen(true))
    expect(screen.getByText("Relax a deployment's health-check timing (always asks first)")).toBeInTheDocument()
  })

  test('the auto-mode summary does not say it runs by itself', () => {
    setup('auto', withLoosen(true))
    expect(
      screen.getByText(
        'In auto mode SAGE will run: restart_pod, rollback_deployment. Always asks on Slack first: loosen_probes. It will hold or skip: scale_deployment, patch_resources.',
      ),
    ).toBeInTheDocument()
  })

  test('the confirmation does not promise it runs without asking', async () => {
    const { user } = setup('auto', withLoosen(false))
    await user.click(row('loosen_probes'))
    await user.click(screen.getByRole('button', { name: 'Save permissions' }))
    const dialog = await screen.findByRole('dialog')
    expect(dialog).toHaveTextContent('SAGE will be allowed to run: loosen_probes')
    expect(dialog).toHaveTextContent('Each fix will wait for approval.')
    expect(dialog).not.toHaveTextContent('without asking')
  })

  test('with other actions, the confirmation names the one that still asks', async () => {
    const { user } = setup('auto', withLoosen(false))
    await user.click(row('scale_deployment'))
    await user.click(row('loosen_probes'))
    await user.click(screen.getByRole('button', { name: 'Save permissions' }))
    expect(await screen.findByRole('dialog')).toHaveTextContent(
      'These will run without asking, except loosen_probes, which always asks on Slack first.',
    )
  })
})

describe('the new actions', () => {
  const suspend = (enabled: boolean): PermissionsSettings['actions'][number] => ({
    name: 'suspend_cronjob',
    label: 'Pause a CronJob whose last 3 runs all failed, so it starts no new ones (always asks first)',
    enabled,
    effective: enabled ? 'approval' : 'disabled',
    approval_only: true,
  })
  const pullSecret = (enabled: boolean): PermissionsSettings['actions'][number] => ({
    name: 'set_image_pull_secret',
    label: 'Add an existing image pull secret, which you pick in Slack, to a deployment (always asks first)',
    enabled,
    effective: enabled ? 'approval' : 'disabled',
    approval_only: true,
  })
  // The backend reports `disabled` for it outside auto mode.
  const cleanup = (enabled: boolean, mode: RemediationMode): PermissionsSettings['actions'][number] => ({
    name: 'cleanup_failed_pod',
    label: 'Remove a pod left behind in Failed state after eviction (never a running pod, never one without a controller)',
    enabled,
    effective: enabled && mode === 'auto' ? 'auto' : 'disabled',
  })
  const withNew = (enabled: boolean, mode: RemediationMode) =>
    permissions({ actions: [...permissions().actions, suspend(enabled), pullSecret(enabled), cleanup(enabled, mode)] })

  test('suspend_cronjob and set_image_pull_secret say they ask on Slack, in auto and in manual mode', () => {
    for (const mode of ['auto', 'manual'] as const) {
      const { unmount } = setup(mode, withNew(true, mode))
      for (const name of ['suspend_cronjob', 'set_image_pull_secret']) {
        expect(chipFor(name)).toHaveTextContent('Always asks on Slack')
        expect(chipFor(name)).toHaveAttribute('data-tone', 'warn')
      }
      unmount()
    }
  })

  test('cleanup_failed_pod runs automatically in auto mode', () => {
    setup('auto', withNew(true, 'auto'))
    expect(chipFor('cleanup_failed_pod')).toHaveTextContent('Runs automatically')
    expect(chipFor('cleanup_failed_pod')).toHaveAttribute('data-tone', 'good')
  })

  test('cleanup_failed_pod says it does nothing in manual mode, not that it is held for approval', () => {
    setup('manual', withNew(true, 'manual'))
    expect(chipFor('cleanup_failed_pod')).toHaveTextContent('Does nothing in manual mode')
    expect(chipFor('cleanup_failed_pod')).toHaveAttribute('data-tone', 'neutral')
    expect(chipFor('cleanup_failed_pod')).not.toHaveTextContent('Held for approval')
    // The ordinary fixes are still held.
    expect(chipFor('restart_pod')).toHaveTextContent('Held for approval')
  })

  test('a switched-off cleanup_failed_pod is just Disabled in either mode', () => {
    for (const mode of ['auto', 'manual'] as const) {
      const { unmount } = setup(mode, withNew(false, mode))
      expect(chipFor('cleanup_failed_pod')).toHaveTextContent('Disabled')
      expect(chipFor('suspend_cronjob')).toHaveTextContent('Disabled')
      unmount()
    }
  })

  test('the chip follows the checkbox and the mode', async () => {
    const { user, rerender } = setup('manual', withNew(false, 'manual'))
    await user.click(row('cleanup_failed_pod'))
    expect(chipFor('cleanup_failed_pod')).toHaveTextContent('Does nothing in manual mode')
    rerender(ui('auto', withNew(false, 'auto')))
    expect(chipFor('cleanup_failed_pod')).toHaveTextContent('Runs automatically')
  })

  test('each shows a plain note on what it never does, under the description', () => {
    setup('auto', withNew(true, 'auto'))
    const item = (name: string) => row(name).closest('li') as HTMLElement
    expect(item('suspend_cronjob')).toHaveTextContent('It only stops new Jobs from starting and fixes nothing')
    expect(item('suspend_cronjob')).toHaveTextContent('you unsuspend the CronJob yourself')
    expect(item('set_image_pull_secret')).toHaveTextContent('SAGE never reads Secrets and never creates one')
    expect(item('cleanup_failed_pod')).toHaveTextContent('In manual mode it does nothing and does not ask')
    // The one-line label is still there, and an action without a note has none.
    expect(item('suspend_cronjob')).toHaveTextContent('Pause a CronJob whose last 3 runs all failed')
    expect(item('restart_pod')).not.toHaveTextContent('never')
  })

  test('the two new read tools say what they never do', () => {
    setup(
      'manual',
      permissions({
        read_tools: [
          { name: 'describe_cronjob', enabled: true },
          { name: 'list_pull_secret_candidates', enabled: true },
        ],
      }),
    )
    const item = (name: string) => row(name).closest('li') as HTMLElement
    expect(item('describe_cronjob')).toHaveTextContent("Read a CronJob's schedule and how its last runs went")
    expect(item('describe_cronjob')).toHaveTextContent('Also available to the cluster chat.')
    expect(item('list_pull_secret_candidates')).toHaveTextContent('never their contents')
    expect(item('list_pull_secret_candidates')).toHaveTextContent('Names only: it never reads a Secret. Not available to the cluster chat.')
  })

  test('the manual summary names cleanup_failed_pod as doing nothing; the auto summary says it runs', () => {
    const { unmount } = setup('manual', withNew(true, 'manual'))
    expect(
      screen.getByText(
        'In manual mode SAGE holds every enabled fix for approval, except cleanup_failed_pod, which does nothing in manual mode (it runs only in auto mode); disabled ones are skipped.',
      ),
    ).toBeInTheDocument()
    unmount()
    setup('auto', withNew(true, 'auto'))
    expect(
      screen.getByText(
        'In auto mode SAGE will run: restart_pod, rollback_deployment, cleanup_failed_pod. Always asks on Slack first: suspend_cronjob, set_image_pull_secret. It will hold or skip: scale_deployment, patch_resources.',
      ),
    ).toBeInTheDocument()
  })

  test('the confirmation in manual mode does not call cleanup_failed_pod held', async () => {
    const { user } = setup('manual', withNew(false, 'manual'))
    await user.click(row('cleanup_failed_pod'))
    await user.click(screen.getByRole('button', { name: 'Save permissions' }))
    const dialog = await screen.findByRole('dialog')
    expect(dialog).toHaveTextContent('cleanup_failed_pod does nothing in manual mode: it runs only in auto mode.')
    expect(dialog).not.toHaveTextContent('Each fix will wait for approval.')
  })

  test('the confirmation in manual mode with another fix keeps the ordinary line for it', async () => {
    const { user } = setup('manual', withNew(false, 'manual'))
    await user.click(row('scale_deployment'))
    await user.click(row('cleanup_failed_pod'))
    await user.click(screen.getByRole('button', { name: 'Save permissions' }))
    expect(await screen.findByRole('dialog')).toHaveTextContent(
      'Each other fix will wait for approval. cleanup_failed_pod does nothing in manual mode: it runs only in auto mode.',
    )
  })

  test('the confirmation in auto mode says cleanup_failed_pod will run without asking', async () => {
    const { user } = setup('auto', withNew(false, 'auto'))
    await user.click(row('cleanup_failed_pod'))
    await user.click(screen.getByRole('button', { name: 'Save permissions' }))
    expect(await screen.findByRole('dialog')).toHaveTextContent('These will run without asking.')
  })
})

describe('TrustLadder structure', () => {
  test('three bands in order, each a labelled region', () => {
    setup()
    const regions = screen.getAllByRole('region')
    expect(regions.map((r) => within(r).getByRole('heading', { level: 2 }).textContent)).toEqual([
      'Look',
      'Fix reversibly',
      'Never without a human',
    ])
    expect(screen.getByText('Read-only tools the AI uses to investigate. They cannot change the cluster.')).toBeInTheDocument()
    expect(screen.getByText('Actions SAGE can run. Most can be undone; cleaning up a failed pod removes it for good (its reason is kept in the audit log).')).toBeInTheDocument()
    expect(
      screen.getByText(
        'Deleting volumes, scaling to zero and deleting a node always need a person, in every mode. No setting changes that.',
      ),
    ).toBeInTheDocument()
  })

  test('each band lists its tools with descriptions, in order', () => {
    setup()
    const [look, fix, never] = screen.getAllByRole('region')
    expect(within(look).getAllByRole('checkbox').map((c) => c.getAttribute('aria-labelledby') && c.closest('label')?.textContent)).toEqual([
      'get_pod_logsRead recent container logs',
      'get_pod_eventsRead Kubernetes events for a pod',
      "describe_podRead a pod's spec and status",
      "describe_deploymentRead a deployment's spec and rollout status",
    ])
    expect(within(fix).getAllByRole('checkbox').map((c) => c.closest('label')?.querySelector('span span')?.textContent)).toEqual([
      'restart_pod',
      'scale_deployment',
      'patch_resources',
      'rollback_deployment',
    ])
    expect(within(fix).getByText('Restart one crash-looping pod so its controller recreates it')).toBeInTheDocument()
    expect(within(never).getAllByRole('checkbox').map((c) => c.closest('label')?.querySelector('span span')?.textContent)).toEqual([
      'delete_pvc',
      'scale_to_zero',
      'delete_node',
    ])
    expect(within(never).getByText('Delete a persistent volume claim')).toBeInTheDocument()
  })

  test('names are set in mono type', () => {
    setup()
    expect(row('restart_pod').closest('label')).toHaveClass('font-mono')
  })

  test('the Look band says the limits are advisory', () => {
    setup()
    expect(
      screen.getByText('Advisory: the AI service applies these limits. The read-only tool server does not enforce them itself.'),
    ).toBeInTheDocument()
  })

  describe('when the read-tool switches are not in effect', () => {
    const NOT_IN_EFFECT =
      'These switches are not in effect on this install. The AI service has no runtime config token, so it uses every read tool, including pod logs. Set runtimeConfigToken in the Helm values to enforce them.'

    function lookBand(): HTMLElement {
      return screen.getByRole('region', { name: 'Look' })
    }

    test('says so next to the read tools when read_tools_enforced is false', () => {
      setup('manual', permissions({ read_tools_enforced: false }))
      const note = within(lookBand()).getByRole('note')
      expect(note).toHaveTextContent(NOT_IN_EFFECT)
      // Same band as the checkboxes, so it is read before them.
      expect(within(lookBand()).getByRole('checkbox', { name: 'get_pod_logs' })).toBeInTheDocument()
    })

    test('does not disable the read-tool checkboxes', async () => {
      const { user } = setup('manual', permissions({ read_tools_enforced: false }))
      expect(row('get_pod_logs')).toBeEnabled()
      await user.click(row('get_pod_logs'))
      expect(row('get_pod_logs')).not.toBeChecked()
      expect(screen.getByRole('button', { name: 'Save permissions' })).toBeInTheDocument()
    })

    test('keeps the advisory note about the read-only tool server', () => {
      setup('manual', permissions({ read_tools_enforced: false }))
      expect(screen.getByText(/^Advisory: the AI service applies these limits/)).toBeInTheDocument()
    })

    test('is shown to a viewer too, because it describes the install', () => {
      setup('manual', permissions({ read_tools_enforced: false }), viewer)
      expect(within(lookBand()).getByText(NOT_IN_EFFECT)).toBeInTheDocument()
    })

    test('is not shown when read_tools_enforced is true', () => {
      setup('manual', permissions({ read_tools_enforced: true }))
      expect(screen.queryByText(/not in effect on this install/)).not.toBeInTheDocument()
      expect(within(lookBand()).queryByRole('note')).not.toBeInTheDocument()
    })

    test('is not shown when an older backend sends no read_tools_enforced', () => {
      const older = permissions()
      expect('read_tools_enforced' in older).toBe(false)
      setup('manual', older)
      expect(screen.queryByText(/not in effect on this install/)).not.toBeInTheDocument()
    })

    test('stays after a save that returns the same state', async () => {
      api.putPermissions.mockResolvedValue(permissions({ read_tools_enforced: false }))
      const { user } = setup('manual', permissions({ read_tools_enforced: false }))
      await user.click(row('get_pod_events'))
      await user.click(screen.getByRole('button', { name: 'Save permissions' }))
      expect(await screen.findByText('Saved')).toBeInTheDocument()
      expect(screen.getByText(NOT_IN_EFFECT)).toBeInTheDocument()
    })
  })

  test('only the fix band has chips', () => {
    setup()
    expect(screen.getAllByText(/Runs automatically|Held for approval|Disabled/)).toHaveLength(4)
  })

  test('a name the API returns without a description is still listed', () => {
    setup('manual', permissions({ read_tools: [{ name: 'brand_new_tool', enabled: true }] }))
    expect(row('brand_new_tool')).toBeInTheDocument()
  })

  test('links to Mode and limits and shows the mode, which is not editable here', () => {
    setup('auto')
    expect(screen.getByRole('link', { name: 'Mode and limits' })).toHaveAttribute('href', '/settings/remediation?cluster=home')
    expect(screen.queryByRole('radio')).not.toBeInTheDocument()
  })
})

describe('safety floor', () => {
  test('rows are locked, unchecked and say why', () => {
    setup()
    const never = screen.getAllByRole('region')[2]
    for (const box of within(never).getAllByRole('checkbox')) {
      expect(box).not.toBeChecked()
      expect(box).toHaveAttribute('aria-disabled', 'true')
    }
    expect(within(never).getAllByText('Locked by the safety floor. SAGE never does this on its own.')).toHaveLength(3)
  })

  test('click and Space never toggle them or create a change', async () => {
    const { user } = setup()
    const box = row('delete_node')
    await user.click(box)
    expect(box).not.toBeChecked()
    box.focus()
    await user.keyboard(' ')
    expect(box).not.toBeChecked()
    expect(screen.queryByRole('button', { name: 'Save permissions' })).not.toBeInTheDocument()
  })

  test('a floor name in the actions list is not offered as a fix and is never sent', async () => {
    api.putPermissions.mockResolvedValue(permissions())
    const bad = permissions({
      actions: [...permissions().actions, { name: 'delete_pvc', enabled: true, effective: 'approval' }],
    })
    const { user } = setup('manual', bad)
    expect(screen.getAllByRole('checkbox', { name: 'delete_pvc' })).toHaveLength(1)
    await user.click(row('scale_deployment'))
    await user.click(screen.getByRole('button', { name: 'Save permissions' }))
    await user.click(await screen.findByRole('button', { name: 'Allow and save' }))
    const body = api.putPermissions.mock.calls[0][0]
    expect(body.enabled_actions).not.toContain('delete_pvc')
  })
})

describe('chips', () => {
  test('show the effective behaviour for the current mode', () => {
    setup('manual')
    expect(chipFor('restart_pod')).toHaveTextContent('Held for approval')
    expect(chipFor('restart_pod')).toHaveAttribute('data-tone', 'warn')
    expect(chipFor('scale_deployment')).toHaveTextContent('Disabled')
    expect(chipFor('scale_deployment')).toHaveAttribute('data-tone', 'neutral')
  })

  test('auto mode makes enabled rows run automatically', () => {
    setup('auto')
    expect(chipFor('restart_pod')).toHaveTextContent('Runs automatically')
    expect(chipFor('restart_pod')).toHaveAttribute('data-tone', 'good')
  })

  test('update live as a row is toggled, before saving', async () => {
    const { user } = setup('auto')
    await user.click(row('scale_deployment'))
    expect(chipFor('scale_deployment')).toHaveTextContent('Runs automatically')
    await user.click(row('restart_pod'))
    expect(chipFor('restart_pod')).toHaveTextContent('Disabled')
    expect(api.putPermissions).not.toHaveBeenCalled()
  })

  test('follow the mode prop when it changes', () => {
    const { rerender } = setup('manual')
    expect(chipFor('restart_pod')).toHaveTextContent('Held for approval')
    rerender(ui('auto'))
    expect(chipFor('restart_pod')).toHaveTextContent('Runs automatically')
  })
})

describe('summary sentence', () => {
  test('is a polite live region with the manual sentence', () => {
    setup('manual')
    const sentence = screen.getByText('In manual mode SAGE holds every enabled fix for approval; disabled ones are skipped.')
    expect(sentence.closest('[aria-live]')).toHaveAttribute('aria-live', 'polite')
  })

  test('lists what runs and what is held in auto mode, and follows unsaved changes', async () => {
    const { user } = setup('auto')
    expect(
      screen.getByText(
        'In auto mode SAGE will run: restart_pod, rollback_deployment. It will hold or skip: scale_deployment, patch_resources.',
      ),
    ).toBeInTheDocument()
    await user.click(row('patch_resources'))
    expect(
      screen.getByText(
        'In auto mode SAGE will run: restart_pod, patch_resources, rollback_deployment. It will hold or skip: scale_deployment.',
      ),
    ).toBeInTheDocument()
  })
})

describe('saving', () => {
  test('toggling shows the save bar with a count, and Discard resets everything', async () => {
    const { user } = setup()
    expect(screen.queryByRole('button', { name: 'Save permissions' })).not.toBeInTheDocument()
    await user.click(row('describe_pod'))
    expect(screen.getByText('1 change')).toBeInTheDocument()
    await user.click(row('patch_resources'))
    expect(screen.getByText('2 changes')).toBeInTheDocument()
    await user.click(screen.getByRole('button', { name: 'Discard' }))
    expect(row('describe_pod')).toBeChecked()
    expect(row('patch_resources')).not.toBeChecked()
    expect(screen.queryByRole('button', { name: 'Save permissions' })).not.toBeInTheDocument()
  })

  test('toggling a row back removes the change', async () => {
    const { user } = setup()
    await user.click(row('describe_pod'))
    await user.click(row('describe_pod'))
    expect(screen.queryByText(/^\d+ changes?$/)).not.toBeInTheDocument()
  })

  test('enabling an action asks first, naming it, and says it will run without asking in auto mode', async () => {
    const { user } = setup('auto')
    await user.click(row('scale_deployment'))
    await user.click(row('patch_resources'))
    await user.click(screen.getByRole('button', { name: 'Save permissions' }))
    const dialog = await screen.findByRole('dialog')
    expect(api.putPermissions).not.toHaveBeenCalled()
    expect(dialog).toHaveTextContent('SAGE will be allowed to run: scale_deployment, patch_resources')
    expect(dialog).toHaveTextContent('These will run without asking.')
    expect(dialog).not.toHaveTextContent('restart_pod')
  })

  test('in manual mode the confirmation says each fix will wait for approval', async () => {
    const { user } = setup('manual')
    await user.click(row('scale_deployment'))
    await user.click(screen.getByRole('button', { name: 'Save permissions' }))
    expect(await screen.findByRole('dialog')).toHaveTextContent('Each fix will wait for approval.')
  })

  test('cancelling the confirmation keeps the selection and sends nothing', async () => {
    const { user } = setup()
    await user.click(row('scale_deployment'))
    await user.click(screen.getByRole('button', { name: 'Save permissions' }))
    await user.click(await screen.findByRole('button', { name: 'Cancel' }))
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    expect(api.putPermissions).not.toHaveBeenCalled()
    expect(row('scale_deployment')).toBeChecked()
  })

  test('confirming sends only the names that are ON, resets the baseline and says Saved', async () => {
    const response = permissions({
      actions: [
        { name: 'restart_pod', enabled: true, effective: 'approval' },
        { name: 'scale_deployment', enabled: true, effective: 'approval' },
        { name: 'patch_resources', enabled: false, effective: 'disabled' },
        { name: 'rollback_deployment', enabled: true, effective: 'approval' },
      ],
    })
    api.putPermissions.mockResolvedValue(response)
    const { user } = setup()
    await user.click(row('scale_deployment'))
    await user.click(screen.getByRole('button', { name: 'Save permissions' }))
    await user.click(await screen.findByRole('button', { name: 'Allow and save' }))
    expect(api.putPermissions).toHaveBeenCalledWith({
      enabled_actions: ['restart_pod', 'scale_deployment', 'rollback_deployment'],
      enabled_read_tools: ['get_pod_logs', 'get_pod_events', 'describe_pod'],
    })
    expect(await screen.findByRole('status')).toHaveTextContent('Saved')
    expect(screen.queryByRole('button', { name: 'Save permissions' })).not.toBeInTheDocument()
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    // The new baseline: Discard has nothing to go back to, and toggling off is a change again.
    await user.click(row('scale_deployment'))
    expect(screen.getByText('1 change')).toBeInTheDocument()
  })

  test('disabling an action saves without a dialog', async () => {
    api.putPermissions.mockResolvedValue(permissions())
    const { user } = setup()
    await user.click(row('restart_pod'))
    await user.click(screen.getByRole('button', { name: 'Save permissions' }))
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    expect(api.putPermissions).toHaveBeenCalledWith({
      enabled_actions: ['rollback_deployment'],
      enabled_read_tools: ['get_pod_logs', 'get_pod_events', 'describe_pod'],
    })
  })

  test('enabling a read tool needs no confirmation', async () => {
    api.putPermissions.mockResolvedValue(permissions())
    const { user } = setup()
    await user.click(row('describe_deployment'))
    await user.click(screen.getByRole('button', { name: 'Save permissions' }))
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    expect(api.putPermissions.mock.calls[0][0].enabled_read_tools).toContain('describe_deployment')
  })

  test('an unknown-name error shows the server message and keeps the edits', async () => {
    api.putPermissions.mockRejectedValue(new ApiError(400, 'unknown_permission', 'unknown action: nuke_cluster'))
    const { user } = setup()
    await user.click(row('restart_pod'))
    await user.click(screen.getByRole('button', { name: 'Save permissions' }))
    expect(await screen.findByRole('alert')).toHaveTextContent('unknown action: nuke_cluster')
    expect(row('restart_pod')).not.toBeChecked()
    expect(screen.getByRole('button', { name: 'Save permissions' })).toBeEnabled()
  })
})

describe('viewer', () => {
  test('sees the notice, every row disabled and no save bar', async () => {
    const { user } = setup('manual', permissions(), viewer)
    expect(screen.getByRole('note')).toHaveTextContent('Only admins can change settings.')
    const floor = ['delete_pvc', 'scale_to_zero', 'delete_node']
    for (const box of screen.getAllByRole('checkbox')) {
      // Floor rows are locked rather than disabled, so they stay reachable.
      if (floor.includes(box.closest('label')?.querySelector('span span')?.textContent ?? '')) continue
      expect(box).toBeDisabled()
    }
    await user.click(row('scale_deployment'))
    expect(row('scale_deployment')).not.toBeChecked()
    expect(screen.queryByRole('button', { name: 'Save permissions' })).not.toBeInTheDocument()
  })
})

describe('focus and status', () => {
  test('the status region is always in the page, visually hidden while empty', () => {
    setup()
    const status = screen.getByRole('status')
    expect(status).toHaveTextContent('')
    expect(status).toHaveClass('sr-only')
  })

  test('Saved is shown, no longer hidden, and takes focus after a save removes the save bar', async () => {
    api.putPermissions.mockResolvedValue(permissions())
    const { user } = setup()
    await user.click(row('restart_pod'))
    await user.click(screen.getByRole('button', { name: 'Save permissions' }))
    const status = await screen.findByText('Saved')
    expect(status).not.toHaveClass('sr-only')
    expect(status).toHaveFocus()
  })

  test('the Saved line is scrolled into view with the least movement, not jumped to the top', async () => {
    const scrollIntoView = jest.fn()
    Element.prototype.scrollIntoView = scrollIntoView
    const focus = jest.spyOn(HTMLElement.prototype, 'focus')
    try {
      api.putPermissions.mockResolvedValue(permissions())
      const { user } = setup()
      await user.click(row('restart_pod'))
      await user.click(screen.getByRole('button', { name: 'Save permissions' }))
      const status = await screen.findByText('Saved')
      expect(scrollIntoView).toHaveBeenCalledWith({ block: 'nearest' })
      expect(scrollIntoView.mock.contexts).toContain(status)
      expect(focus.mock.contexts.some((el, i) => el === status && (focus.mock.calls[i][0] as FocusOptions)?.preventScroll === true)).toBe(true)
    } finally {
      focus.mockRestore()
      delete (Element.prototype as { scrollIntoView?: unknown }).scrollIntoView
    }
  })

  test('the same after confirming a newly enabled action', async () => {
    api.putPermissions.mockResolvedValue(permissions())
    const { user } = setup()
    await user.click(row('scale_deployment'))
    await user.click(screen.getByRole('button', { name: 'Save permissions' }))
    await user.click(await screen.findByRole('button', { name: 'Allow and save' }))
    expect(await screen.findByText('Saved')).toHaveFocus()
  })

  test('Discard, which removes the save bar, moves focus to the summary sentence', async () => {
    const { user } = setup()
    await user.click(row('describe_pod'))
    await user.click(screen.getByRole('button', { name: 'Discard' }))
    expect(screen.getByText('In manual mode SAGE holds every enabled fix for approval; disabled ones are skipped.')).toHaveFocus()
  })
})
