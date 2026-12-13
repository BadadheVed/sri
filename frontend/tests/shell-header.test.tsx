import { render, screen } from '@testing-library/react'
import '@testing-library/jest-dom'
import { PageHeader } from '@/components/shell/PageHeader'
import { SkipLink } from '@/components/shell/SkipLink'

describe('SkipLink', () => {
  test('is a link to #main named "Skip to content"', () => {
    render(<SkipLink />)
    expect(screen.getByRole('link', { name: 'Skip to content' })).toHaveAttribute('href', '#main')
  })

  test('is hidden until it takes focus, then shown', () => {
    render(<SkipLink />)
    const link = screen.getByRole('link', { name: 'Skip to content' })
    expect(link).toHaveClass('sr-only')
    expect(link).toHaveClass('focus:not-sr-only')
  })
})

describe('PageHeader', () => {
  test('renders the title as the h1, in the display font', () => {
    render(<PageHeader title="Incidents" />)
    const heading = screen.getByRole('heading', { level: 1, name: 'Incidents' })
    expect(heading).toHaveClass('font-display')
  })

  test('renders the description as one muted line under the title', () => {
    render(<PageHeader title="Incidents" description="What SAGE found and did." />)
    const description = screen.getByText('What SAGE found and did.')
    expect(description.tagName).toBe('P')
    expect(description).toHaveClass('text-muted')
  })

  test('without a description or actions it renders only the heading', () => {
    const { container } = render(<PageHeader title="Incidents" />)
    expect(container.querySelector('p')).toBeNull()
    expect(screen.queryByRole('button')).not.toBeInTheDocument()
  })

  test('renders actions beside the text, not inside the heading', () => {
    render(<PageHeader title="Clusters" actions={<button type="button">Connect a cluster</button>} />)
    const action = screen.getByRole('button', { name: 'Connect a cluster' })
    expect(action).toBeInTheDocument()
    expect(screen.getByRole('heading', { level: 1 })).not.toContainElement(action)
  })
})
