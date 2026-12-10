import { cleanup, render, screen, within } from '@testing-library/react'
import '@testing-library/jest-dom'
import { Sidebar } from '@/components/shell/Sidebar'
import type { Cluster } from '@/lib/types'
import { inCluster, Shell, stagingCluster } from './shell-fixtures'

const mockRouter = { replace: jest.fn(), refresh: jest.fn(), push: jest.fn() }
let mockPathname = '/overview'
let mockSearch = new URLSearchParams()

jest.mock('next/navigation', () => ({
  usePathname: () => mockPathname,
  useRouter: () => mockRouter,
  useSearchParams: () => mockSearch,
}))
jest.mock('@/lib/api', () => ({
  ...jest.requireActual('@/lib/api'),
  auth: { logout: jest.fn() },
}))

function setup(clusters: Cluster[] = [inCluster, stagingCluster]) {
  render(
    <Shell clusters={clusters}>
      <Sidebar />
    </Shell>,
  )
  return within(screen.getByRole('navigation', { name: 'Main' }))
}

beforeEach(() => {
  mockPathname = '/overview'
  mockSearch = new URLSearchParams()
})

describe('Sidebar', () => {
  test('lists the six screens in order, with visible text', () => {
    const nav = setup()
    expect(nav.getAllByRole('link').map((a) => a.textContent)).toEqual([
      'Overview',
      'Incidents',
      'Topology',
      'Ask SAGE',
      'Clusters',
      'Settings',
    ])
  })

  test('puts the cluster switcher on top, the nav after it and the user menu last', () => {
    setup()
    const rail = screen.getByRole('complementary', { name: 'Sidebar' })
    const switcher = within(rail).getByRole('combobox', { name: 'Cluster' })
    const nav = within(rail).getByRole('navigation', { name: 'Main' })
    const signOut = within(rail).getByRole('button', { name: 'Sign out' })
    const before = (a: Element, b: Element) => a.compareDocumentPosition(b) & Node.DOCUMENT_POSITION_FOLLOWING
    expect(before(switcher, nav)).toBeTruthy()
    expect(before(nav, signOut)).toBeTruthy()
  })

  test('the logo links to the overview of the active cluster', () => {
    setup()
    expect(screen.getByRole('link', { name: 'SAGE' })).toHaveAttribute('href', '/overview?cluster=home')
  })

  describe('active item', () => {
    test.each([
      ['/overview', 'Overview'],
      ['/incidents', 'Incidents'],
      ['/topology', 'Topology'],
      ['/chat', 'Ask SAGE'],
      ['/clusters', 'Clusters'],
      ['/settings', 'Settings'],
    ])('%s marks %s with aria-current="page" and nothing else', (path, name) => {
      mockPathname = path
      const nav = setup()
      expect(nav.getByRole('link', { name })).toHaveAttribute('aria-current', 'page')
      expect(nav.getAllByRole('link').filter((a) => a.hasAttribute('aria-current'))).toHaveLength(1)
    })

    test.each([
      ['/incidents/3f9a-77', 'Incidents'],
      ['/settings/permissions', 'Settings'],
      ['/clusters/c2/edit', 'Clusters'],
    ])('a nested path %s keeps %s active', (path, name) => {
      mockPathname = path
      expect(setup().getByRole('link', { name })).toHaveAttribute('aria-current', 'page')
    })

    test('matches whole segments: /incidents-archive is not Incidents', () => {
      mockPathname = '/incidents-archive'
      const nav = setup()
      expect(nav.getAllByRole('link').filter((a) => a.hasAttribute('aria-current'))).toHaveLength(0)
    })

    test('is not shown by colour alone: heavier weight and a left rule', () => {
      mockPathname = '/incidents'
      const nav = setup()
      const active = nav.getByRole('link', { name: 'Incidents' })
      const idle = nav.getByRole('link', { name: 'Overview' })
      expect(active).toHaveClass('font-semibold', 'border-accent')
      expect(idle).not.toHaveClass('font-semibold')
      expect(idle).toHaveClass('border-transparent')
    })
  })

  describe('cluster parameter', () => {
    test('every screen, Clusters and Settings included, carries the active cluster', () => {
      mockSearch = new URLSearchParams('cluster=c2')
      const nav = setup()
      expect(nav.getByRole('link', { name: 'Overview' })).toHaveAttribute('href', '/overview?cluster=c2')
      expect(nav.getByRole('link', { name: 'Incidents' })).toHaveAttribute('href', '/incidents?cluster=c2')
      expect(nav.getByRole('link', { name: 'Topology' })).toHaveAttribute('href', '/topology?cluster=c2')
      expect(nav.getByRole('link', { name: 'Clusters' })).toHaveAttribute('href', '/clusters?cluster=c2')
      expect(nav.getByRole('link', { name: 'Settings' })).toHaveAttribute('href', '/settings?cluster=c2')
    })

    test('visiting Clusters and then Overview keeps the same active cluster', () => {
      mockSearch = new URLSearchParams('cluster=c2')
      mockPathname = '/incidents'
      const first = setup()
      const clustersHref = first.getByRole('link', { name: 'Clusters' }).getAttribute('href') as string
      cleanup()

      // Follow the link: the new page's URL is exactly that href.
      const [path, query] = clustersHref.split('?')
      mockPathname = path
      mockSearch = new URLSearchParams(query)
      const second = setup()
      expect(screen.getByRole('combobox', { name: 'Cluster' })).toHaveValue('c2')
      expect(second.getByRole('link', { name: 'Overview' })).toHaveAttribute('href', '/overview?cluster=c2')
    })

    test('without ?cluster= the links carry the resolved (in-cluster) cluster', () => {
      const nav = setup([stagingCluster, inCluster])
      expect(nav.getByRole('link', { name: 'Overview' })).toHaveAttribute('href', '/overview?cluster=home')
    })

    test('an unknown ?cluster= is replaced by the resolved cluster, not copied forward', () => {
      mockSearch = new URLSearchParams('cluster=deleted')
      const nav = setup()
      expect(nav.getByRole('link', { name: 'Incidents' })).toHaveAttribute('href', '/incidents?cluster=home')
    })

    test('with no clusters the links are bare', () => {
      const nav = setup([])
      expect(nav.getByRole('link', { name: 'Overview' })).toHaveAttribute('href', '/overview')
    })

    test('other query parameters on the current page are not carried to other screens', () => {
      mockSearch = new URLSearchParams('cluster=c2&state=denied')
      const nav = setup()
      expect(nav.getByRole('link', { name: 'Incidents' })).toHaveAttribute('href', '/incidents?cluster=c2')
    })
  })
})
