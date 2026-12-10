import { render, screen } from '@testing-library/react'
import '@testing-library/jest-dom'
import { SettingsNav } from '@/components/settings/SettingsNav'
import { Shell } from './shell-fixtures'

let mockPathname = '/settings/remediation'
jest.mock('next/navigation', () => ({
  usePathname: () => mockPathname,
  useRouter: () => ({ replace: jest.fn(), refresh: jest.fn(), push: jest.fn() }),
  useSearchParams: () => new URLSearchParams('cluster=c2'),
}))

function setup(path: string) {
  mockPathname = path
  render(
    <Shell>
      <SettingsNav />
    </Shell>,
  )
  return screen.getByRole('navigation', { name: 'Settings' })
}

describe('SettingsNav', () => {
  test('lists the three screens in order', () => {
    const nav = setup('/settings/remediation')
    const links = nav.querySelectorAll('a')
    expect(Array.from(links).map((a) => a.textContent)).toEqual(['Mode and limits', 'Permissions', 'API keys and integrations'])
  })

  test('keeps the chosen cluster in every link', () => {
    const nav = setup('/settings/remediation')
    expect(Array.from(nav.querySelectorAll('a')).map((a) => a.getAttribute('href'))).toEqual([
      '/settings/remediation?cluster=c2',
      '/settings/permissions?cluster=c2',
      '/settings/credentials?cluster=c2',
    ])
  })

  test.each([
    ['/settings/remediation', 'Mode and limits'],
    ['/settings/permissions', 'Permissions'],
    ['/settings/credentials', 'API keys and integrations'],
  ])('marks %s as the current page', (path, name) => {
    setup(path)
    expect(screen.getByRole('link', { name })).toHaveAttribute('aria-current', 'page')
    expect(document.querySelectorAll('[aria-current="page"]')).toHaveLength(1)
  })

  test('scrolls sideways on narrow screens and stacks as a rail from 1024px', () => {
    const nav = setup('/settings/remediation')
    expect(nav.querySelector('ul')).toHaveClass('overflow-x-auto', 'lg:flex-col')
  })
})
