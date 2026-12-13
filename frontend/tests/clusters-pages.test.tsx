import { render, screen } from '@testing-library/react'
import '@testing-library/jest-dom'
import ClusterDetailPage from '@/app/(app)/clusters/[id]/page'
import NewClusterPage from '@/app/(app)/clusters/new/page'
import ClustersPage from '@/app/(app)/clusters/page'
import { ApiError } from '@/lib/api'
import { getMe } from '@/lib/api-server'
import { loadClusters, loadOrRedirect } from '@/lib/incident-data'
import { admin, inCluster, Shell, viewer } from './shell-fixtures'

class Redirect extends Error {
  constructor(readonly to: string) {
    super(`NEXT_REDIRECT ${to}`)
  }
}
class NotFound extends Error {}
jest.mock('next/navigation', () => ({
  redirect: (to: string) => {
    throw new Redirect(to)
  },
  notFound: () => {
    throw new NotFound('NEXT_NOT_FOUND')
  },
  usePathname: () => '/clusters',
  useRouter: () => ({ replace: jest.fn(), refresh: jest.fn(), push: jest.fn() }),
  useSearchParams: () => new URLSearchParams(),
}))
jest.mock('@/lib/api-server', () => ({ getMe: jest.fn() }))
jest.mock('@/lib/incident-data', () => ({ loadClusters: jest.fn(), loadOrRedirect: jest.fn(), serverNow: () => Date.parse('2026-11-12T10:00:30Z') }))

const me = jest.mocked(getMe)
const load = jest.mocked(loadOrRedirect)
const list = jest.mocked(loadClusters)

async function show(element: Promise<React.ReactNode> | React.ReactNode) {
  render(<Shell>{await element}</Shell>)
}

beforeEach(() => jest.resetAllMocks())

describe('/clusters', () => {
  test('signed out goes to sign-in without loading anything', async () => {
    me.mockResolvedValue(null)
    await expect(ClustersPage()).rejects.toMatchObject({ to: '/sign-in' })
    expect(list).not.toHaveBeenCalled()
  })

  test('a null list (an unset Go slice) is an empty list', async () => {
    me.mockResolvedValue(admin)
    list.mockResolvedValue({ data: null })
    await show(ClustersPage())
    expect(screen.getByText(/No clusters connected yet\./)).toBeInTheDocument()
    expect(screen.getByRole('link', { name: 'Connect a cluster' })).toBeInTheDocument()
    expect(list).toHaveBeenCalledTimes(1)
  })

  test('lists the clusters', async () => {
    me.mockResolvedValue(viewer)
    list.mockResolvedValue({ data: [inCluster] })
    await show(ClustersPage())
    expect(screen.getByRole('link', { name: 'sage-kind' })).toHaveAttribute('href', '/clusters/home')
    expect(screen.queryByRole('link', { name: 'Connect a cluster' })).not.toBeInTheDocument()
  })

  test('a failed load shows the error with a retry link, and keeps the header', async () => {
    me.mockResolvedValue(admin)
    list.mockResolvedValue({ error: new ApiError(502, 'unknown', 'Bad Gateway') })
    await show(ClustersPage())
    expect(screen.getByRole('heading', { level: 1, name: 'Clusters' })).toBeInTheDocument()
    expect(screen.getByRole('alert')).toHaveTextContent('SAGE could not load clusters.')
    expect(screen.getByRole('link', { name: 'Try again' })).toHaveAttribute('href', '/clusters')
  })
})

describe('/clusters/[id]', () => {
  const params = (id: string) => ({ params: Promise.resolve({ id }) })

  test('signed out goes to sign-in', async () => {
    me.mockResolvedValue(null)
    await expect(ClusterDetailPage(params('c2'))).rejects.toMatchObject({ to: '/sign-in' })
  })

  test('asks for the cluster by encoded id, marked as missing-able', async () => {
    me.mockResolvedValue(admin)
    load.mockResolvedValue({ data: inCluster })
    await show(ClusterDetailPage(params('a b')))
    expect(load).toHaveBeenCalledWith('/clusters/a%20b', { missing: true })
    expect(screen.getByRole('heading', { level: 1, name: 'sage-kind' })).toBeInTheDocument()
  })

  test('a cluster that is not there is the not-found page', async () => {
    me.mockResolvedValue(admin)
    load.mockImplementation(() => {
      throw new NotFound('NEXT_NOT_FOUND')
    })
    await expect(ClusterDetailPage(params('nope'))).rejects.toBeInstanceOf(NotFound)
  })

  test('a failed load shows the error with a retry link to the same cluster', async () => {
    me.mockResolvedValue(admin)
    load.mockResolvedValue({ error: new ApiError(500, 'internal', 'boom') })
    await show(ClusterDetailPage(params('c 2')))
    expect(screen.getByRole('alert')).toHaveTextContent('SAGE could not load this cluster.')
    expect(screen.getByRole('link', { name: 'Try again' })).toHaveAttribute('href', '/clusters/c%202')
  })
})

describe('/clusters/new', () => {
  test('signed out goes to sign-in', async () => {
    me.mockResolvedValue(null)
    await expect(NewClusterPage()).rejects.toMatchObject({ to: '/sign-in' })
  })

  test('an admin gets the wizard', async () => {
    me.mockResolvedValue(admin)
    await show(NewClusterPage())
    expect(screen.getByRole('heading', { level: 1, name: 'Connect a cluster' })).toBeInTheDocument()
    expect(screen.getByRole('textbox', { name: 'Name' })).toBeInTheDocument()
  })

  test('a viewer gets the admin-only notice', async () => {
    me.mockResolvedValue(viewer)
    await show(NewClusterPage())
    expect(screen.getByText('Only admins can connect clusters.')).toBeInTheDocument()
    expect(screen.queryByRole('textbox', { name: 'Name' })).not.toBeInTheDocument()
  })
})
