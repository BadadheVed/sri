import { fireEvent, render, screen } from '@testing-library/react'
import '@testing-library/jest-dom'
import { PasswordField, SelectField, TextField } from '@/components/ui'

describe('TextField', () => {
  test('associates a real label with the input', () => {
    render(<TextField label="Email" />)
    const input = screen.getByLabelText('Email')
    expect(input.tagName).toBe('INPUT')
    const label = screen.getByText('Email')
    expect(label.tagName).toBe('LABEL')
    expect(label).toHaveAttribute('for', input.id)
  })

  test('generates distinct ids for separate fields', () => {
    render(
      <>
        <TextField label="First" />
        <TextField label="Second" />
      </>,
    )
    expect(screen.getByLabelText('First').id).not.toBe(screen.getByLabelText('Second').id)
  })

  test('uses a caller supplied id', () => {
    render(<TextField label="Email" id="email-field" />)
    expect(screen.getByLabelText('Email')).toHaveAttribute('id', 'email-field')
  })

  test('wires the hint as the accessible description', () => {
    render(<TextField label="Cluster name" hint="Lowercase letters and dashes" />)
    expect(screen.getByLabelText('Cluster name')).toHaveAccessibleDescription(
      'Lowercase letters and dashes',
    )
  })

  test('error sets aria-invalid and is described alongside the hint', () => {
    render(<TextField label="Email" hint="Use your work address" error="Enter a valid email" />)
    const input = screen.getByLabelText('Email')
    expect(input).toHaveAttribute('aria-invalid', 'true')
    expect(input).toHaveAccessibleDescription('Use your work address Enter a valid email')
    expect(screen.getByText('Enter a valid email')).toBeInTheDocument()
  })

  test('is not marked invalid without an error', () => {
    render(<TextField label="Email" hint="Optional" />)
    expect(screen.getByLabelText('Email')).not.toHaveAttribute('aria-invalid', 'true')
  })

  test('keeps a caller aria-describedby and forwards input props', () => {
    const onChange = jest.fn()
    render(
      <>
        <p id="extra">Extra help</p>
        <TextField
          label="Email"
          hint="Hint text"
          aria-describedby="extra"
          type="email"
          name="email"
          placeholder="you@example.com"
          required
          onChange={onChange}
        />
      </>,
    )
    const input = screen.getByLabelText('Email')
    expect(input).toHaveAttribute('type', 'email')
    expect(input).toHaveAttribute('name', 'email')
    expect(input).toBeRequired()
    expect(input).toHaveAccessibleDescription('Extra help Hint text')
    fireEvent.change(input, { target: { value: 'a@b.co' } })
    expect(onChange).toHaveBeenCalledTimes(1)
  })
})

describe('PasswordField', () => {
  test('hides the value by default and labels the input', () => {
    render(<PasswordField label="Password" />)
    expect(screen.getByLabelText('Password', { selector: 'input' })).toHaveAttribute(
      'type',
      'password',
    )
  })

  test('the toggle reveals and hides the password and reports its state', () => {
    render(<PasswordField label="Password" />)
    const input = screen.getByLabelText('Password', { selector: 'input' })
    const toggle = screen.getByRole('button', { name: 'Show password' })
    expect(toggle).toHaveAttribute('aria-pressed', 'false')
    expect(toggle).toHaveAttribute('type', 'button')

    fireEvent.click(toggle)
    expect(input).toHaveAttribute('type', 'text')
    expect(toggle).toHaveAttribute('aria-pressed', 'true')

    fireEvent.click(toggle)
    expect(input).toHaveAttribute('type', 'password')
    expect(toggle).toHaveAttribute('aria-pressed', 'false')
  })

  test('the toggle name includes the field label, so two password fields can be told apart', () => {
    render(
      <>
        <PasswordField label="Password" />
        <PasswordField label="Confirm password" />
        <PasswordField label="API key" />
        <PasswordField label="New value for API key" />
      </>,
    )
    expect(screen.getByRole('button', { name: 'Show password' })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Show confirm password' })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Show API key' })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Show new value for API key' })).toBeInTheDocument()
  })

  test('the toggle shows a pointer', () => {
    render(<PasswordField label="Password" />)
    expect(screen.getByRole('button', { name: 'Show password' })).toHaveClass('cursor-pointer')
  })

  test('hint and error are wired like any other field', () => {
    render(<PasswordField label="Password" hint="At least 12 characters" error="Too short" />)
    const input = screen.getByLabelText('Password', { selector: 'input' })
    expect(input).toHaveAttribute('aria-invalid', 'true')
    expect(input).toHaveAccessibleDescription('At least 12 characters Too short')
  })
})

describe('SelectField', () => {
  test('renders options under a real label and reports changes', () => {
    const onChange = jest.fn()
    render(
      <SelectField label="Role" onChange={onChange} defaultValue="viewer">
        <option value="viewer">Viewer</option>
        <option value="admin">Admin</option>
      </SelectField>,
    )
    const select = screen.getByLabelText('Role')
    expect(select.tagName).toBe('SELECT')
    expect(screen.getAllByRole('option')).toHaveLength(2)
    fireEvent.change(select, { target: { value: 'admin' } })
    expect(onChange).toHaveBeenCalledTimes(1)
    expect(select).toHaveValue('admin')
  })

  test('hint and error describe the select and error sets aria-invalid', () => {
    render(
      <SelectField label="Role" hint="Admins can edit settings" error="Pick a role">
        <option value="">Choose</option>
      </SelectField>,
    )
    const select = screen.getByLabelText('Role')
    expect(select).toHaveAttribute('aria-invalid', 'true')
    expect(select).toHaveAccessibleDescription('Admins can edit settings Pick a role')
  })
})
