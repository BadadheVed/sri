import { useState } from 'react'
import { act, fireEvent, render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import '@testing-library/jest-dom'
import { Button, Dialog } from '@/components/ui'

type DialogProto = {
  showModal?: () => void
  close?: () => void
}
const proto = HTMLDialogElement.prototype as unknown as DialogProto

// jsdom has no showModal/close. Tests that cover the native path install fakes
// that behave like the browser for the parts we depend on.
function installNativeDialog() {
  const showModal = jest.fn(function (this: HTMLDialogElement) {
    this.setAttribute('open', '')
    this.querySelector<HTMLElement>('button, [href], input')?.focus()
  })
  const close = jest.fn(function (this: HTMLDialogElement) {
    this.removeAttribute('open')
  })
  proto.showModal = showModal
  proto.close = close
  return { showModal, close }
}

afterEach(() => {
  delete proto.showModal
  delete proto.close
})

function Harness({ onClose }: { onClose?: () => void }) {
  const [open, setOpen] = useState(false)
  return (
    <>
      <Button onClick={() => setOpen(true)}>Open settings</Button>
      <Dialog
        open={open}
        onClose={() => {
          onClose?.()
          setOpen(false)
        }}
        title="Switch to auto mode"
        description="SAGE will run approved fixes on its own."
        actions={
          <>
            <Button onClick={() => setOpen(false)}>Cancel</Button>
            <Button variant="primary">Switch to auto</Button>
          </>
        }
      >
        <p>This changes how every incident is handled.</p>
      </Dialog>
    </>
  )
}

describe('Dialog (no native modal support, as in jsdom)', () => {
  test('renders nothing visible while closed', () => {
    render(
      <Dialog open={false} onClose={jest.fn()} title="Hidden" actions={<Button>Ok</Button>}>
        body
      </Dialog>,
    )
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    expect(screen.queryByText('Hidden')).not.toBeInTheDocument()
  })

  test('opens as a named, described dialog with content and actions', () => {
    render(
      <Dialog
        open
        onClose={jest.fn()}
        title="Switch to auto mode"
        description="SAGE will run approved fixes on its own."
        actions={<Button variant="primary">Switch to auto</Button>}
      >
        <p>Body copy</p>
      </Dialog>,
    )
    const dialog = screen.getByRole('dialog', { name: 'Switch to auto mode' })
    expect(dialog).toHaveAttribute('open')
    expect(dialog).toHaveAccessibleDescription('SAGE will run approved fixes on its own.')
    expect(screen.getByRole('heading', { name: 'Switch to auto mode' })).toBeInTheDocument()
    expect(screen.getByText('Body copy')).toBeVisible()
    expect(screen.getByRole('button', { name: 'Switch to auto' })).toBeVisible()
  })

  test('Escape calls onClose', () => {
    const onClose = jest.fn()
    render(<Dialog open onClose={onClose} title="Confirm" actions={<Button>Ok</Button>}>x</Dialog>)
    fireEvent.keyDown(screen.getByRole('dialog'), { key: 'Escape' })
    expect(onClose).toHaveBeenCalledTimes(1)
  })

  test('clicking the backdrop calls onClose but clicking the content does not', () => {
    const onClose = jest.fn()
    render(
      <Dialog open onClose={onClose} title="Confirm" actions={<Button>Ok</Button>}>
        <p>Inside</p>
      </Dialog>,
    )
    fireEvent.click(screen.getByText('Inside'))
    fireEvent.click(screen.getByRole('heading', { name: 'Confirm' }))
    expect(onClose).not.toHaveBeenCalled()

    fireEvent.click(screen.getByRole('dialog'))
    expect(onClose).toHaveBeenCalledTimes(1)
  })

  test('a drag that starts inside the dialog and ends on the backdrop does not close it', () => {
    const onClose = jest.fn()
    render(
      <Dialog open onClose={onClose} title="Confirm" actions={<Button>Ok</Button>}>
        <p>Inside</p>
      </Dialog>,
    )
    const dialog = screen.getByRole('dialog')
    // Selecting text in the dialog and letting go outside it: the browser fires
    // click on the common ancestor, which is the dialog element itself.
    fireEvent.mouseDown(screen.getByText('Inside'))
    fireEvent.mouseUp(dialog)
    fireEvent.click(dialog)
    expect(onClose).not.toHaveBeenCalled()

    // The next real backdrop click still closes it.
    fireEvent.mouseDown(dialog)
    fireEvent.mouseUp(dialog)
    fireEvent.click(dialog)
    expect(onClose).toHaveBeenCalledTimes(1)
  })

  test('closing removes the open attribute', () => {
    const { rerender } = render(
      <Dialog open onClose={jest.fn()} title="Confirm" actions={null}>x</Dialog>,
    )
    expect(screen.getByRole('dialog')).toBeInTheDocument()
    rerender(<Dialog open={false} onClose={jest.fn()} title="Confirm" actions={null}>x</Dialog>)
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
  })
})

describe('Dialog (native <dialog> with showModal)', () => {
  test('uses showModal when opened and close when closed', () => {
    const { showModal, close } = installNativeDialog()
    const { rerender } = render(
      <Dialog open={false} onClose={jest.fn()} title="Confirm" actions={<Button>Ok</Button>}>x</Dialog>,
    )
    expect(showModal).not.toHaveBeenCalled()

    rerender(<Dialog open onClose={jest.fn()} title="Confirm" actions={<Button>Ok</Button>}>x</Dialog>)
    expect(showModal).toHaveBeenCalledTimes(1)

    rerender(<Dialog open={false} onClose={jest.fn()} title="Confirm" actions={<Button>Ok</Button>}>x</Dialog>)
    expect(close).toHaveBeenCalledTimes(1)
  })

  test('the browser cancel event (Escape) calls onClose once and is not allowed to close the dialog itself', () => {
    installNativeDialog()
    const onClose = jest.fn()
    render(<Dialog open onClose={onClose} title="Confirm" actions={<Button>Ok</Button>}>x</Dialog>)
    const dialog = screen.getByRole('dialog')

    const cancel = new Event('cancel', { cancelable: true })
    fireEvent(dialog, cancel)
    expect(cancel.defaultPrevented).toBe(true)
    expect(onClose).toHaveBeenCalledTimes(1)
  })

  test('a keydown for Escape is left to the browser so onClose is not called twice', () => {
    installNativeDialog()
    const onClose = jest.fn()
    render(<Dialog open onClose={onClose} title="Confirm" actions={<Button>Ok</Button>}>x</Dialog>)
    fireEvent.keyDown(screen.getByRole('dialog'), { key: 'Escape' })
    expect(onClose).not.toHaveBeenCalled()
  })

  test('a second Escape, where the browser closes the dialog itself, reports it and the dialog is shown again if the parent keeps it open', () => {
    const { showModal } = installNativeDialog()
    const onClose = jest.fn()
    render(<Dialog open onClose={onClose} title="Confirm" actions={<Button>Ok</Button>}>x</Dialog>)
    const dialog = screen.getByRole('dialog')
    expect(showModal).toHaveBeenCalledTimes(1)

    // The browser force-closes on a repeated Escape: no cancel, just close.
    act(() => {
      dialog.removeAttribute('open')
      fireEvent(dialog, new Event('close'))
    })
    expect(onClose).toHaveBeenCalledTimes(1)
    expect(showModal).toHaveBeenCalledTimes(2)
    expect(dialog).toHaveAttribute('open')
  })

  test('the same, but the parent closes it: it is not shown again', () => {
    const { showModal } = installNativeDialog()
    function Parent() {
      const [open, setOpen] = useState(true)
      return (
        <Dialog open={open} onClose={() => setOpen(false)} title="Confirm" actions={<Button>Ok</Button>}>
          x
        </Dialog>
      )
    }
    render(<Parent />)
    const dialog = screen.getByRole('dialog', { hidden: true })
    act(() => {
      dialog.removeAttribute('open')
      fireEvent(dialog, new Event('close'))
    })
    expect(showModal).toHaveBeenCalledTimes(1)
    expect(dialog).not.toHaveAttribute('open')
  })

  test('closing through the open prop does not count as the browser closing it', () => {
    installNativeDialog()
    const onClose = jest.fn()
    const { rerender } = render(<Dialog open onClose={onClose} title="Confirm" actions={null}>x</Dialog>)
    rerender(<Dialog open={false} onClose={onClose} title="Confirm" actions={null}>x</Dialog>)
    fireEvent(document.querySelector('dialog')!, new Event('close'))
    expect(onClose).not.toHaveBeenCalled()
  })

  test('a parent that ignores onClose keeps the dialog open', () => {
    installNativeDialog()
    render(<Dialog open onClose={() => {}} title="Confirm" actions={<Button>Ok</Button>}>x</Dialog>)
    fireEvent(screen.getByRole('dialog'), new Event('cancel', { cancelable: true }))
    expect(screen.getByRole('dialog')).toHaveAttribute('open')
  })

  test('focus returns to the element that opened it', async () => {
    installNativeDialog()
    const user = userEvent.setup()
    render(<Harness />)
    const opener = screen.getByRole('button', { name: 'Open settings' })

    await user.click(opener)
    expect(screen.getByRole('dialog', { name: 'Switch to auto mode' })).toBeInTheDocument()
    // The fake showModal moves focus into the dialog, as browsers do.
    expect(opener).not.toHaveFocus()

    await user.click(screen.getByRole('button', { name: 'Cancel' }))
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    expect(opener).toHaveFocus()
  })
})

describe('Dialog focus return without native support', () => {
  test('focus returns to the opener after Escape closes it', async () => {
    const user = userEvent.setup()
    const onClose = jest.fn()
    render(<Harness onClose={onClose} />)
    const opener = screen.getByRole('button', { name: 'Open settings' })
    await user.click(opener)
    screen.getByRole('button', { name: 'Switch to auto' }).focus()

    await user.keyboard('{Escape}')
    expect(onClose).toHaveBeenCalledTimes(1)
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    expect(opener).toHaveFocus()
  })
})
