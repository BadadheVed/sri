import { CopyButton } from './CopyButton'

export const TOKEN_WARNING = 'Shown once. SAGE stores only a hash. If you lose it, rotate the token from the cluster page.'

// The one place a token is drawn. It is plain text in the page: monospace so
// it can be read back, select-all so a triple click takes all of it when
// copying is not available. The caller owns the value and drops it when done;
// nothing here stores it.
export function TokenReveal({ token }: { token: string }) {
  return (
    <div className="flex flex-col gap-3">
      <div>
        <p className="mb-1.5 text-sm font-medium">Agent token</p>
        <code className="block rounded-ctl border border-line-strong bg-surface-2 p-3 font-mono text-meta break-all select-all">
          {token}
        </code>
      </div>
      <CopyButton text={token} label="Copy token" />
      {/* The rule carries the warning colour; the words keep the text colour for contrast. */}
      <p className="border-l-2 border-warn pl-3 text-sm">{TOKEN_WARNING}</p>
    </div>
  )
}
