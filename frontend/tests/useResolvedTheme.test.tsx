import { act, renderHook } from '@testing-library/react'
import { useResolvedTheme } from '@/hooks/useResolvedTheme'
import { saveThemeChoice } from '@/lib/theme'

afterEach(() => {
  document.documentElement.removeAttribute('data-theme')
  window.localStorage.clear()
})

it('reads data-theme from the document', () => {
  document.documentElement.setAttribute('data-theme', 'light')
  expect(renderHook(() => useResolvedTheme()).result.current).toBe('light')
})

it('falls back to the resolved choice (dark by default) when the attribute is absent', () => {
  expect(renderHook(() => useResolvedTheme()).result.current).toBe('dark')
})

it('follows the attribute changing, as an OS flip does', async () => {
  document.documentElement.setAttribute('data-theme', 'dark')
  const { result } = renderHook(() => useResolvedTheme())
  await act(async () => {
    document.documentElement.setAttribute('data-theme', 'light')
  })
  expect(result.current).toBe('light')
})

it('follows the theme toggle', () => {
  document.documentElement.setAttribute('data-theme', 'dark')
  const { result } = renderHook(() => useResolvedTheme())
  act(() => saveThemeChoice('light'))
  expect(result.current).toBe('light')
})

it('stops listening on unmount', () => {
  const { unmount } = renderHook(() => useResolvedTheme())
  const spy = jest.spyOn(window, 'removeEventListener')
  unmount()
  expect(spy).toHaveBeenCalledWith('sage-theme-change', expect.any(Function))
  spy.mockRestore()
})
