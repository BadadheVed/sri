import { render, screen, within } from '@testing-library/react'
import '@testing-library/jest-dom'
import AppLayout from '@/app/(app)/layout'
import { ApiError } from '@/lib/api'
import { getMe, serverRequest } from '@/lib/api-server'
import type { Cluster } from '@/lib/types'
import { admin, inCluster, stagingCluster } from './shell-fixtures'

// Next's redirect() throws to stop rendering; do the same so a test sees the target.
class Redirect extends Error {
  constructor(readonly to: string) {
    super(`NEXT_REDIRECT ${to}`)
  }
}

const mockRouter = { replace: jest.fn(), refresh: jest.fn(), push: jest.fn() }
let mockSearch = new URLSearchParams()

jest.mock('next/navigation', () => ({
  redirect: (to: string) => {
    throw new Redirect(to)
  },
  usePathname: () => '/overview',
  useRouter: () => mockRouter,
  useSearchParams: () => mockSearch,
}))
jest.mock('@/lib/api-server', () => ({ getMe: jest.fn(), serverRequest: jest.fn() }))
jest.mock('@/lib/api', () => ({
  ...jest.requireActual('@/lib/api'),
  auth: { logout: jest.fn() },
}))

const me = getMe as jest.MockedFunction<typeof getMe>
const request = serverRequest as jest.MockedFunction<typeof serverRequest>

const UNREACHABLE = 'SAGE could not reach its backend. Check that it is running, then reload this page.'
const FAILED = 'SAGE could not load the cluster list. Reload this page, and check the backend log if it keeps happening.'

async function renderLayout(children: React.ReactNode = <p>page body</p>) {
  render(await AppLayout({ children }))
}

// jsdom applies no CSS, so the rail and the mobile bar are both "visible" here.
const rail = () => screen.getByRole('complementary', { name: 'Sidebar' })

function clustersReply(value: Cluster[] | null) {
  request.mockImplementation(async (path: string) => {
    if (path === '/clusters') return value
    throw new Error(`unexpected request ${path}`)
  })
}

beforeEach(() => {
  jest.resetAllMocks()
  mockSearch = new URLSearchParams()
  me.mockResolvedValue(admin)
  clustersReply([inCluster, stagingCluster])
})

