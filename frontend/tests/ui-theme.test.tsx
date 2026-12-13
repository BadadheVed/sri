import { act, render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import '@testing-library/jest-dom'
import { ThemeToggle } from '@/components/ui'
import { saveThemeChoice, THEME_STORAGE_KEY, themeInitScript } from '@/lib/theme'

type MediaListener = (event: { matches: boolean }) => void

let prefersLight = false
let listeners: MediaListener[] = []

function stubMatchMedia() {
  window.matchMedia = jest.fn().mockImplementation((query: string) => ({
    get matches() {
      return query.includes('light') ? prefersLight : !prefersLight
    },
    media: query,
    addEventListener: (_: string, fn: MediaListener) => listeners.push(fn),
    removeEventListener: (_: string, fn: MediaListener) => {
      listeners = listeners.filter((l) => l !== fn)
    },
  })) as unknown as typeof window.matchMedia
}

const root = () => document.documentElement

beforeEach(() => {
  prefersLight = false
  listeners = []
  stubMatchMedia()
  // A successful save also clears the in-memory fallback used when storage is blocked.
  saveThemeChoice('system')
  window.localStorage.clear()
  root().removeAttribute('data-theme')
})

afterEach(() => {
  jest.restoreAllMocks()
})

describe('ThemeToggle', () => {
  test('is a labelled radio group with system, light and dark', () => {
    render(<ThemeToggle />)
    const group = screen.getByRole('radiogroup', { name: 'Theme' })
    expect(group).toBeInTheDocument()
    expect(screen.getAllByRole('radio').map((r) => r.getAttribute('value'))).toEqual([
      'system',
      'light',
      'dark',
    ])
    expect(screen.getByRole('radio', { name: 'System' })).toBeChecked()
  })

  test('choosing dark writes data-theme and localStorage', async () => {
    const user = userEvent.setup()
    render(<ThemeToggle />)
    await user.click(screen.getByRole('radio', { name: 'Dark' }))
    expect(root()).toHaveAttribute('data-theme', 'dark')
    expect(window.localStorage.getItem(THEME_STORAGE_KEY)).toBe('dark')
    expect(screen.getByRole('radio', { name: 'Dark' })).toBeChecked()
  })

  test('choosing light writes data-theme and localStorage', async () => {
    const user = userEvent.setup()
    render(<ThemeToggle />)
    await user.click(screen.getByRole('radio', { name: 'Light' }))
    expect(root()).toHaveAttribute('data-theme', 'light')
    expect(window.localStorage.getItem(THEME_STORAGE_KEY)).toBe('light')
  })

  test('reads a stored choice on mount', () => {
    window.localStorage.setItem(THEME_STORAGE_KEY, 'light')
    render(<ThemeToggle />)
    expect(screen.getByRole('radio', { name: 'Light' })).toBeChecked()
  })

  test('ignores a stored value it does not recognise', () => {
    window.localStorage.setItem(THEME_STORAGE_KEY, 'purple')
    render(<ThemeToggle />)
    expect(screen.getByRole('radio', { name: 'System' })).toBeChecked()
  })

  test('system follows the OS preference and stores "system"', async () => {
    const user = userEvent.setup()
    window.localStorage.setItem(THEME_STORAGE_KEY, 'dark')
    prefersLight = true
    render(<ThemeToggle />)
    await user.click(screen.getByRole('radio', { name: 'System' }))
    expect(root()).toHaveAttribute('data-theme', 'light')
    expect(window.localStorage.getItem(THEME_STORAGE_KEY)).toBe('system')
  })

  test('in system mode, an OS preference change updates data-theme', async () => {
    const user = userEvent.setup()
    render(<ThemeToggle />)
    await user.click(screen.getByRole('radio', { name: 'Light' }))
    await user.click(screen.getByRole('radio', { name: 'System' }))
    expect(root()).toHaveAttribute('data-theme', 'dark')

    prefersLight = true
    act(() => listeners.forEach((l) => l({ matches: true })))
    expect(root()).toHaveAttribute('data-theme', 'light')
  })

  test('an explicit choice ignores later OS changes', async () => {
    const user = userEvent.setup()
    render(<ThemeToggle />)
    await user.click(screen.getByRole('radio', { name: 'Dark' }))
    prefersLight = true
    act(() => listeners.forEach((l) => l({ matches: true })))
    expect(root()).toHaveAttribute('data-theme', 'dark')
  })

  test('still works when localStorage throws', async () => {
    jest.spyOn(Storage.prototype, 'getItem').mockImplementation(() => {
      throw new Error('blocked')
    })
    jest.spyOn(Storage.prototype, 'setItem').mockImplementation(() => {
      throw new Error('blocked')
    })
    const user = userEvent.setup()
    render(<ThemeToggle />)
    expect(screen.getByRole('radio', { name: 'System' })).toBeChecked()

    await user.click(screen.getByRole('radio', { name: 'Light' }))
    expect(root()).toHaveAttribute('data-theme', 'light')
    expect(screen.getByRole('radio', { name: 'Light' })).toBeChecked()

    await user.click(screen.getByRole('radio', { name: 'Dark' }))
    expect(root()).toHaveAttribute('data-theme', 'dark')
    expect(screen.getByRole('radio', { name: 'Dark' })).toBeChecked()
  })

  describe('across tabs and with blocked storage', () => {
    const storageEvent = (key: string | null, newValue: string | null) =>
      new StorageEvent('storage', { key, newValue, storageArea: window.localStorage })

    test('follows a choice made in another tab: the radio and data-theme both change', () => {
      render(<ThemeToggle />)
      expect(screen.getByRole('radio', { name: 'System' })).toBeChecked()
      act(() => {
        window.localStorage.setItem(THEME_STORAGE_KEY, 'light')
        window.dispatchEvent(storageEvent(THEME_STORAGE_KEY, 'light'))
      })
      expect(screen.getByRole('radio', { name: 'Light' })).toBeChecked()
      expect(root()).toHaveAttribute('data-theme', 'light')
    })

    test('ignores storage changes to other keys', () => {
      root().setAttribute('data-theme', 'dark')
      render(<ThemeToggle />)
      act(() => {
        window.localStorage.setItem('something-else', 'light')
        window.dispatchEvent(storageEvent('something-else', 'light'))
      })
      expect(root()).toHaveAttribute('data-theme', 'dark')
    })

    test('a stale stored value does not override a choice that could not be saved', async () => {
      const user = userEvent.setup()
      window.localStorage.setItem(THEME_STORAGE_KEY, 'light')
      jest.spyOn(Storage.prototype, 'setItem').mockImplementation(() => {
        throw new Error('quota')
      })
      render(<ThemeToggle />)
      expect(screen.getByRole('radio', { name: 'Light' })).toBeChecked()
      await user.click(screen.getByRole('radio', { name: 'Dark' }))
      // localStorage still says "light", but the person just chose dark.
      expect(window.localStorage.getItem(THEME_STORAGE_KEY)).toBe('light')
      expect(screen.getByRole('radio', { name: 'Dark' })).toBeChecked()
      expect(root()).toHaveAttribute('data-theme', 'dark')
    })

    test('a newer choice from another tab replaces the unsaved in-memory one', async () => {
      const user = userEvent.setup()
      jest.spyOn(Storage.prototype, 'setItem').mockImplementation(() => {
        throw new Error('quota')
      })
      render(<ThemeToggle />)
      await user.click(screen.getByRole('radio', { name: 'Dark' }))
      act(() => {
        window.localStorage.removeItem(THEME_STORAGE_KEY)
        jest.spyOn(Storage.prototype, 'getItem').mockReturnValue('light')
        window.dispatchEvent(storageEvent(THEME_STORAGE_KEY, 'light'))
      })
      expect(screen.getByRole('radio', { name: 'Light' })).toBeChecked()
      expect(root()).toHaveAttribute('data-theme', 'light')
    })
  })

  test('works without matchMedia and falls back to dark', async () => {
    // @ts-expect-error simulate an environment without matchMedia
    delete window.matchMedia
    const user = userEvent.setup()
    render(<ThemeToggle />)
    await user.click(screen.getByRole('radio', { name: 'Light' }))
    await user.click(screen.getByRole('radio', { name: 'System' }))
    expect(root()).toHaveAttribute('data-theme', 'dark')
  })
})

describe('themeInitScript (runs before paint)', () => {
  function run() {
    new Function(themeInitScript)()
  }

  test('applies a stored light or dark choice', () => {
    window.localStorage.setItem(THEME_STORAGE_KEY, 'light')
    run()
    expect(root()).toHaveAttribute('data-theme', 'light')
    window.localStorage.setItem(THEME_STORAGE_KEY, 'dark')
    run()
    expect(root()).toHaveAttribute('data-theme', 'dark')
  })

  test('follows prefers-color-scheme when nothing is stored', () => {
    prefersLight = true
    run()
    expect(root()).toHaveAttribute('data-theme', 'light')
    prefersLight = false
    run()
    expect(root()).toHaveAttribute('data-theme', 'dark')
  })

  test('follows prefers-color-scheme when "system" is stored', () => {
    window.localStorage.setItem(THEME_STORAGE_KEY, 'system')
    prefersLight = true
    run()
    expect(root()).toHaveAttribute('data-theme', 'light')
  })

  test('ignores an unrecognised stored value', () => {
    window.localStorage.setItem(THEME_STORAGE_KEY, 'purple')
    run()
    expect(root()).toHaveAttribute('data-theme', 'dark')
  })

  test('falls back to the OS preference when localStorage throws', () => {
    jest.spyOn(Storage.prototype, 'getItem').mockImplementation(() => {
      throw new Error('blocked')
    })
    prefersLight = true
    expect(run).not.toThrow()
    expect(root()).toHaveAttribute('data-theme', 'light')
  })

  test('defaults to dark when there is no matchMedia', () => {
    // @ts-expect-error simulate an environment without matchMedia
    delete window.matchMedia
    run()
    expect(root()).toHaveAttribute('data-theme', 'dark')
  })
})
