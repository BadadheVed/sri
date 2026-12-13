'use client'

import { useState } from 'react'
import { Button } from '@/components/ui'

type CopyState = 'idle' | 'copied' | 'failed'

const FAILED = 'Your browser did not allow copying. Select the text above and copy it yourself.'

type CopyButtonProps = {
  text: string
  label: string
}

// navigator.clipboard is missing outside secure contexts (plain http on a
// non-localhost address) and the promise rejects when the browser refuses, so
// both end in a message that says what to do instead of a silent no-op.
export function CopyButton({ text, label }: CopyButtonProps) {
  const [state, setState] = useState<CopyState>('idle')

  async function copy() {
    try {
      if (!navigator.clipboard?.writeText) throw new Error('clipboard unavailable')
      await navigator.clipboard.writeText(text)
      setState('copied')
    } catch {
      setState('failed')
    }
  }

  return (
    <div className="flex flex-wrap items-center gap-x-3 gap-y-2">
      <Button type="button" size="sm" onClick={copy}>
        {label}
      </Button>
      {/* role="status" is a polite live region: the result is announced without moving focus. */}
      <span role="status" className="text-sm text-muted">
        {state === 'copied' ? 'Copied.' : state === 'failed' ? FAILED : ''}
      </span>
    </div>
  )
}
