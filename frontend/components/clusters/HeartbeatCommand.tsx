'use client'

import { useState } from 'react'
import { TextField } from '@/components/ui'
import { buildHeartbeatCommand, DEFAULT_BACKEND_URL, validateBackendUrl } from '@/lib/cluster-status'
import { CopyButton } from './CopyButton'

// The agent calls the SAGE backend directly, not the Next proxy this page is
// served from, so the address cannot be guessed from the browser's location.
export function HeartbeatCommand({ token }: { token: string }) {
  const [backendUrl, setBackendUrl] = useState(DEFAULT_BACKEND_URL)
  const { error, warning } = validateBackendUrl(backendUrl)
  const command = error ? null : buildHeartbeatCommand(backendUrl, token)

  return (
    <div className="flex flex-col gap-4">
      <TextField
        label="SAGE backend address"
        hint="Use the address where the SAGE backend is reachable from that cluster."
        value={backendUrl}
        onChange={(event) => setBackendUrl(event.target.value)}
        error={error}
        type="url"
        inputMode="url"
        autoComplete="off"
        spellCheck={false}
        className="max-w-md"
      />
      {warning && <p className="border-l-2 border-warn pl-3 text-sm">{warning}</p>}
      {command !== null && (
        <>
          {/* A focusable region, so a keyboard user can scroll a command wider than the screen. */}
          <pre
            role="region"
            aria-label="Heartbeat command"
            tabIndex={0}
            className="overflow-x-auto rounded-ctl border border-line-strong bg-surface-2 p-3 font-mono text-meta leading-6"
          >
            {command}
          </pre>
          <CopyButton text={command} label="Copy command" />
        </>
      )}
      <p className="border-l-2 border-info pl-3 text-sm">
        SAGE does not ship a cluster agent yet. This command simulates one heartbeat so you can see the connection work; a real agent will send it on a schedule.
      </p>
    </div>
  )
}
