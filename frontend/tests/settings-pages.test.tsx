import { render, screen } from '@testing-library/react'
import '@testing-library/jest-dom'
import CredentialsPage from '@/app/(app)/settings/credentials/page'
import SettingsLayout from '@/app/(app)/settings/layout'
import SettingsIndex from '@/app/(app)/settings/page'
import PermissionsPage from '@/app/(app)/settings/permissions/page'
import RemediationPage from '@/app/(app)/settings/remediation/page'
import { ApiError } from '@/lib/api'
import { getMe } from '@/lib/api-server'
import { loadOrRedirect } from '@/lib/incident-data'
import { admin, Shell, viewer } from './shell-fixtures'

class Redirect extends Error {
  constructor(readonly to: string) {
    super(`NEXT_REDIRECT ${to}`)
  }
}
jest.mock('next/navigation', () => ({
  redirect: (to: string) => {
    throw new Redirect(to)
  },
  usePathname: () => '/settings/permissions',
  useRouter: () => ({ replace: jest.fn(), refresh: jest.fn(), push: jest.fn() }),
  useSearchParams: () => new URLSearchParams(),
}))
jest.mock('@/lib/api-server', () => ({ getMe: jest.fn() }))
jest.mock('@/lib/incident-data', () => ({ loadOrRedirect: jest.fn() }))
jest.mock('@/lib/api', () => ({ ...jest.requireActual('@/lib/api'), settings: {} }))

const me = jest.mocked(getMe)
const load = jest.mocked(loadOrRedirect)

const remediation = { mode: 'auto', max_auto_remediations: 5, source: 'stored' }
const permissions = {
  actions: [
    { name: 'restart_pod', enabled: true, effective: 'auto' },
    { name: 'patch_resources', enabled: false, effective: 'disabled' },
  ],
  read_tools: [{ name: 'get_pod_logs', enabled: true }],
  safety_floor: ['delete_pvc'],
}

function answer(map: Record<string, unknown>) {
  load.mockImplementation((async (path: string) => {
    const value = map[path]
    return value instanceof ApiError ? { error: value } : { data: value }
  }) as typeof loadOrRedirect)
}

async function show(element: Promise<React.ReactNode> | React.ReactNode, role = admin) {
  render(<Shell me={role}>{await element}</Shell>)
}

beforeEach(() => jest.resetAllMocks())

describe('layout', () => {
  test('one Settings heading, the sub-navigation and the page', async () => {
    await show(<SettingsLayout>{<p>tab body</p>}</SettingsLayout>)
    expect(screen.getByRole('heading', { level: 1, name: 'Settings' })).toBeInTheDocument()
    expect(screen.getByRole('navigation', { name: 'Settings' })).toBeInTheDocument()
    expect(screen.getByText('tab body')).toBeInTheDocument()
  })
})

describe('/settings', () => {
  test('goes to Mode and limits', async () => {
    await expect(SettingsIndex({ searchParams: Promise.resolve({}) })).rejects.toMatchObject({ to: '/settings/remediation' })
  })

  test('keeps the chosen cluster', async () => {
    await expect(SettingsIndex({ searchParams: Promise.resolve({ cluster: 'c2' }) })).rejects.toMatchObject({
      to: '/settings/remediation?cluster=c2',
    })
  })
})

describe('Mode and limits page', () => {
  test('passes the stored setting and the enabled actions down', async () => {
    answer({ '/settings/remediation': remediation, '/settings/permissions': permissions })
    await show(RemediationPage())
    expect(screen.getByRole('radio', { name: /Auto/ })).toBeChecked()
    expect(screen.getByText('Using the stored setting')).toBeInTheDocument()
  })

  test('says so when the backend fails', async () => {
    answer({ '/settings/remediation': new ApiError(502, 'backend_unreachable', 'x'), '/settings/permissions': permissions })
    await show(RemediationPage())
    expect(screen.getByRole('alert')).toHaveTextContent('SAGE could not reach its backend')
    expect(screen.queryByRole('radio')).not.toBeInTheDocument()
  })
})

