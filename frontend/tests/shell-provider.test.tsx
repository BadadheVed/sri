import { render, renderHook, screen } from '@testing-library/react'
import '@testing-library/jest-dom'
import { useShell } from '@/components/shell/ShellProvider'
import { admin, inCluster, makeCluster, Shell, stagingCluster, viewer } from './shell-fixtures'

let mockSearch = new URLSearchParams()

jest.mock('next/navigation', () => ({
  useSearchParams: () => mockSearch,
}))

function shellValue(props: Omit<React.ComponentProps<typeof Shell>, 'children'> = {}) {
  const { result } = renderHook(() => useShell(), {
    wrapper: ({ children }) => <Shell {...props}>{children}</Shell>,
  })
  return result.current
}

beforeEach(() => {
  mockSearch = new URLSearchParams()
})

describe('ShellProvider', () => {
  test('exposes the signed-in user and the cluster list', () => {
    const value = shellValue({ me: admin, clusters: [inCluster, stagingCluster] })
    expect(value.me).toBe(admin)
    expect(value.clusters).toEqual([inCluster, stagingCluster])
  })

  test('derives the active cluster from ?cluster=', () => {
    mockSearch = new URLSearchParams('cluster=c2')
    expect(shellValue().activeCluster).toBe(stagingCluster)
  })

  test('falls back to the in-cluster cluster when the parameter is missing or unknown', () => {
    expect(shellValue({ clusters: [stagingCluster, inCluster] }).activeCluster).toBe(inCluster)
    mockSearch = new URLSearchParams('cluster=deleted')
    expect(shellValue({ clusters: [stagingCluster, inCluster] }).activeCluster).toBe(inCluster)
  })

  test('falls back to the first cluster when none is in-cluster, and to null when there are none', () => {
    const other = makeCluster({ id: 'c3' })
    expect(shellValue({ clusters: [stagingCluster, other] }).activeCluster).toBe(stagingCluster)
    expect(shellValue({ clusters: [] }).activeCluster).toBeNull()
  })

  test('isAdmin follows the role', () => {
    expect(shellValue({ me: admin }).isAdmin).toBe(true)
    expect(shellValue({ me: viewer }).isAdmin).toBe(false)
  })

  test('says whether the cluster list could be loaded', () => {
    expect(shellValue().clustersUnavailable).toBe(false)
    expect(shellValue({ clusters: [], clustersUnavailable: true }).clustersUnavailable).toBe(true)
  })

  test('the active cluster follows the URL when it changes', () => {
    function Name() {
      return <p>{useShell().activeCluster?.name}</p>
    }
    mockSearch = new URLSearchParams('cluster=home')
    const { rerender } = render(
      <Shell>
        <Name />
      </Shell>,
    )
    expect(screen.getByText('sage-kind')).toBeInTheDocument()

    mockSearch = new URLSearchParams('cluster=c2')
    rerender(
      <Shell>
        <Name />
      </Shell>,
    )
    expect(screen.getByText('staging-eu')).toBeInTheDocument()
  })
})

describe('useShell', () => {
  test('throws a clear error outside the provider', () => {
    const error = jest.spyOn(console, 'error').mockImplementation(() => {})
    expect(() => renderHook(() => useShell())).toThrow('useShell must be used inside <ShellProvider>')
    error.mockRestore()
  })
})
