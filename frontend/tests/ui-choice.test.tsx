import { useState } from 'react'
import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import '@testing-library/jest-dom'
import { Checkbox, Switch } from '@/components/ui'

function ControlledSwitch({
  onChange,
  initial = false,
  disabled,
}: {
  onChange?: (checked: boolean) => void
  initial?: boolean
  disabled?: boolean
}) {
  const [checked, setChecked] = useState(initial)
  return (
    <Switch
      label="Auto remediation"
      description="Run approved fixes without asking"
      checked={checked}
      disabled={disabled}
      onChange={(next) => {
        setChecked(next)
        onChange?.(next)
      }}
    />
  )
}

describe('Switch', () => {
  test('is a native checkbox with the switch role and a real label', () => {
    render(<ControlledSwitch />)
    const control = screen.getByRole('switch', { name: 'Auto remediation' })
    expect(control.tagName).toBe('INPUT')
    expect(control).toHaveAttribute('type', 'checkbox')
    expect(control).not.toBeChecked()
  })

  test('exposes the description to assistive technology', () => {
    render(<ControlledSwitch />)
    expect(screen.getByRole('switch')).toHaveAccessibleDescription(
      'Run approved fixes without asking',
    )
  })

  test('toggles on click and reports the new boolean each time', async () => {
    const user = userEvent.setup()
    const onChange = jest.fn()
    render(<ControlledSwitch onChange={onChange} />)
    const control = screen.getByRole('switch')

    await user.click(control)
    expect(onChange).toHaveBeenLastCalledWith(true)
    expect(control).toBeChecked()

    await user.click(control)
    expect(onChange).toHaveBeenLastCalledWith(false)
    expect(control).not.toBeChecked()
  })

  test('clicking the label text toggles it', async () => {
    const user = userEvent.setup()
    const onChange = jest.fn()
    render(<ControlledSwitch onChange={onChange} />)
    await user.click(screen.getByText('Auto remediation'))
    expect(onChange).toHaveBeenCalledWith(true)
  })

  test('the Space key toggles it from the keyboard', async () => {
    const user = userEvent.setup()
    const onChange = jest.fn()
    render(<ControlledSwitch onChange={onChange} />)
    await user.tab()
    expect(screen.getByRole('switch')).toHaveFocus()

    await user.keyboard(' ')
    expect(onChange).toHaveBeenLastCalledWith(true)
    await user.keyboard(' ')
    expect(onChange).toHaveBeenLastCalledWith(false)
    expect(onChange).toHaveBeenCalledTimes(2)
  })

  test('a disabled switch ignores clicks', async () => {
    const user = userEvent.setup()
    const onChange = jest.fn()
    render(<ControlledSwitch onChange={onChange} disabled />)
    const control = screen.getByRole('switch')
    expect(control).toBeDisabled()
    await user.click(control)
    expect(onChange).not.toHaveBeenCalled()
  })
})

function ControlledCheckbox({
  onChange,
  locked,
  initial = false,
  description,
}: {
  onChange?: (checked: boolean) => void
  locked?: boolean
  initial?: boolean
  description?: string
}) {
  const [checked, setChecked] = useState(initial)
  return (
    <Checkbox
      label="Restart pod"
      description={description}
      checked={checked}
      locked={locked}
      onChange={(next) => {
        setChecked(next)
        onChange?.(next)
      }}
    />
  )
}

describe('Checkbox', () => {
  test('is a native checkbox with a real label', () => {
    render(<ControlledCheckbox description="Deletes the failing pod" />)
    const box = screen.getByRole('checkbox', { name: 'Restart pod' })
    expect(box.tagName).toBe('INPUT')
    expect(box).toHaveAccessibleDescription('Deletes the failing pod')
  })

  test('toggles by click and by Space and reports the new boolean', async () => {
    const user = userEvent.setup()
    const onChange = jest.fn()
    render(<ControlledCheckbox onChange={onChange} />)
    const box = screen.getByRole('checkbox')

    await user.click(box)
    expect(onChange).toHaveBeenLastCalledWith(true)
    expect(box).toBeChecked()

    await user.keyboard(' ')
    expect(onChange).toHaveBeenLastCalledWith(false)
    expect(box).not.toBeChecked()
  })

  test('a disabled checkbox ignores clicks', async () => {
    const user = userEvent.setup()
    const onChange = jest.fn()
    render(
      <Checkbox label="Restart pod" checked={false} onChange={onChange} disabled />,
    )
    await user.click(screen.getByRole('checkbox'))
    expect(onChange).not.toHaveBeenCalled()
  })

  describe('locked', () => {
    const reason = 'Needs a human. SAGE cannot run this action.'

    test('ignores clicks and the keyboard, and does not change state', async () => {
      const user = userEvent.setup()
      const onChange = jest.fn()
      render(<ControlledCheckbox locked description={reason} onChange={onChange} />)
      const box = screen.getByRole('checkbox', { name: 'Restart pod' })

      await user.click(box)
      expect(onChange).not.toHaveBeenCalled()
      expect(box).not.toBeChecked()

      box.focus()
      await user.keyboard(' ')
      expect(onChange).not.toHaveBeenCalled()
      expect(box).not.toBeChecked()
    })

    test('keeps a checked value when it is locked on', async () => {
      const user = userEvent.setup()
      const onChange = jest.fn()
      render(<ControlledCheckbox locked initial description={reason} onChange={onChange} />)
      const box = screen.getByRole('checkbox')
      await user.click(box)
      expect(onChange).not.toHaveBeenCalled()
      expect(box).toBeChecked()
    })

    test('shows the reason, a lock icon and aria-disabled, and stays focusable', () => {
      const { container } = render(<ControlledCheckbox locked description={reason} />)
      const box = screen.getByRole('checkbox')
      expect(screen.getByText(reason)).toBeVisible()
      expect(box).toHaveAccessibleDescription(reason)
      expect(box).toHaveAttribute('aria-disabled', 'true')
      expect(box).toBeEnabled()
      expect(container.querySelector('svg.lucide-lock')).not.toBeNull()
      box.focus()
      expect(box).toHaveFocus()
    })

    test('an unlocked checkbox has no lock icon or aria-disabled', () => {
      const { container } = render(<ControlledCheckbox />)
      expect(container.querySelector('svg.lucide-lock')).toBeNull()
      expect(screen.getByRole('checkbox')).not.toHaveAttribute('aria-disabled')
    })
  })
})
