'use client'

import { useEffect, useRef, useState, type FormEvent } from 'react'
import Link from 'next/link'
import { useRouter } from 'next/navigation'
import { Check } from 'lucide-react'
import { AuthMessage } from '@/components/auth/AuthMessage'
import { failureMessage } from '@/components/auth/auth-errors'
import { Button, ButtonLink, SelectField, TextField } from '@/components/ui'
import { ApiError, clusters as clustersApi } from '@/lib/api'
import { ENVIRONMENT_OPTIONS, validateClusterName } from '@/lib/cluster-status'
import { cn } from '@/lib/cn'
import type { Cluster, ClusterEnvironment } from '@/lib/types'
import { HeartbeatCommand } from './HeartbeatCommand'
import { StatusChip } from './StatusChip'
import { TokenReveal } from './TokenReveal'

type Step = 'details' | 'install' | 'verify'

const STEPS: { id: Step; label: string }[] = [
  { id: 'details', label: 'Details' },
  { id: 'install', label: 'Install' },
  { id: 'verify', label: 'Verify' },
]

const POLL_INTERVAL_MS = 3000
const POLL_LIMIT_MS = 10 * 60 * 1000

// A real sequence, so an ordered list. The numbers are CSS counters: they are
// decoration for the order the list already states, and they keep each item's
// text to its label.
function Stepper({ step }: { step: Step }) {
  const current = STEPS.findIndex((s) => s.id === step)
  return (
    <ol aria-label="Steps" className="mb-8 grid grid-cols-3 gap-3 [counter-reset:step]">
      {STEPS.map((s, index) => {
        const done = index < current
        return (
          <li
            key={s.id}
            aria-current={index === current ? 'step' : undefined}
            className={cn(
              'flex items-center gap-2 border-t-2 pt-2 text-sm [counter-increment:step]',
              index <= current ? 'border-accent' : 'border-line',
              index === current ? 'font-semibold text-text' : 'text-muted',
            )}
          >
            {done ? (
              <Check aria-hidden="true" className="size-4 shrink-0 text-accent" />
            ) : (
              <span aria-hidden="true" className="tabular-nums before:content-[counter(step)]" />
            )}
            {s.label}
          </li>
        )
      })}
    </ol>
  )
}

type FieldErrors = { name?: string; environment?: string; form?: string }

// Maps a failed create to the field it belongs to; anything else is a form-level alert.
function createError(error: unknown): FieldErrors {
  if (error instanceof ApiError) {
    // A create that timed out after the server stored the cluster looks like
    // a failure, so the retry meets 409; say where the first attempt's cluster is.
    if (error.code === 'cluster_exists' || error.status === 409) {
      return {
        name: 'A cluster with this name already exists. If a previous attempt created this cluster, open it from the list and rotate its token.',
      }
    }
    if (error.code === 'invalid_name') return { name: error.message }
    if (error.code === 'invalid_environment') return { environment: error.message }
    if (error.status === 403) return { form: 'Only admins can connect clusters.' }
    if (error.status === 401) return { form: 'Your session ended. Sign in again, then connect the cluster.' }
  }
  return { form: failureMessage(error) }
}

// Polls the cluster until its first heartbeat turns it connected. The loop
// chains one timeout after the previous request settles, so slow answers never
// pile up, and the cleanup both cancels the pending timer and ignores a reply
// that lands after the wizard is gone.
function VerifyStep({ cluster }: { cluster: Cluster }) {
  const router = useRouter()
  const [latest, setLatest] = useState(cluster)
  const [checkFailed, setCheckFailed] = useState(false)
  const [gaveUp, setGaveUp] = useState(false)
  const [gone, setGone] = useState(false)

  useEffect(() => {
    let cancelled = false
    let timer: ReturnType<typeof setTimeout> | undefined
    const startedAt = Date.now()

    async function poll() {
      try {
        const fresh = await clustersApi.get(cluster.id)
        if (cancelled) return
        setLatest(fresh)
        setCheckFailed(false)
        if (fresh.status === 'connected') return
      } catch (error) {
        if (cancelled) return
        // Neither of these gets better by asking again: the cluster was
        // deleted, or the session ended.
        if (error instanceof ApiError && error.status === 404) {
          setGone(true)
          return
        }
        if (error instanceof ApiError && error.status === 401) {
          router.replace('/sign-in')
          return
        }
        setCheckFailed(true)
      }
      if (Date.now() - startedAt >= POLL_LIMIT_MS) {
        setGaveUp(true)
        return
      }
      timer = setTimeout(poll, POLL_INTERVAL_MS)
    }

    void poll()
    return () => {
      cancelled = true
      clearTimeout(timer)
    }
  }, [cluster.id, router])

  const connected = latest.status === 'connected'
  const clusterHref = `/clusters/${encodeURIComponent(cluster.id)}`

  return (
    <div className="flex flex-col gap-5">
      <p className="text-muted">Run the command from the previous step. This page checks the status every 3 seconds.</p>
      <div aria-live="polite" className="flex flex-col gap-2">
        {!gone && (
          <div className="flex items-center gap-3">
            <StatusChip cluster={latest} />
          </div>
        )}
        {connected ? (
          <p>{cluster.name} sent a heartbeat and is connected.</p>
        ) : gone ? (
          <p>This cluster no longer exists.</p>
        ) : gaveUp ? (
          <p>SAGE stopped checking after 10 minutes. Open the cluster page to see its status.</p>
        ) : (
          <p>Waiting for the first heartbeat</p>
        )}
        {checkFailed && !connected && !gaveUp && !gone && <p className="text-sm text-muted">SAGE could not check the status. Trying again.</p>}
      </div>
      <div className="flex flex-wrap items-center gap-3">
        {connected ? (
          <ButtonLink href={clusterHref} variant="primary">
            Open {cluster.name}
          </ButtonLink>
        ) : gone ? (
          <Link href="/clusters" className="inline-flex min-h-10 items-center font-medium underline underline-offset-4">
            Back to clusters
          </Link>
        ) : (
          <Link href={clusterHref} className="inline-flex min-h-10 items-center font-medium underline underline-offset-4">
            Finish later
          </Link>
        )}
      </div>
    </div>
  )
}

