import { cn } from '@/lib/cn'

describe('cn', () => {
  test('joins class names in order', () => {
    expect(cn('a', 'b', 'c')).toBe('a b c')
  })

  test('drops false, null, undefined and empty values', () => {
    expect(cn('a', false, null, undefined, '', 'b')).toBe('a b')
  })

  test('supports conditional classes', () => {
    const active = true
    const disabled = false
    expect(cn('base', active && 'is-active', disabled && 'is-disabled')).toBe('base is-active')
  })

  test('returns an empty string when nothing is usable', () => {
    expect(cn(false, null, undefined)).toBe('')
    expect(cn()).toBe('')
  })
})
