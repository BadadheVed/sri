import type { ReactNode } from 'react'

type PageHeaderProps = {
  title: string
  /** One line saying what the screen shows. */
  description?: string
  /** Page-level controls, right-aligned from the sm breakpoint. */
  actions?: ReactNode
}

// Every screen opens with this, so titles, spacing and the rule below them
// stay the same from one screen to the next. A rule, not a card, closes it.
export function PageHeader({ title, description, actions }: PageHeaderProps) {
  return (
    <header className="mb-8 flex flex-col gap-4 border-b border-line pb-6 sm:flex-row sm:items-end sm:justify-between">
      <div className="min-w-0">
        <h1 className="font-display text-3xl font-semibold tracking-[-0.02em]">{title}</h1>
        {description && <p className="mt-2 text-muted">{description}</p>}
      </div>
      {actions && <div className="flex shrink-0 flex-wrap items-center gap-2">{actions}</div>}
    </header>
  )
}
