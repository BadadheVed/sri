import type { ComponentProps, ReactNode } from 'react'
import ReactMarkdown, { type Components } from 'react-markdown'
import remarkGfm from 'remark-gfm'
import { Table, TBody, TD, TH, THead, TR } from '@/components/ui'

// An answer is Markdown the model wrote from cluster text an attacker may
// influence, so this renders it as plain React elements and nothing else: no
// raw HTML (react-markdown escapes it), no images (a URL in an image is a
// request the browser makes by itself, which could carry data out), and a link
// is only a link when it is https. Every other link is shown as its text.
function Link({ href, children }: ComponentProps<'a'>) {
  if (typeof href === 'string' && href.startsWith('https://')) {
    return (
      <a
        href={href}
        target="_blank"
        rel="noopener noreferrer"
        className="font-medium underline underline-offset-4 hover:text-accent"
      >
        {children}
      </a>
    )
  }
  return <span>{children}</span>
}

// A heading inside an answer is only emphasis: it must not add to the page's
// own heading outline.
function Strong({ children }: { children?: ReactNode }) {
  return <p className="font-semibold">{children}</p>
}

const components: Components = {
  a: Link,
  img: ({ alt }) => (alt ? <span>{alt}</span> : null),
  h1: Strong,
  h2: Strong,
  h3: Strong,
  h4: Strong,
  h5: Strong,
  h6: Strong,
  ul: ({ children }) => <ul className="list-disc space-y-1 pl-5">{children}</ul>,
  ol: ({ children }) => <ol className="list-decimal space-y-1 pl-5">{children}</ol>,
  blockquote: ({ children }) => <blockquote className="border-l-2 border-line-strong pl-3 text-muted">{children}</blockquote>,
  pre: ({ children }) => (
    <pre className="overflow-x-auto rounded-ctl bg-surface-2 p-3 text-meta [&_code]:bg-transparent [&_code]:p-0">
      {children}
    </pre>
  ),
  code: ({ children }) => <code className="rounded-chip bg-surface-2 px-1 py-0.5 font-mono text-meta">{children}</code>,
  table: ({ children }) => <Table label="Table in the answer">{children}</Table>,
  thead: ({ children }) => <THead>{children}</THead>,
  tbody: ({ children }) => <TBody>{children}</TBody>,
  tr: ({ children }) => <TR>{children}</TR>,
  th: ({ children }) => <TH>{children}</TH>,
  td: ({ children }) => <TD>{children}</TD>,
}

export function Markdown({ children }: { children: string }) {
  return (
    <div className="flex flex-col gap-3 break-words [&_p]:max-w-none">
      <ReactMarkdown remarkPlugins={[remarkGfm]} components={components}>
        {children}
      </ReactMarkdown>
    </div>
  )
}