describe('app layout', () => {
  describe('signed out', () => {
    test('sends a visitor whose cookie has expired to /sign-in', async () => {
      me.mockResolvedValue(null)
      await expect(AppLayout({ children: <p>secret</p> })).rejects.toMatchObject({ to: '/sign-in' })
    })

    test('does not even ask for clusters', async () => {
      me.mockResolvedValue(null)
      await expect(AppLayout({ children: null })).rejects.toBeInstanceOf(Redirect)
      expect(request).not.toHaveBeenCalled()
    })
  })

  describe('structure', () => {
    test('asks for the cluster list once, through the server client', async () => {
      await renderLayout()
      expect(request).toHaveBeenCalledTimes(1)
      expect(request).toHaveBeenCalledWith('/clusters')
    })

    test('renders the page inside <main id="main">', async () => {
      await renderLayout(<p>page body</p>)
      const main = screen.getByRole('main')
      expect(main).toHaveAttribute('id', 'main')
      expect(main).toHaveAttribute('tabindex', '-1')
      expect(within(main).getByText('page body')).toBeInTheDocument()
    })

    test('caps the content width, except for a page that opts in with data-wide-page', async () => {
      await renderLayout(<div data-wide-page>wide</div>)
      const main = screen.getByRole('main')
      expect(main).toHaveClass('max-w-[1120px]')
      expect(main).toHaveClass('has-[[data-wide-page]]:max-w-none')
      // A wide page gets a viewport-high column, so a notice above it shrinks the page instead of pushing it off screen.
      expect(main).toHaveClass('has-[[data-wide-page]]:lg:h-dvh')
      expect(main).toHaveClass('has-[[data-wide-page]]:lg:flex')
      expect(main).toHaveClass('has-[[data-wide-page]]:lg:flex-col')
      expect(main.querySelector('[data-wide-page]')).not.toBeNull()
    })

    test('the skip link comes first in the document and targets that main', async () => {
      await renderLayout()
      const links = screen.getAllByRole('link')
      expect(links[0]).toHaveAccessibleName('Skip to content')
      expect(links[0]).toHaveAttribute('href', '#main')
      expect(document.querySelector(links[0].getAttribute('href') as string)).toBe(screen.getByRole('main'))
    })

    test('has the rail (switcher, nav, user) and the mobile top bar, and one main landmark', async () => {
      await renderLayout()
      const rail = screen.getByRole('complementary', { name: 'Sidebar' })
      expect(within(rail).getByRole('combobox', { name: 'Cluster' })).toHaveValue('home')
      expect(within(rail).getByRole('navigation', { name: 'Main' })).toBeInTheDocument()
      expect(within(rail).getByText('Ada Lovelace')).toBeInTheDocument()
      expect(screen.getByRole('button', { name: /menu/i })).toHaveAttribute('aria-expanded', 'false')
      expect(screen.getAllByRole('main')).toHaveLength(1)
    })

    test('lists the fetched clusters in the switcher and follows ?cluster=', async () => {
      mockSearch = new URLSearchParams('cluster=c2')
      await renderLayout()
      expect(screen.getByRole('combobox', { name: 'Cluster' })).toHaveValue('c2')
      expect(screen.getAllByRole('option').map((o) => o.textContent)).toEqual([
        'sage-kind (development)',
        'staging-eu (staging)',
      ])
    })

    test('a null cluster list (an unset Go slice) counts as empty, with no banner', async () => {
      clustersReply(null)
      await renderLayout()
      expect(within(rail()).getByText('No clusters yet')).toBeInTheDocument()
      expect(screen.queryByText(UNREACHABLE)).not.toBeInTheDocument()
    })

    test('shows no banner when everything loaded', async () => {
      await renderLayout()
      expect(screen.queryByText(/could not/i)).not.toBeInTheDocument()
    })
  })

  describe('when the cluster list cannot be loaded', () => {
    test.each([502, 503, 504])('a %i says the backend is unreachable, and the page still renders', async (status) => {
      request.mockRejectedValue(new ApiError(status, 'backend_unreachable', 'proxy text'))
      await renderLayout()
      expect(within(screen.getByRole('main')).getByText(UNREACHABLE)).toBeInTheDocument()
      expect(screen.getByText('page body')).toBeInTheDocument()
      expect(screen.getByRole('navigation', { name: 'Main' })).toBeInTheDocument()
    })

    test('another API error says the list failed to load', async () => {
      request.mockRejectedValue(new ApiError(500, 'internal', 'boom'))
      await renderLayout()
      expect(within(screen.getByRole('main')).getByText(FAILED)).toBeInTheDocument()
      expect(screen.getByText('page body')).toBeInTheDocument()
    })

    test('the switcher says the list is unavailable instead of claiming there are no clusters', async () => {
      request.mockRejectedValue(new ApiError(502, 'backend_unreachable', 'proxy text'))
      await renderLayout()
      expect(within(rail()).getByText('Clusters unavailable')).toBeInTheDocument()
      expect(screen.queryByText('No clusters yet')).not.toBeInTheDocument()
    })

    test('an error that is not an API error is a bug, not a banner: it is rethrown', async () => {
      // Next signals "this route is dynamic" to the layout by throwing from headers().
      // Swallowing that would turn a dynamic page into a static one.
      request.mockRejectedValue(new TypeError('dynamic usage'))
      await expect(AppLayout({ children: null })).rejects.toThrow('dynamic usage')
    })
  })

  describe('when the backend cannot say who is signed in', () => {
    test('renders a plain page with the notice, not the shell, and does not redirect', async () => {
      me.mockRejectedValue(new ApiError(502, 'backend_unreachable', 'proxy text'))
      await renderLayout()
      expect(screen.getByRole('main')).toHaveTextContent(UNREACHABLE)
      expect(screen.queryByText('page body')).not.toBeInTheDocument()
      expect(screen.queryByRole('navigation')).not.toBeInTheDocument()
      expect(request).not.toHaveBeenCalled()
    })

    test('a server error says the backend failed', async () => {
      me.mockRejectedValue(new ApiError(500, 'internal', 'boom'))
      await renderLayout()
      expect(screen.getByRole('main')).toHaveTextContent(
        'SAGE hit an error on the server. Reload this page, and check the backend log if it keeps happening.',
      )
    })

    test('anything that is not an API error is rethrown', async () => {
      me.mockRejectedValue(new TypeError('dynamic usage'))
      await expect(AppLayout({ children: null })).rejects.toThrow('dynamic usage')
    })
  })
})

// Every screen is real now (tests/incidents-*, tests/clusters-*, tests/settings-*); no route skeletons are left.
