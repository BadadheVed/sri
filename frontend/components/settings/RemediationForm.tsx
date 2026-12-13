'use client'

import { useEffect, useId, useRef, useState, type FormEvent } from 'react'
import { AuthMessage } from '@/components/auth/AuthMessage'
import { useShell } from '@/components/shell/ShellProvider'
import { Button, Dialog, TextField } from '@/components/ui'
import { ApiError, settings as settingsApi } from '@/lib/api'
import { MODE_DESCRIPTIONS, autoSwitchPlan } from '@/lib/permissions'
import type { RemediationMode, RemediationSettings } from '@/lib/types'
import { ReadOnlyNotice } from './ReadOnlyNotice'
import { settingsErrorMessage } from './settings-errors'

const LIMIT_ERROR = 'Enter a whole number from 1 to 20.'

const MODES: { value: RemediationMode; title: string; description: string }[] = [
  {
    value: 'manual',
    title: 'Manual',
    description: MODE_DESCRIPTIONS.manual,
  },
  {
    value: 'auto',
    title: 'Auto',
    description: MODE_DESCRIPTIONS.auto,
  },
]

// The text box holds a string so a half-typed value is not rewritten under the
// cursor; this is the only place it becomes a number.
function parseLimit(text: string): number | null {
  if (!/^\d+$/.test(text.trim())) return null
  const value = Number(text)
  return value >= 1 && value <= 20 ? value : null
}

type RemediationFormProps = {
  initial: RemediationSettings
  /** Names of the fix actions that are switched on, for the auto confirmation. */
  enabledActions: string[]
  /** Which of those always ask on Slack, even in auto mode. */
  alwaysAskActions?: string[]
}

