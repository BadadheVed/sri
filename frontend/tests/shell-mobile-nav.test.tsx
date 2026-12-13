import { render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import '@testing-library/jest-dom'
import { MobileNav } from '@/components/shell/MobileNav'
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

function tree(clusters: Cluster[] = [inCluster, stagingCluster], clustersUnavailable?: boolean) {
  return (
    <Shell clusters={clusters} clustersUnavailable={clustersUnavailable}>
      <MobileNav />
    </Shell>
  )
}

function setup(clusters?: Cluster[], clustersUnavailable?: boolean) {
  const events = userEvent.setup()
  const view = render(tree(clusters, clustersUnavailable))
  return { events, ...view }
}

const toggle = () => screen.getByRole('button', { name: /menu/i })

beforeEach(() => {
  mockPathname = '/overview'
  mockSearch = new URLSearchParams()
})

describe('MobileNav top bar', () => {
  test('shows the logo, the active cluster name and a Menu button', () => {
    mockSearch = new URLSearchParams('cluster=c2')
    setup()
    expect(screen.getByRole('link', { name: 'SAGE' })).toHaveAttribute('href', '/overview?cluster=c2')
    expect(screen.getByText('staging-eu')).toBeInTheDocument()
    expect(toggle()).toHaveTextContent('Menu')
  })

  test('the logo link is at least 40px tall, so it is a fair touch target', () => {
    setup()
    const link = screen.getByRole('link', { name: 'SAGE' })
    expect(link).toHaveClass('min-h-10')
    expect(link).toHaveClass('inline-flex')
  })

  test('the cluster name is not a paragraph, so the base 68ch cap cannot keep Menu off the right edge', () => {
    setup()
    expect(screen.getByText('sage-kind').tagName).toBe('SPAN')
  })

  test('names the in-cluster cluster when the URL names none', () => {
    setup([stagingCluster, inCluster])
    expect(screen.getByText('sage-kind')).toBeInTheDocument()
  })

  test('says so when there is no cluster to name', () => {
    setup([])
    expect(screen.getByText('No clusters yet')).toBeInTheDocument()
  })

  test('says so when the cluster list could not be loaded', () => {
    setup([], true)
    expect(screen.getByText('Clusters unavailable')).toBeInTheDocument()
  })

  test('the toggle is a plain button that starts collapsed and points at its panel', () => {
    setup()
    expect(toggle()).toHaveAttribute('type', 'button')
    expect(toggle()).toHaveAttribute('aria-expanded', 'false')
    expect(toggle()).toHaveAttribute('aria-controls')
    expect(screen.queryByRole('navigation')).not.toBeInTheDocument()
  })
})

describe('MobileNav disclosure', () => {
  test('opening flips aria-expanded and reveals the panel that aria-controls names', async () => {
    const { events } = setup()
    await events.click(toggle())

    expect(toggle()).toHaveAttribute('aria-expanded', 'true')
    const panel = document.getElementById(toggle().getAttribute('aria-controls') as string)
    expect(panel).not.toBeNull()
    expect(within(panel as HTMLElement).getByRole('navigation', { name: 'Main' })).toBeInTheDocument()
  })

  test('the panel holds the same six links, the cluster switcher and the user menu', async () => {
    const { events } = setup()
    await events.click(toggle())

    const nav = within(screen.getByRole('navigation', { name: 'Main' }))
    expect(nav.getAllByRole('link').map((a) => a.textContent)).toEqual([
      'Overview',
      'Incidents',
      'Topology',
      'Ask SAGE',
      'Clusters',
      'Settings',
    ])
    expect(screen.getByRole('combobox', { name: 'Cluster' })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Sign out' })).toBeInTheDocument()
    expect(screen.getByText('Ada Lovelace')).toBeInTheDocument()
  })

  test('marks the current screen and carries the cluster like the rail does', async () => {
    mockPathname = '/incidents/abc'
    mockSearch = new URLSearchParams('cluster=c2')
    const { events } = setup()
    await events.click(toggle())

    const nav = within(screen.getByRole('navigation', { name: 'Main' }))
    expect(nav.getByRole('link', { name: 'Incidents' })).toHaveAttribute('aria-current', 'page')
    expect(nav.getByRole('link', { name: 'Incidents' })).toHaveAttribute('href', '/incidents?cluster=c2')
    expect(nav.getByRole('link', { name: 'Settings' })).toHaveAttribute('href', '/settings?cluster=c2')
  })

  test('the second press collapses it again', async () => {
    const { events } = setup()
    await events.click(toggle())
    await events.click(toggle())
    expect(toggle()).toHaveAttribute('aria-expanded', 'false')
    expect(screen.queryByRole('navigation')).not.toBeInTheDocument()
  })

  test('Escape closes the panel and returns focus to the toggle', async () => {
    const { events } = setup()
    await events.click(toggle())
    await events.click(screen.getByRole('combobox', { name: 'Cluster' }))
    await events.keyboard('{Escape}')

    expect(toggle()).toHaveAttribute('aria-expanded', 'false')
    expect(toggle()).toHaveFocus()
  })

  test('choosing a screen closes the panel', async () => {
    const { events } = setup()
    await events.click(toggle())
    await events.click(screen.getByRole('link', { name: 'Incidents' }))
    expect(toggle()).toHaveAttribute('aria-expanded', 'false')
  })

  test('navigating by any other route (a new path or a new cluster) closes the panel', async () => {
    const { events, rerender } = setup()
    await events.click(toggle())
    expect(toggle()).toHaveAttribute('aria-expanded', 'true')

    mockSearch = new URLSearchParams('cluster=c2')
    rerender(tree())
    expect(toggle()).toHaveAttribute('aria-expanded', 'false')

    await events.click(toggle())
    expect(toggle()).toHaveAttribute('aria-expanded', 'true')
    mockPathname = '/clusters'
    rerender(tree())
    expect(toggle()).toHaveAttribute('aria-expanded', 'false')
  })

  test('coming back to the page it was opened on does not reopen it', async () => {
    const { events, rerender } = setup()
    await events.click(toggle())

    mockPathname = '/clusters'
    rerender(tree())
    mockPathname = '/overview'
    rerender(tree())
    expect(toggle()).toHaveAttribute('aria-expanded', 'false')
  })

  test('re-renders without navigation keep it open', async () => {
    const { events, rerender } = setup()
    await events.click(toggle())
    rerender(tree())
    expect(toggle()).toHaveAttribute('aria-expanded', 'true')
  })
})
