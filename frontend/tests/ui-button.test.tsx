import { fireEvent, render, screen } from '@testing-library/react'
import '@testing-library/jest-dom'
import { Button, ButtonLink } from '@/components/ui'

describe('Button', () => {
  test('renders its label and calls onClick', () => {
    const onClick = jest.fn()
    render(<Button onClick={onClick}>Save changes</Button>)
    fireEvent.click(screen.getByRole('button', { name: 'Save changes' }))
    expect(onClick).toHaveBeenCalledTimes(1)
  })

  test('shows a pointer on hover, on the button and the link alike', () => {
    render(
      <>
        <Button>Save</Button>
        <ButtonLink href="/x">Go</ButtonLink>
      </>,
    )
    expect(screen.getByRole('button', { name: 'Save' })).toHaveClass('cursor-pointer')
    expect(screen.getByRole('link', { name: 'Go' })).toHaveClass('cursor-pointer')
  })

  test('is not busy and is enabled by default', () => {
    render(<Button>Save</Button>)
    const button = screen.getByRole('button', { name: 'Save' })
    expect(button).toBeEnabled()
    expect(button).not.toHaveAttribute('aria-busy')
  })

  test('loading disables the button, sets aria-busy and keeps the label', () => {
    const onClick = jest.fn()
    render(
      <Button loading onClick={onClick}>
        Save
      </Button>,
    )
    const button = screen.getByRole('button', { name: 'Save' })
    expect(button).toBeDisabled()
    expect(button).toHaveAttribute('aria-busy', 'true')
    expect(button.querySelector('svg')).not.toBeNull()
    fireEvent.click(button)
    expect(onClick).not.toHaveBeenCalled()
  })

  test('hides the spinner from assistive technology', () => {
    render(<Button loading>Save</Button>)
    expect(screen.getByRole('button', { name: 'Save' }).querySelector('svg')).toHaveAttribute(
      'aria-hidden',
      'true',
    )
  })

  test('passes native button props through', () => {
    render(
      <Button type="submit" disabled name="go">
        Go
      </Button>,
    )
    const button = screen.getByRole('button', { name: 'Go' })
    expect(button).toHaveAttribute('type', 'submit')
    expect(button).toHaveAttribute('name', 'go')
    expect(button).toBeDisabled()
  })

  test('variants change the visual treatment, secondary is the default', () => {
    render(
      <>
        <Button>Default</Button>
        <Button variant="secondary">Secondary</Button>
        <Button variant="primary">Primary</Button>
        <Button variant="ghost">Ghost</Button>
        <Button variant="danger">Danger</Button>
      </>,
    )
    const cls = (name: string) => screen.getByRole('button', { name }).className
    expect(cls('Default')).toBe(cls('Secondary'))
    expect(cls('Primary')).toContain('bg-accent')
    expect(cls('Danger')).toContain('bg-bad')
    const distinct = new Set(['Secondary', 'Primary', 'Ghost', 'Danger'].map(cls))
    expect(distinct.size).toBe(4)
  })

  test('sizes differ and a caller class is appended', () => {
    render(
      <>
        <Button size="sm" className="mt-2">
          Small
        </Button>
        <Button size="md">Medium</Button>
      </>,
    )
    expect(screen.getByRole('button', { name: 'Small' }).className).not.toBe(
      screen.getByRole('button', { name: 'Medium' }).className,
    )
    expect(screen.getByRole('button', { name: 'Small' })).toHaveClass('mt-2')
  })
})

describe('ButtonLink', () => {
  test('renders a link with the same visual treatment as Button', () => {
    render(
      <>
        <ButtonLink href="/sign-in" variant="primary">
          Sign in
        </ButtonLink>
        <Button variant="primary">Sign in button</Button>
      </>,
    )
    const link = screen.getByRole('link', { name: 'Sign in' })
    expect(link).toHaveAttribute('href', '/sign-in')
    expect(link.className).toBe(screen.getByRole('button', { name: 'Sign in button' }).className)
  })

  test('passes link props and appends a caller class', () => {
    render(
      <ButtonLink href="/docs" className="w-full" target="_blank" rel="noreferrer">
        Read the docs
      </ButtonLink>,
    )
    const link = screen.getByRole('link', { name: 'Read the docs' })
    expect(link).toHaveAttribute('target', '_blank')
    expect(link).toHaveClass('w-full')
  })
})