export function RemediationForm({ initial, enabledActions, alwaysAskActions = [] }: RemediationFormProps) {
  const plan = autoSwitchPlan(enabledActions, alwaysAskActions)
  const { isAdmin } = useShell()
  const id = useId()
  const [saved, setSaved] = useState(initial)
  const [mode, setMode] = useState<RemediationMode>(initial.mode)
  const [limit, setLimit] = useState(String(initial.max_auto_remediations))
  const [confirming, setConfirming] = useState(false)
  const [saving, setSaving] = useState(false)
  const [done, setDone] = useState(false)
  const [formError, setFormError] = useState<string | null>(null)
  const [limitError, setLimitError] = useState<string | undefined>()
  const statusRef = useRef<HTMLParagraphElement>(null)
  const manualRef = useRef<HTMLInputElement>(null)
  const afterClose = useRef<'manual' | null>(null)

  // Saving leaves Save changes disabled, which would drop focus onto the page;
  // the Saved line is the stable place to land.
  useEffect(() => {
    if (done) statusRef.current?.focus()
  }, [done])

  // The dialog gives focus back to Save changes when it closes, which is
  // disabled once the choice is put back. Runs after the dialog's own cleanup.
  useEffect(() => {
    if (!confirming && afterClose.current === 'manual') manualRef.current?.focus()
    if (!confirming) afterClose.current = null
  }, [confirming])

  const dirty = mode !== saved.mode || limit !== String(saved.max_auto_remediations)

  function edit() {
    setDone(false)
    setFormError(null)
  }

  async function save(next: { mode: RemediationMode; max_auto_remediations: number }) {
    setSaving(true)
    setFormError(null)
    try {
      const result = await settingsApi.putRemediation(next)
      setSaved(result)
      setMode(result.mode)
      setLimit(String(result.max_auto_remediations))
      setDone(true)
    } catch (failure) {
      if (failure instanceof ApiError && failure.code === 'invalid_max_auto_remediations') {
        setLimitError(failure.message)
      } else {
        setFormError(settingsErrorMessage(failure))
      }
    } finally {
      setSaving(false)
      setConfirming(false)
    }
  }

  function submit(event: FormEvent) {
    event.preventDefault()
    if (!dirty || saving || !isAdmin) return
    const max = parseLimit(limit)
    if (max === null) {
      setLimitError(LIMIT_ERROR)
      return
    }
    setLimitError(undefined)
    // Handing control to the AI is the one change that asks first. Going back
    // to manual only makes SAGE more careful.
    if (mode === 'auto' && saved.mode !== 'auto') setConfirming(true)
    else void save({ mode, max_auto_remediations: max })
  }

  function keepManual() {
    afterClose.current = 'manual'
    setMode(saved.mode)
    setConfirming(false)
  }

  function confirmAuto() {
    const max = parseLimit(limit)
    if (max !== null) void save({ mode, max_auto_remediations: max })
  }

  return (
    <form onSubmit={submit} className="flex max-w-2xl flex-col gap-8" noValidate>
      {!isAdmin && <ReadOnlyNotice />}

      <fieldset disabled={!isAdmin} className="min-w-0">
        <legend className="mb-3 text-lg font-semibold">Remediation mode</legend>
        <div className="flex flex-col divide-y divide-line border-y border-line">
          {MODES.map(({ value, title, description }) => (
            <label
              key={value}
              className="flex cursor-pointer items-start gap-3 py-4 has-[:disabled]:cursor-not-allowed has-[:disabled]:opacity-60"
            >
              <input
                type="radio"
                name={`${id}-mode`}
                ref={value === 'manual' ? manualRef : undefined}
                value={value}
                checked={mode === value}
                onChange={() => {
                  setMode(value)
                  edit()
                }}
                aria-describedby={`${id}-${value}`}
                className="mt-0.5 size-5 shrink-0 cursor-[inherit] appearance-none rounded-full border border-line-strong bg-surface transition-colors checked:border-[6px] checked:border-accent"
              />
              <span className="min-w-0">
                <span className="block text-[15px] font-medium">{title}</span>
                <span id={`${id}-${value}`} className="block text-sm text-muted">
                  {description}
                </span>
              </span>
            </label>
          ))}
        </div>
      </fieldset>

      <TextField
        label="Automatic fixes per workload"
        type="number"
        inputMode="numeric"
        min={1}
        max={20}
        step={1}
        value={limit}
        disabled={!isAdmin}
        error={limitError}
        hint="After this many, SAGE stops acting on that workload and reports it. Resets when the backend restarts. Default 5."
        className="max-w-xs"
        onChange={(event) => {
          setLimit(event.target.value)
          setLimitError(undefined)
          edit()
        }}
      />

      {formError && <AuthMessage tone="error">{formError}</AuthMessage>}

      <div className="flex flex-wrap items-center gap-4 border-t border-line pt-5">
        <Button type="submit" variant="primary" disabled={!isAdmin || !dirty} loading={saving && !confirming}>
          Save changes
        </Button>
        <p ref={statusRef} role="status" tabIndex={-1} className="text-sm text-good focus:outline-none">
          {done ? 'Saved' : ''}
        </p>
        <p className="ml-auto text-sm text-muted">
          {saved.source === 'stored' ? 'Using the stored setting' : 'Using the server default'}
        </p>
      </div>

      <Dialog
        open={confirming}
        onClose={() => !saving && keepManual()}
        title="Switch to automatic remediation?"
        description={
          enabledActions.length === 0
            ? 'No actions are enabled, so SAGE will not run any fix by itself. The safety floor still applies: deleting volumes, scaling to zero and deleting a node always need a person.'
            : plan.runs.length > 0
              ? 'SAGE will run these without asking. The safety floor still applies: deleting volumes, scaling to zero and deleting a node always need a person.'
              : 'No enabled action will run without asking. The safety floor still applies: deleting volumes, scaling to zero and deleting a node always need a person.'
        }
        actions={
          <>
            <Button type="button" variant="secondary" onClick={keepManual} disabled={saving}>
              Keep manual
            </Button>
            <Button type="button" variant="danger" onClick={confirmAuto} loading={saving}>
              Switch to auto
            </Button>
          </>
        }
      >
        {plan.runs.length > 0 && (
          <ul className="flex flex-col gap-1">
            {plan.runs.map((name) => (
              <li key={name} className="font-mono text-sm">
                {name}
              </li>
            ))}
          </ul>
        )}
        {plan.asks.length > 0 && (
          <>
            <p className="mt-3 text-sm">These still ask on Slack first, in auto mode too:</p>
            <ul className="mt-1 flex flex-col gap-1">
              {plan.asks.map((name) => (
                <li key={name} className="font-mono text-sm">
                  {name}
                </li>
              ))}
            </ul>
          </>
        )}
      </Dialog>
    </form>
  )
}
