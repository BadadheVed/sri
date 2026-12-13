'use client'

import { useEffect, useId, useRef, useState, type ReactNode } from 'react'
import Link from 'next/link'
import { Lock } from 'lucide-react'
import { useShell } from '@/components/shell/ShellProvider'
import { Button, Chip, Dialog, type ChipTone } from '@/components/ui'
import { settings as settingsApi } from '@/lib/api'
import { withCluster } from '@/lib/cluster-context'
import {
  ACTION_DESCRIPTIONS,
  ACTION_NOTES,
  AUTO_ONLY_ACTIONS,
  FLOOR_DESCRIPTIONS,
  READ_TOOL_DESCRIPTIONS,
  READ_TOOL_NOTES,
  diffSelection,
  effectiveState,
  permissionSentence,
} from '@/lib/permissions'
import type { EffectiveAction, PermissionsSettings, RemediationMode } from '@/lib/types'
import { PermissionRow } from './PermissionRow'
import { ReadOnlyNotice } from './ReadOnlyNotice'
import { SaveBar } from './SaveBar'
import { settingsErrorMessage } from './settings-errors'

const CHIPS: Record<EffectiveAction, { label: string; tone: ChipTone }> = {
  auto: { label: 'Runs automatically', tone: 'good' },
  approval: { label: 'Held for approval', tone: 'warn' },
  disabled: { label: 'Disabled', tone: 'neutral' },
}

// An approval-only action asks on Slack in every mode, so it never reads as
// "Runs automatically" or as an ordinary held fix.
const ALWAYS_ASKS: { label: string; tone: ChipTone } = { label: 'Always asks on Slack', tone: 'warn' }

// An auto-only action neither runs nor asks in manual mode.
const IDLE_IN_MANUAL: { label: string; tone: ChipTone } = { label: 'Does nothing in manual mode', tone: 'neutral' }

function chipFor(mode: RemediationMode, on: boolean, approvalOnly: boolean, autoOnly: boolean): { label: string; tone: ChipTone } {
  if (approvalOnly && on) return ALWAYS_ASKS
  if (autoOnly && on && mode !== 'auto') return IDLE_IN_MANUAL
  return CHIPS[effectiveState(mode, on, autoOnly)]
}

// The one-line description, then a second line when there is a note.
function withNote(description: string | undefined, note: string | undefined): ReactNode {
  if (!note) return description
  return (
    <>
      {description && <span className="block">{description}</span>}
      <span className="block">{note}</span>
    </>
  )
}

// What the "allow these actions" dialog promises. Approval-only actions are
// never promised to run without asking.
function confirmNote(mode: RemediationMode, added: string[], alwaysAsk: Set<string>): string {
  const asks = added.filter((name) => alwaysAsk.has(name))
  if (mode !== 'auto') {
    // An auto-only action neither waits nor runs in manual mode; do not call it held.
    const idle = added.filter((name) => AUTO_ONLY_ACTIONS.has(name))
    if (idle.length === 0) return 'Each fix will wait for approval.'
    const note = `${idle.join(', ')} does nothing in manual mode: it runs only in auto mode.`
    return idle.length === added.length ? note : `Each other fix will wait for approval. ${note}`
  }
  if (asks.length === added.length) return 'Each fix will wait for approval.'
  if (asks.length === 0) return 'These will run without asking.'
  return `These will run without asking, except ${asks.join(', ')}, which always asks on Slack first.`
}

type Selection = { actions: string[]; tools: string[] }

function selectionOf(permissions: PermissionsSettings): Selection {
  return {
    actions: permissions.actions.filter((a) => a.enabled).map((a) => a.name),
    tools: permissions.read_tools.filter((t) => t.enabled).map((t) => t.name),
  }
}

function toggled(list: string[], name: string, on: boolean): string[] {
  const rest = list.filter((n) => n !== name)
  return on ? [...rest, name] : rest
}

// Shown above the read tools when the backend has no runtime config token. The
// switches still save, so they are not disabled; they just change nothing yet.
const READ_TOOLS_NOT_ENFORCED =
  'These switches are not in effect on this install. The AI service has no runtime config token, so it uses every read tool, including pod logs. Set runtimeConfigToken in the Helm values to enforce them.'

