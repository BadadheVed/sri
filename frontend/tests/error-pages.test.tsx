import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { renderToStaticMarkup } from 'react-dom/server'
import '@testing-library/jest-dom'
import AppError from '@/app/(app)/error'
import AppNotFound from '@/app/(app)/not-found'
import RootError from '@/app/error'
import GlobalError from '@/app/global-error'
import RootNotFound from '@/app/not-found'
import { Shell } from './shell-fixtures'

// next/font only works inside the Next compiler.
jest.mock('next/font/google', () => ({
  Bricolage_Grotesque: () => ({ variable: 'font-display' }),
  Public_Sans: () => ({ variable: 'font-sans' }),
}))
jest.mock('next/navigation', () => ({
  usePathname: () => '/nope',
  useRouter: () => ({ replace: jest.fn(), refresh: jest.fn(), push: jest.fn() }),
  useSearchParams: () => new URLSearchParams(),
}))

const SECRET = 'connect ECONNREFUSED 10.0.0.7:5432 at Object.query (/srv/app/db.js:41:11)'
const boom = Object.assign(new Error(SECRET), { digest: 'abc123' })

describe('not found', () => {
  test('the public page says the page does not exist and links home', () => {
    render(<RootNotFound />)
    expect(screen.getByRole('heading', { level: 1, name: 'Page not found' })).toBeInTheDocument()
    expect(screen.getByText(/does not exist or has moved/)).toBeInTheDocument()
    expect(screen.getByRole('link', { name: 'Go to the home page' })).toHaveAttribute('href', '/')
    expect(screen.getByRole('main')).toHaveAttribute('id', 'main')
    expect(screen.getByRole('img', { name: 'SAGE' })).toBeInTheDocument()
  })

  test('inside the shell it keeps the page header and links to Overview', () => {
    render(
      <Shell>
        <AppNotFound />
      </Shell>,
    )
    expect(screen.getByRole('heading', { level: 1, name: 'Page not found' })).toBeInTheDocument()
    expect(screen.getByRole('link', { name: 'Go to Overview' })).toHaveAttribute('href', '/overview')
  })
})

describe.each([
  ['public error page', () => RootError],
  ['in-shell error page', () => AppError],
])('%s', (_name, pick) => {
  const Page = pick()

  test('says what happened in plain words with a Try again button, and nothing from the error itself', async () => {
    const retry = jest.fn()
    const view = (
      <Shell>
        <Page error={boom} unstable_retry={retry} />
      </Shell>
    )
    render(view)
    expect(screen.getByRole('heading', { level: 1, name: 'Something went wrong' })).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'Try again' }))
    expect(retry).toHaveBeenCalledTimes(1)
    expect(document.body).not.toHaveTextContent('ECONNREFUSED')
    expect(document.body).not.toHaveTextContent('db.js')
    expect(document.body).not.toHaveTextContent('at Object')
  })

  test('shows the digest so the person can quote it against the server log', () => {
    render(
      <Shell>
        <Page error={boom} unstable_retry={() => {}} />
      </Shell>,
    )
    expect(screen.getByText('abc123')).toBeInTheDocument()
  })

  test('works without a digest', () => {
    render(
      <Shell>
        <Page error={new Error('x')} unstable_retry={() => {}} />
      </Shell>,
    )
    expect(screen.queryByText(/reference/i)).not.toBeInTheDocument()
  })
})

describe('global error page', () => {
  test('is a whole document, since it replaces the root layout, with the same plain copy and no error text', () => {
    const html = renderToStaticMarkup(<GlobalError error={boom} unstable_retry={() => {}} />)
    expect(html.startsWith('<html')).toBe(true)
    expect(html).toContain('lang="en"')
    expect(html).toContain('Something went wrong')
    expect(html).toContain('Try again')
    expect(html).toContain('abc123')
    expect(html).not.toContain('ECONNREFUSED')
  })
})
