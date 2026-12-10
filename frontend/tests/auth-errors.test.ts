import { ApiError } from '@/lib/api'
import { failureMessage, GENERIC_FAILURE, SERVER_FAILED } from '@/components/auth/auth-errors'

describe('failureMessage', () => {
  test('uses the shared wording for gateway and server errors', () => {
    expect(failureMessage(new ApiError(502, 'unknown', 'Bad Gateway'))).toMatch(/could not reach its backend/)
    expect(failureMessage(new ApiError(500, 'internal', 'boom'))).toBe(SERVER_FAILED)
  })

  test('a network failure (fetch throws a TypeError) reads as the backend being unreachable', () => {
    expect(failureMessage(new TypeError('Failed to fetch'))).toMatch(/could not reach its backend/)
  })

  test('uses the server message for a client error', () => {
    expect(failureMessage(new ApiError(400, 'invalid_name', 'Use 2 to 63 characters.'))).toBe('Use 2 to 63 characters.')
  })

  test('never returns an empty string: an ApiError with no message falls back', () => {
    expect(failureMessage(new ApiError(400, 'unknown', ''))).toBe(GENERIC_FAILURE)
  })

  test.each([['a string'], [undefined], [null], [42], [{}]])('a thrown non-Error (%j) gives the generic message', (value) => {
    expect(failureMessage(value)).toBe(GENERIC_FAILURE)
  })
})
