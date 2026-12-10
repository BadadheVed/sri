import { safeNext } from '@/lib/safe-next'

describe('safeNext', () => {
  test.each(['/overview', '/clusters?x=1', '/incidents/abc-123', '/settings/permissions#floor', '/'])(
    'accepts the in-app path %s',
    (path) => {
      expect(safeNext(path)).toBe(path)
    },
  )

  test.each([
    ['a protocol-relative URL', '//evil.com'],
    ['a protocol-relative URL with a path', '//evil.com/overview'],
    ['a backslash after the slash', '/\\evil.com'],
    ['a backslash anywhere', '/overview\\..\\x'],
    ['an absolute https URL', 'https://evil.com'],
    ['an absolute http URL', 'http://evil.com/overview'],
    ['a javascript URL', 'javascript:alert(1)'],
    ['a data URL', 'data:text/html,hi'],
    ['a relative path without a leading slash', 'overview'],
    ['an embedded scheme', '/redirect?to=https://evil.com'],
    ['an embedded scheme in a fragment', '/overview#://x'],
    ['a newline', '/overview\nSet-Cookie: x=1'],
    ['a carriage return', '/overview\r'],
    ['a tab, which browsers strip so /<tab>/evil.com becomes //evil.com', '/\t/evil.com'],
    ['a NUL byte', '/over\u0000view'],
    ['a DEL character', '/over\u007fview'],
    ['an empty string', ''],
  ])('rejects %s', (_label, raw) => {
    expect(safeNext(raw)).toBeNull()
  })

  test('rejects missing values', () => {
    expect(safeNext(undefined)).toBeNull()
    expect(safeNext(null)).toBeNull()
  })

  test('accepts a path of exactly 512 characters and rejects one more', () => {
    const atLimit = '/' + 'a'.repeat(511)
    expect(atLimit).toHaveLength(512)
    expect(safeNext(atLimit)).toBe(atLimit)
    expect(safeNext(atLimit + 'a')).toBeNull()
  })

  test('does not trim: a leading space is not an in-app path', () => {
    expect(safeNext(' /overview')).toBeNull()
  })
})