function Band({
  title,
  description,
  icon,
  notice,
  note,
  children,
}: {
  title: string
  description: string
  icon?: ReactNode
  notice?: string
  note?: string
  children: ReactNode
}) {
  const id = useId()
  return (
    <section aria-labelledby={id} className="border-t border-line-strong py-8 first:border-t-0 first:pt-0">
      <h2 id={id} className="flex items-center gap-2.5 font-display text-2xl font-semibold tracking-[-0.01em]">
        {icon}
        {title}
      </h2>
      <p className="mt-1.5 max-w-2xl text-muted">{description}</p>
      {notice && <ReadOnlyNotice className="mt-4 max-w-2xl">{notice}</ReadOnlyNotice>}
      <ul className="mt-5 flex flex-col">{children}</ul>
      {note && <p className="mt-4 max-w-2xl text-sm text-muted">{note}</p>}
    </section>
  )
}

type TrustLadderProps = {
  initial: PermissionsSettings
  /** From the server page. It is changed on Mode and limits, not here. */
  mode: RemediationMode
}

// Three rungs from least to most dangerous: look, fix reversibly, never
// without a human. Bands are separated by rules and carry no fill, so the
// order and the type size do the work.
export function TrustLadder({ initial, mode }: TrustLadderProps) {
  const { isAdmin, activeCluster } = useShell()
  const [saved, setSaved] = useState(initial)
  const [selection, setSelection] = useState<Selection>(() => selectionOf(initial))
  const [confirming, setConfirming] = useState(false)
  const [saving, setSaving] = useState(false)
  const [done, setDone] = useState(false)
  const [error, setError] = useState<string | null>(null)
  const statusRef = useRef<HTMLParagraphElement>(null)
  const sentenceRef = useRef<HTMLParagraphElement>(null)

  // A save removes the save bar, taking the focused button with it. The Saved
  // line is the stable place to land, and is announced there.
  useEffect(() => {
    const status = statusRef.current
    if (!done || !status) return
    // The line sits at the top of a long page and Save was at the bottom, so a
    // plain focus() would jump there. Take focus without scrolling, then bring
    // the line into view with the least movement.
    status.focus({ preventScroll: true })
    // Not in every environment (jsdom lacks it).
    status.scrollIntoView?.({ block: 'nearest' })
  }, [done])

  const floor = new Set(saved.safety_floor)
  // A name on the floor is never a fix the person can switch on, whatever the list says.
  const actions = saved.actions.filter((a) => !floor.has(a.name))
  const actionNames = actions.map((a) => a.name)
  const alwaysAsk = new Set(actions.filter((a) => a.approval_only).map((a) => a.name))
  const baseline = selectionOf({ ...saved, actions })
  const actionDiff = diffSelection(baseline.actions, selection.actions)
  const toolDiff = diffSelection(baseline.tools, selection.tools)
  const changes = actionDiff.added.length + actionDiff.removed.length + toolDiff.added.length + toolDiff.removed.length

  function change(next: Selection) {
    setSelection(next)
    setDone(false)
    setError(null)
  }

  function discard() {
    // Discard is about to disappear with the save bar; move focus first.
    sentenceRef.current?.focus()
    setSelection(baseline)
    setError(null)
  }

  async function save() {
    setSaving(true)
    setError(null)
    try {
      const result = await settingsApi.putPermissions({
        enabled_actions: actionNames.filter((n) => selection.actions.includes(n)),
        enabled_read_tools: saved.read_tools.map((t) => t.name).filter((n) => selection.tools.includes(n)),
      })
      setSaved(result)
      setSelection(selectionOf(result))
      setDone(true)
    } catch (failure) {
      setError(settingsErrorMessage(failure))
    } finally {
      setSaving(false)
      setConfirming(false)
    }
  }

  // Turning a fix on widens what SAGE may do, so it is confirmed. Turning
  // things off, and read-only tools, are not.
  function requestSave() {
    if (actionDiff.added.length > 0) setConfirming(true)
    else void save()
  }

  const sentence = permissionSentence(mode, selection.actions, actionNames, [...alwaysAsk], actionNames.filter((n) => AUTO_ONLY_ACTIONS.has(n)))

  return (
    <div className="flex flex-col">
      {!isAdmin && <ReadOnlyNotice className="mb-6" />}

      <div className="pb-8">
        <p ref={sentenceRef} tabIndex={-1} aria-live="polite" className="max-w-3xl text-lg focus:outline-none">
          {sentence}
        </p>
        <p className="mt-2 text-sm text-muted">
          The mode is set under{' '}
          <Link
            href={withCluster('/settings/remediation', activeCluster?.id ?? null)}
            className="font-medium text-text underline underline-offset-4"
          >
            Mode and limits
          </Link>
          .
        </p>
        {/* Always in the page so a screen reader has the live region before it fills. */}
        <p
          ref={statusRef}
          role="status"
          tabIndex={-1}
          className={done ? 'mt-2 text-sm text-good focus:outline-none' : 'sr-only'}
        >
          {done ? 'Saved' : ''}
        </p>
      </div>

      <Band
        title="Look"
        description="Read-only tools the AI uses to investigate. They cannot change the cluster."
        // A missing field means an older backend, which has no such warning to give.
        notice={saved.read_tools_enforced === false ? READ_TOOLS_NOT_ENFORCED : undefined}
        note="Advisory: the AI service applies these limits. The read-only tool server does not enforce them itself."
      >
        {saved.read_tools.map(({ name }) => (
          <PermissionRow
            key={name}
            name={name}
            description={withNote(READ_TOOL_DESCRIPTIONS[name], READ_TOOL_NOTES[name])}
            checked={selection.tools.includes(name)}
            onChange={(on) => change({ ...selection, tools: toggled(selection.tools, name, on) })}
            disabled={!isAdmin || saving}
          />
        ))}
      </Band>

      <Band title="Fix reversibly" description="Actions SAGE can run. Most can be undone; cleaning up a failed pod removes it for good (its reason is kept in the audit log).">
        {actions.map(({ name, label: actionLabel, approval_only }) => {
          const on = selection.actions.includes(name)
          const { label, tone } = chipFor(mode, on, Boolean(approval_only), AUTO_ONLY_ACTIONS.has(name))
          return (
            <PermissionRow
              key={name}
              name={name}
              description={withNote(actionLabel || ACTION_DESCRIPTIONS[name], ACTION_NOTES[name])}
              checked={on}
              onChange={(next) => change({ ...selection, actions: toggled(selection.actions, name, next) })}
              disabled={!isAdmin || saving}
              chip={<Chip tone={tone}>{label}</Chip>}
            />
          )
        })}
      </Band>

      <Band
        title="Never without a human"
        description="Deleting volumes, scaling to zero and deleting a node always need a person, in every mode. No setting changes that."
        icon={<Lock aria-hidden="true" className="size-5 text-muted" />}
      >
        {saved.safety_floor.map((name) => (
          <PermissionRow
            key={name}
            name={name}
            description={
              <>
                {FLOOR_DESCRIPTIONS[name] && <span className="block">{FLOOR_DESCRIPTIONS[name]}</span>}
                <span className="block">Locked by the safety floor. SAGE never does this on its own.</span>
              </>
            }
            checked={false}
            onChange={() => {}}
            locked
          />
        ))}
      </Band>

      {isAdmin && changes > 0 && (
        <SaveBar changes={changes} saveLabel="Save permissions" saving={saving && !confirming} error={error} onSave={requestSave} onDiscard={discard} />
      )}

      <Dialog
        open={confirming}
        onClose={() => !saving && setConfirming(false)}
        title="Allow these actions?"
        description={`SAGE will be allowed to run: ${actionDiff.added.join(', ')}`}
        actions={
          <>
            <Button type="button" variant="secondary" onClick={() => setConfirming(false)} disabled={saving}>
              Cancel
            </Button>
            <Button type="button" variant="primary" onClick={() => void save()} loading={saving}>
              Allow and save
            </Button>
          </>
        }
      >
        <p>{confirmNote(mode, actionDiff.added, alwaysAsk)}</p>
      </Dialog>
    </div>
  )
}