export function ConnectWizard({ isAdmin }: { isAdmin: boolean }) {
  const router = useRouter()
  const [step, setStep] = useState<Step>('details')
  const [name, setName] = useState('')
  const [environment, setEnvironment] = useState<ClusterEnvironment>(ENVIRONMENT_OPTIONS[0].value)
  const [errors, setErrors] = useState<FieldErrors>({})
  const [submitting, setSubmitting] = useState(false)
  const [cluster, setCluster] = useState<Cluster | null>(null)
  // Held in memory for step 2 only: no storage, no URL, dropped when step 3 opens.
  const [token, setToken] = useState<string | null>(null)

  // A new step is a new screen to a screen reader, so focus moves to its
  // heading. Not on the first render, which would steal focus from the page.
  const headingRef = useRef<HTMLHeadingElement>(null)
  const firstRender = useRef(true)
  useEffect(() => {
    if (firstRender.current) {
      firstRender.current = false
      return
    }
    headingRef.current?.focus()
  }, [step])

  if (!isAdmin) {
    return (
      <div className="flex max-w-2xl flex-col items-start gap-4">
        <AuthMessage tone="notice" className="w-full">
          Only admins can connect clusters.
        </AuthMessage>
        <Link href="/clusters" className="inline-flex min-h-10 items-center font-medium underline underline-offset-4">
          Back to clusters
        </Link>
      </div>
    )
  }

  async function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    if (submitting) return
    const nameError = validateClusterName(name)
    if (nameError) {
      setErrors({ name: nameError })
      return
    }
    setErrors({})
    setSubmitting(true)
    try {
      const created = await clustersApi.create({ name, environment })
      setCluster(created.cluster)
      setToken(created.agent_token)
      setStep('install')
      // The layout owns the cluster list; this is what makes the switcher show the new cluster.
      router.refresh()
    } catch (error) {
      setErrors(createError(error))
    } finally {
      setSubmitting(false)
    }
  }

  function showVerify() {
    setToken(null)
    setStep('verify')
  }

  const headingClass = 'mb-4 text-xl focus:outline-none'

  return (
    <div className="max-w-2xl">
      <Stepper step={step} />

      {step === 'details' && (
        <>
          <h2 ref={headingRef} tabIndex={-1} className={headingClass}>
            Name the cluster
          </h2>
          <form onSubmit={submit} noValidate className="flex flex-col gap-5">
            {errors.form && <AuthMessage tone="error">{errors.form}</AuthMessage>}
            <TextField
              label="Name"
              value={name}
              onChange={(event) => setName(event.target.value)}
              error={errors.name}
              hint="2 to 63 characters: letters, digits, spaces, dots, dashes and underscores."
              autoComplete="off"
              spellCheck={false}
              className="max-w-md"
            />
            <SelectField
              label="Environment"
              value={environment}
              onChange={(event) => setEnvironment(event.target.value as ClusterEnvironment)}
              error={errors.environment}
              className="max-w-md"
            >
              {ENVIRONMENT_OPTIONS.map((option) => (
                <option key={option.value} value={option.value}>
                  {option.label}
                </option>
              ))}
            </SelectField>
            <div className="flex flex-wrap items-center gap-3">
              <Button type="submit" variant="primary" loading={submitting}>
                Create cluster
              </Button>
              <Link href="/clusters" className="inline-flex min-h-10 items-center text-muted underline underline-offset-4 hover:text-text">
                Cancel
              </Link>
            </div>
          </form>
        </>
      )}

      {step === 'install' && token !== null && (
        <>
          <h2 ref={headingRef} tabIndex={-1} className={headingClass}>
            Install the agent
          </h2>
          <div className="flex flex-col gap-8">
            <TokenReveal token={token} />
            <HeartbeatCommand token={token} />
            <div>
              <Button type="button" variant="primary" onClick={showVerify}>
                Continue
              </Button>
              <p className="mt-2 text-sm text-muted">Continue once the token is saved. It is cleared from this page.</p>
            </div>
          </div>
        </>
      )}

      {step === 'verify' && cluster && (
        <>
          <h2 ref={headingRef} tabIndex={-1} className={headingClass}>
            Verify the connection
          </h2>
          <VerifyStep cluster={cluster} />
        </>
      )}
    </div>
  )
}
