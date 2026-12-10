import Link from 'next/link'
import { Button, SelectField, TextField } from '@/components/ui'
import { INCIDENT_STATES, incidentStateInfo, incidentsHref } from '@/lib/incident-state'

type IncidentFiltersProps = {
  cluster?: string
  state?: string
  namespace?: string
}

// A plain GET form: applying it is a navigation to /incidents?state=…, so it
// works before the page's JavaScript has loaded and the result is a link.
export function IncidentFilters({ cluster, state, namespace }: IncidentFiltersProps) {
  const filtered = Boolean(state || namespace)
  return (
    <form method="get" action="/incidents" role="search" aria-label="Filter incidents" className="mb-6 flex flex-wrap items-end gap-3">
      {cluster && <input type="hidden" name="cluster" value={cluster} />}
      <SelectField label="State" name="state" defaultValue={state ?? ''} className="w-full sm:w-52">
        <option value="">All states</option>
        {INCIDENT_STATES.map((s) => (
          <option key={s} value={s}>
            {incidentStateInfo(s).label}
          </option>
        ))}
      </SelectField>
      <TextField label="Namespace" name="namespace" defaultValue={namespace ?? ''} autoComplete="off" className="w-full sm:w-52" />
      <Button type="submit">Apply filters</Button>
      {filtered && (
        <Link
          href={incidentsHref('/incidents', { cluster })}
          className="inline-flex min-h-10 items-center text-sm text-muted underline underline-offset-4 hover:text-text"
        >
          Clear filters
        </Link>
      )}
    </form>
  )
}
