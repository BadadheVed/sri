'use client'

import { Fragment, useEffect, useRef, useState, type FormEvent, type KeyboardEvent } from 'react'
import { SendHorizontal } from 'lucide-react'
import { AuthMessage } from '@/components/auth/AuthMessage'
import { Button } from '@/components/ui'
import { chat } from '@/lib/api'
import { boundHistory, chatErrorMessage, LIMITS, SUGGESTIONS } from '@/lib/chat'
import type { ChatMessage } from '@/lib/types'
import { Markdown } from './Markdown'

// A turn on screen. tools is what an answer used, in the order it was first used.
type Turn = ChatMessage & { tools?: string[] }

// The conversation lives in this component's state only: reloading the page
// starts a new one, and nothing is saved on the server.
export function Chat() {
  const [turns, setTurns] = useState<Turn[]>([])
  const [draft, setDraft] = useState('')
  const [loading, setLoading] = useState(false)
  const [error, setError] = useState<string | null>(null)
  const pending = useRef<AbortController | null>(null)
  const end = useRef<HTMLDivElement>(null)

  // Leaving the page drops the question in flight instead of updating a gone component.
  useEffect(() => () => pending.current?.abort(), [])
  // jsdom has no scrollIntoView.
  useEffect(() => {
    end.current?.scrollIntoView?.({ block: 'end' })
  }, [turns, loading, error])

  async function send(text: string) {
    const question = text.trim()
    if (!question || loading) return
    const next: Turn[] = [...turns, { role: 'user', content: question }]
    setTurns(next)
    setDraft('')
    setError(null)
    setLoading(true)
    const controller = new AbortController()
    pending.current = controller
    try {
      const answer = await chat(boundHistory(next), controller.signal)
      const tools = [...new Set(answer.tool_calls.map((call) => call.name))]
      setTurns([...next, { role: 'assistant', content: answer.reply, tools }])
    } catch (failure) {
      if (!controller.signal.aborted) setError(chatErrorMessage(failure))
    } finally {
      if (!controller.signal.aborted) setLoading(false)
    }
  }

  function onSubmit(event: FormEvent) {
    event.preventDefault()
    void send(draft)
  }

  // Enter sends, Shift+Enter adds a line. Enter that confirms an input-method
  // composition (Japanese, Chinese) is not a send.
  function onKeyDown(event: KeyboardEvent<HTMLTextAreaElement>) {
    if (event.key !== 'Enter' || event.shiftKey || event.nativeEvent.isComposing) return
    event.preventDefault()
    void send(draft)
  }

  return (
    <div className="flex flex-col gap-6">
      {turns.length === 0 ? (
        <section aria-labelledby="chat-empty" className="flex flex-col gap-4 py-6">
          <h2 id="chat-empty" className="text-xl">
            Ask about your cluster
          </h2>
          <p className="text-muted">
            Pods, deployments, nodes and their recent events. SAGE looks at the cluster as it is now and answers with real names.
          </p>
          <div className="flex flex-wrap gap-2">
            {SUGGESTIONS.map((suggestion) => (
              <Button key={suggestion} type="button" data-prompt="" disabled={loading} onClick={() => void send(suggestion)}>
                {suggestion}
              </Button>
            ))}
          </div>
        </section>
      ) : (
        <div role="log" aria-label="Conversation" className="flex flex-col gap-5">
          {turns.map((turn, index) =>
            turn.role === 'user' ? (
              <article key={index} aria-label="You" className="flex justify-end">
                <p className="max-w-[85%] rounded-panel bg-surface-2 px-4 py-2.5 break-words whitespace-pre-wrap">{turn.content}</p>
              </article>
            ) : (
              <article key={index} aria-label="SAGE" className="rounded-panel border border-line bg-surface p-4">
                <Markdown>{turn.content}</Markdown>
                <p className="mt-3 max-w-none border-t border-line pt-2 text-meta text-muted">
                  {turn.tools && turn.tools.length > 0 ? (
                    <>
                      Checked:{' '}
                      {turn.tools.map((tool, i) => (
                        <Fragment key={tool}>
                          {i > 0 && ', '}
                          <code className="font-mono">{tool}</code>
                        </Fragment>
                      ))}
                    </>
                  ) : (
                    'No cluster data was read for this answer.'
                  )}
                </p>
              </article>
            ),
          )}
        </div>
      )}

      {loading && (
        <p role="status" className="text-muted">
          Looking at your cluster...
        </p>
      )}
      {error && <AuthMessage tone="error">{error}</AuthMessage>}
      <div ref={end} />

      <form onSubmit={onSubmit} className="sticky bottom-0 -mx-4 flex flex-col gap-2 border-t border-line bg-bg px-4 pt-3 pb-4 sm:-mx-8 sm:px-8">
        <label htmlFor="chat-question" className="sr-only">
          Your question
        </label>
        <div className="flex items-end gap-2">
          <textarea
            id="chat-question"
            rows={2}
            maxLength={LIMITS.content}
            value={draft}
            onChange={(event) => setDraft(event.target.value)}
            onKeyDown={onKeyDown}
            placeholder="Ask about pods, deployments or nodes. Enter sends, Shift+Enter adds a line."
            className="block min-h-10 w-full resize-y rounded-ctl border border-line-strong bg-surface px-3 py-2 text-[15px] text-text placeholder:text-muted"
          />
          <Button type="submit" variant="primary" loading={loading} disabled={!draft.trim()}>
            <SendHorizontal aria-hidden="true" className="size-4" />
            Send
          </Button>
        </div>
        <p role="note" className="max-w-none text-meta text-muted">
          Read-only: SAGE reads your cluster live and cannot change anything. Fixes go through incidents and Slack approvals. It cannot read pod logs yet. Answers can be wrong, so check anything important.
        </p>
      </form>
    </div>
  )
}