describe('Permissions page', () => {
  test('uses the server mode for the chips', async () => {
    answer({ '/settings/remediation': remediation, '/settings/permissions': permissions })
    await show(PermissionsPage())
    expect(screen.getByText('Runs automatically')).toBeInTheDocument()
    expect(screen.getByText('In auto mode SAGE will run: restart_pod. It will hold or skip: patch_resources.')).toBeInTheDocument()
  })

  test('treats null lists as empty', async () => {
    answer({
      '/settings/remediation': remediation,
      '/settings/permissions': { actions: null, read_tools: null, safety_floor: null },
    })
    await show(PermissionsPage())
    expect(screen.getByText('In auto mode SAGE will run no fixes.')).toBeInTheDocument()
  })

  test('passes read_tools_enforced=false down, so the page can say the switches do nothing', async () => {
    answer({ '/settings/remediation': remediation, '/settings/permissions': { ...permissions, read_tools_enforced: false } })
    await show(PermissionsPage())
    expect(screen.getByText(/These switches are not in effect on this install/)).toBeInTheDocument()
  })

  test('shows no warning when read_tools_enforced is true or missing', async () => {
    answer({ '/settings/remediation': remediation, '/settings/permissions': { ...permissions, read_tools_enforced: true } })
    await show(PermissionsPage())
    expect(screen.queryByText(/not in effect on this install/)).not.toBeInTheDocument()
  })

  test('shows no warning from an older backend that sends no read_tools_enforced', async () => {
    answer({ '/settings/remediation': remediation, '/settings/permissions': permissions })
    await show(PermissionsPage())
    expect(screen.queryByText(/not in effect on this install/)).not.toBeInTheDocument()
  })

  test('says so when the backend fails', async () => {
    answer({ '/settings/remediation': remediation, '/settings/permissions': new ApiError(500, 'internal', 'x') })
    await show(PermissionsPage())
    expect(screen.getByRole('alert')).toBeInTheDocument()
  })
})

describe('API keys page', () => {
  const credentials = {
    storage_enabled: true,
    llm: { provider: 'anthropic', model: 'm', key: { set: false, last4: '', source: 'none' } },
    slack: { channel: '', bot_token: { set: false, last4: '', source: 'none' }, signing_secret: { set: false, last4: '', source: 'none' } },
    langfuse: { host: '', public_key: '', secret_key: { set: false, last4: '', source: 'none' } },
  }

  test('an admin gets the form', async () => {
    me.mockResolvedValue(admin)
    answer({ '/settings/credentials': credentials })
    await show(CredentialsPage())
    expect(screen.getAllByRole('region')).toHaveLength(3)
  })

  test('a viewer gets the notice and the backend is not asked', async () => {
    me.mockResolvedValue(viewer)
    await show(CredentialsPage(), viewer)
    expect(screen.getByRole('note')).toHaveTextContent('Only admins can view API keys and integrations.')
    expect(load).not.toHaveBeenCalled()
  })

  test('a 403 from the backend gets the same notice', async () => {
    me.mockResolvedValue(admin)
    answer({ '/settings/credentials': new ApiError(403, 'forbidden', 'forbidden') })
    await show(CredentialsPage())
    expect(screen.getByRole('note')).toHaveTextContent('Only admins can view API keys and integrations.')
  })

  test('another failure is a reload message', async () => {
    me.mockResolvedValue(admin)
    answer({ '/settings/credentials': new ApiError(500, 'internal', 'x') })
    await show(CredentialsPage())
    expect(screen.getByRole('alert')).toBeInTheDocument()
  })

  test('no session goes to sign-in', async () => {
    me.mockResolvedValue(null)
    await expect(CredentialsPage()).rejects.toMatchObject({ to: '/sign-in' })
  })
})
