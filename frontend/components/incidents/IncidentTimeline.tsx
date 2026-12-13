import { buildTimeline, formatAbsoluteTime, formatClockTime } from '@/lib/incident-state'
import type { IncidentDetail } from '@/lib/types'

// Chronological, so an ordered list. Times are UTC clock times; the full
// stamp is in the title.
export function IncidentTimeline({ incident }: { incident: IncidentDetail }) {
  const entries = buildTimeline(incident)
  if (entries.length === 0) {
    return <p className="text-muted">Nothing has been recorded for this incident yet.</p>
  }
  return (
    <ol className="border-l border-line-strong">
      {entries.map((entry) => (
        <li key={entry.key} className="relative grid gap-x-4 py-2 pl-5 sm:grid-cols-[6.5rem_1fr]">
          <span aria-hidden="true" className="absolute top-[1.1rem] -left-[4.5px] size-2 rounded-full bg-accent" />
          <time
            dateTime={entry.at}
            title={formatAbsoluteTime(entry.at)}
            className="font-mono text-meta leading-6 text-muted tabular-nums"
          >
            {formatClockTime(entry.at)}
          </time>
          <div className="min-w-0">
            <p>
              {entry.text}
              {entry.actor && <span className="ml-2 text-sm text-muted">{entry.actor}</span>}
            </p>
            {entry.note && <p className="text-sm text-muted">{entry.note}</p>}
          </div>
        </li>
      ))}
    </ol>
  )
}
