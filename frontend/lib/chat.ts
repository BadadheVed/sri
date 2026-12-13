// What the cluster chat page needs besides the call itself: the size limits the
// backend enforces, and the words for each way a question can fail.

import { failureMessage } from '@/components/auth/auth-errors'
import { ApiError } from '@/lib/api'
import type { ChatMessage } from '@/lib/types'

// The same numbers as backend/internal/api/chat.go: it refuses a conversation
// beyond them rather than trimming it.
export const LIMITS = { messages: 20, content: 4000, total: 20000 } as const

export const SUGGESTIONS = [
  'What is the state of my cluster?',
  'Which pods are unhealthy, and why?',
  'Are all my nodes ready?',
] as const

// The newest part of the conversation that fits the backend's limits, always
// ending with the latest question. Without this a long answer (or the twenty-
// first message) would make every later question fail with a 400. Older turns
// drop out of what the model sees; they stay on screen.
export function boundHistory(turns: ChatMessage[]): ChatMessage[] {
  const kept: ChatMessage[] = []
  let total = 0
  for (let i = turns.length - 1; i >= 0 && kept.length < LIMITS.messages; i--) {
    const content = turns[i].content.slice(0, LIMITS.content)
    if (kept.length > 0 && total + content.length > LIMITS.total) break
    kept.unshift({ role: turns[i].role, content })
    total += content.length
  }
  return kept
}

const MESSAGES: Record<string, string> = {
  chat_unavailable: "SAGE's AI service is not reachable right now. Try again in a moment.",
  chat_timeout: 'The answer took too long. Try a narrower question, for example about one namespace.',
  tools_disabled: 'An admin needs to switch on the cluster tools in Settings -> Permissions',
  rate_limited: 'You are asking too fast. Wait a minute and try again.',
  chat_disabled: 'The cluster chat is not enabled on this server.',
  model_unavailable: 'The AI model could not be reached. An admin can check the model settings.',
  chat_failed: 'The chat could not answer this time. Try again.',
}

// Plain words for a failed question, chosen by the backend's error code.
export function chatErrorMessage(error: unknown): string {
  if (error instanceof ApiError) {
    if (MESSAGES[error.code]) return MESSAGES[error.code]
    if (error.status === 429) return MESSAGES.rate_limited
    if (error.status === 401) return 'Your session has ended. Sign in again, then ask again.'
  }
  return failureMessage(error)
}
