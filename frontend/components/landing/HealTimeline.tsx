import type { CSSProperties, ReactNode } from 'react'
import { cn } from '@/lib/cn'

// The recorded self-heal this product is judged by: a bad image tag injected
// on purpose into a test deployment on a 3-node kind cluster. Times are
// seconds since detection. This is real data, not an illustration.
const EVENTS: { time: string; stage: string; detail: ReactNode }[] = [
  {
    time: '0.0 s',
    stage: 'Detected:',
    detail: (
      <>
        pod in <code>failtest</code> cannot pull its image (ImagePullError)
      </>
    ),
  },
  {
    time: '13.5 s',
    stage: 'Diagnosed:',
    detail: (
      <>
        wrong image tag; recommended <code>rollback_deployment</code>, confidence 0.95
      </>
    ),
  },
  { time: '13.9 s', stage: 'Gate:', detail: 'auto mode, action permitted; executed' },
  {
    time: '14.0 s',
    stage: 'Verified:',
    detail: (
      <>
        rollout complete, image back to <code>nginx:1.25</code>
      </>
    ),
  },
  { time: '14.9 s', stage: 'Slack notified', detail: null },
]

// The only motion on the landing page that nobody asked for: the rows appear
// once, one after another. The rule lives next to the markup that uses it, so
// the stagger (--i) and the reduced-motion exit cannot drift apart. Under
// reduced motion the animation is removed outright, not just shortened: the
// stagger delay would otherwise keep the rows invisible while they wait.
const REVEAL_CSS = `
@keyframes sage-reveal {
  from { opacity: 0; transform: translateY(6px); }
  to { opacity: 1; transform: none; }
}
.sage-heal-row {
  animation: sage-reveal 420ms ease-out both;
  animation-delay: calc(var(--i) * 220ms);
}
@media (prefers-reduced-motion: reduce) {
  .sage-heal-row { animation: none; }
}
`

type HealTimelineProps = {
  /** Reveal the rows one by one on load. Only the landing hero does. */
  animate?: boolean
  /** Smaller type, for the side panel on the auth pages. */
  compact?: boolean
  className?: string
}

export function HealTimeline({ animate = false, compact = false, className }: HealTimelineProps) {
  return (
    <figure className={className}>
      {animate && <style dangerouslySetInnerHTML={{ __html: REVEAL_CSS }} />}
      {/* role="list": Safari drops list semantics once list-style is none. */}
      <ol role="list" aria-label="Recorded self-heal timeline" className="border-b border-line">
        {EVENTS.map(({ time, stage, detail }, index) => (
          <li
            key={time}
            style={{ '--i': index } as CSSProperties}
            className={cn(
              'grid border-t border-line',
              compact
                ? 'grid-cols-[3.75rem_1fr] gap-x-3 py-2.5 text-sm'
                : 'grid-cols-[4.75rem_1fr] gap-x-4 py-3.5 sm:grid-cols-[6rem_1fr] sm:gap-x-6 sm:py-4',
              animate && 'sage-heal-row',
            )}
          >
            <span
              data-time
              className={cn(
                'font-display font-semibold tabular-nums whitespace-nowrap text-accent',
                compact ? 'text-base' : 'text-xl sm:text-2xl',
              )}
            >
              {time}
            </span>
            {/* Monospace runs wider than the body face, so the identifiers are set a touch smaller. */}
            <p className={cn('text-text [&_code]:text-[0.9em]', !compact && 'text-base sm:text-lg')}>
              <span className="font-medium">{stage}</span>
              {detail && <> {detail}</>}
            </p>
          </li>
        ))}
      </ol>
      <figcaption className="mt-3 text-sm text-muted">
        Recorded on a 3-node kind cluster. Failure injected on purpose.
      </figcaption>
    </figure>
  )
}
