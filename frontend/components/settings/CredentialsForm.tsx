'use client'

import { useEffect, useId, useRef, useState, type FormEvent } from 'react'
import { AuthMessage } from '@/components/auth/AuthMessage'
import { useShell } from '@/components/shell/ShellProvider'
import { Button, SelectField, TextField } from '@/components/ui'
import { ApiError, settings as settingsApi } from '@/lib/api'
import type { CredentialsSettings, CredentialsUpdate, SecretStatus } from '@/lib/types'
import { ReadOnlyNotice } from './ReadOnlyNotice'
import { SecretField } from './SecretField'
import { CREDENTIALS_OFF_MESSAGE, settingsErrorMessage } from './settings-errors'

type SectionName = 'llm' | 'slack' | 'langfuse'

const SECRET_RULE = 'Enter a value of 8 to 512 characters with no spaces.'

// A saved key belongs to the provider (or host) it was entered for, so the server
// removes it when only that changes. Without a key for the new provider the AI
// service ignores the stored language model setting (provider and model), so say so.
const PROVIDER_HINT =
  'Changing the provider removes the saved API key, because it belongs to the old provider. Enter a key for the new one. Until you save one, the AI service keeps using the provider it was installed with.'

const HOST_HINT =
  'Use an https:// URL. Changing the host removes the saved secret key, because it belongs to the old host. Enter a key for the new one.'

const PROVIDERS = [
  { value: 'anthropic', label: 'Anthropic' },
  { value: 'openai', label: 'OpenAI' },
  { value: 'openrouter', label: 'OpenRouter' },
  { value: 'google', label: 'Google' },
]

// The checks mirror the server's so a typo is caught before the round trip; the
// server stays the judge. None of the messages repeat what was typed.
function checkSecret(value: string): string | undefined {
  return value.length < 8 || value.length > 512 || /\s/.test(value) ? SECRET_RULE : undefined
}

function checkBotToken(value: string): string | undefined {
  return checkSecret(value) ?? (value.startsWith('xoxb-') ? undefined : 'Slack bot tokens start with xoxb-.')
}

function checkHost(value: string): string | undefined {
  if (value === '') return undefined
  try {
    return new URL(value).protocol === 'https:' ? undefined : HOST_RULE
  } catch {
    return HOST_RULE
  }
}
const HOST_RULE = 'Enter a URL that starts with https://.'

function checkModel(value: string): string | undefined {
  return value.length > 100 ? 'Use 100 characters or fewer.' : undefined
}

type FieldDef =
  | { kind: 'text' | 'select'; key: string; label: string; hint?: string; check?: (value: string) => string | undefined }
  | { kind: 'secret'; key: string; label: string; hint?: string; check: (value: string) => string | undefined }

type SectionDef = { name: SectionName; title: string; saveLabel: string; fields: FieldDef[] }

const SECTIONS: SectionDef[] = [
  {
    name: 'llm',
    title: 'Language model',
    saveLabel: 'Save language model',
    fields: [
      { kind: 'select', key: 'provider', label: 'Provider', hint: PROVIDER_HINT },
      { kind: 'text', key: 'model', label: 'Model', check: checkModel },
      { kind: 'secret', key: 'key', label: 'API key', check: checkSecret },
    ],
  },
  {
    name: 'slack',
    title: 'Slack',
    saveLabel: 'Save Slack',
    fields: [
      { kind: 'text', key: 'channel', label: 'Channel' },
      { kind: 'secret', key: 'bot_token', label: 'Bot token', hint: 'Starts with xoxb-.', check: checkBotToken },
      { kind: 'secret', key: 'signing_secret', label: 'Signing secret', check: checkSecret },
    ],
  },
  {
    name: 'langfuse',
    title: 'Langfuse',
    saveLabel: 'Save Langfuse',
    fields: [
      { kind: 'text', key: 'host', label: 'Host', hint: HOST_HINT, check: checkHost },
      { kind: 'text', key: 'public_key', label: 'Public key' },
      { kind: 'secret', key: 'secret_key', label: 'Secret key', check: checkSecret },
    ],
  },
]

type Values = Record<string, unknown>
type Replace = { open: boolean; value: string }

// The server names a bad field invalid_<section>_<field> (backend/internal/api
// writeSettingsError turns the dots of "llm.key" into underscores). A code for
// another section's field matches nothing here and falls through to the section
// alert. The bare invalid_<field> forms are accepted too.
function fieldForCode(def: SectionDef, code: string): string | undefined {
  if (!code.startsWith('invalid_')) return undefined
  const name = code.slice('invalid_'.length)
  const own = `${def.name}_`
  const bare = name.startsWith(own) ? name.slice(own.length) : name
  return def.fields.find((f) => f.key === bare || (def.name === 'llm' && f.key === 'key' && bare === 'api_key'))?.key
}

type SectionProps = {
  def: SectionDef
  current: Values
  disabled: boolean
  onSaved: (next: CredentialsSettings) => void
  onStorageOff: () => void
}

function Section({ def, current, disabled, onSaved, onStorageOff }: SectionProps) {
  const id = useId()
  // Text edits are kept as drafts over the saved values; a missing key means
  // "follow what is saved", so an edit in one section survives a save in another.
  const [drafts, setDrafts] = useState<Record<string, string>>({})
  const [replacing, setReplacing] = useState<Record<string, Replace>>({})
  const [errors, setErrors] = useState<Record<string, string>>({})
  const [formError, setFormError] = useState<string | null>(null)
  const [saving, setSaving] = useState(false)
  const [done, setDone] = useState(false)
  const statusRef = useRef<HTMLParagraphElement>(null)
  const focusSaved = useRef(false)

  // A successful save disables Save (nothing is changed any more), which would
  // drop keyboard focus onto the page. The Saved line is the stable place to
  // land. A removal does not use it: the secret's own status line takes focus.
  useEffect(() => {
    if (done && focusSaved.current) statusRef.current?.focus()
    focusSaved.current = false
  }, [done])

  const textValue = (key: string) => drafts[key] ?? String(current[key] ?? '')
  const changedText = def.fields.filter((f) => f.kind !== 'secret' && drafts[f.key] !== undefined && drafts[f.key] !== String(current[f.key] ?? ''))
  const replaced = def.fields.filter((f) => f.kind === 'secret' && replacing[f.key]?.open && replacing[f.key].value !== '')
  const dirty = changedText.length + replaced.length > 0

  function touch() {
    setDone(false)
    setFormError(null)
  }

  function clearError(key: string) {
    setErrors((e) => {
      const rest = { ...e }
      delete rest[key]
      return rest
    })
  }

  async function send(update: CredentialsUpdate, afterwards: () => void, moveFocus = false): Promise<boolean> {
    setSaving(true)
    setFormError(null)
    try {
      const result = await settingsApi.putCredentials(update)
      afterwards()
      onSaved(result)
      focusSaved.current = moveFocus
      setDone(true)
      return true
    } catch (failure) {
      if (failure instanceof ApiError && failure.code === 'credentials_disabled') {
        onStorageOff()
        setFormError(CREDENTIALS_OFF_MESSAGE)
      } else {
        const field = failure instanceof ApiError ? fieldForCode(def, failure.code) : undefined
        if (field) setErrors({ [field]: (failure as ApiError).message })
        else setFormError(settingsErrorMessage(failure))
      }
      return false
    } finally {
      setSaving(false)
    }
  }

  function submit(event: FormEvent) {
    event.preventDefault()
    if (!dirty || saving || disabled) return
    const found: Record<string, string> = {}
    const body: Record<string, string> = {}
    for (const field of [...changedText, ...replaced]) {
      const value = field.kind === 'secret' ? replacing[field.key].value : drafts[field.key]
      const problem = field.check?.(value)
      if (problem) found[field.key] = problem
      else body[field.key] = value
    }
    setErrors(found)
    if (Object.keys(found).length > 0) return
    void send({ [def.name]: body } as CredentialsUpdate, () => {
      setDrafts({})
      setReplacing({})
    }, true)
  }

  function remove(key: string): Promise<boolean> {
    return send({ [def.name]: { [key]: null } } as CredentialsUpdate, () =>
      setReplacing((r) => ({ ...r, [key]: { open: false, value: '' } })),
    )
  }

  return (
    <section aria-labelledby={`${id}-title`} className="border-t border-line-strong py-8 first:border-t-0 first:pt-0">
      <h2 id={`${id}-title`} className="font-display text-2xl font-semibold tracking-[-0.01em]">
        {def.title}
      </h2>
      <form onSubmit={submit} noValidate className="mt-5 flex max-w-xl flex-col gap-5">
        {def.fields.map((field) => {
          if (field.kind === 'secret') {
            const state = replacing[field.key] ?? { open: false, value: '' }
            return (
              <SecretField
                key={field.key}
                label={field.label}
                hint={field.hint}
                status={current[field.key] as SecretStatus}
                open={state.open}
                value={state.value}
                error={errors[field.key]}
                disabled={disabled || saving}
                onOpen={() => {
                  setReplacing((r) => ({ ...r, [field.key]: { open: true, value: '' } }))
                  touch()
                }}
                onCancel={() => {
                  setReplacing((r) => ({ ...r, [field.key]: { open: false, value: '' } }))
                  clearError(field.key)
                }}
                onChange={(value) => {
                  setReplacing((r) => ({ ...r, [field.key]: { open: true, value } }))
                  clearError(field.key)
                  touch()
                }}
                onRemove={() => remove(field.key)}
              />
            )
          }
          const common = {
            label: field.label,
            hint: field.hint,
            error: errors[field.key],
            value: textValue(field.key),
            disabled: disabled || saving,
          }
          const onValue = (value: string) => {
            setDrafts((d) => ({ ...d, [field.key]: value }))
            clearError(field.key)
            touch()
          }
          return field.kind === 'select' ? (
            <SelectField key={field.key} {...common} onChange={(event) => onValue(event.target.value)}>
              {!PROVIDERS.some((p) => p.value === common.value) && <option value={common.value}>Choose a provider</option>}
              {PROVIDERS.map((p) => (
                <option key={p.value} value={p.value}>
                  {p.label}
                </option>
              ))}
            </SelectField>
          ) : (
            <TextField
              key={field.key}
              {...common}
              onChange={(event) => onValue(event.target.value)}
              autoComplete="off"
              spellCheck={false}
            />
          )
        })}

        {formError && <AuthMessage tone="error">{formError}</AuthMessage>}

        <div className="flex items-center gap-4">
          <Button type="submit" variant="primary" aria-label={def.saveLabel} disabled={disabled || !dirty} loading={saving}>
            Save
          </Button>
          <p ref={statusRef} role="status" tabIndex={-1} className="text-sm text-good focus:outline-none">
            {done ? 'Saved' : ''}
          </p>
        </div>
      </form>
    </section>
  )
}

export function CredentialsForm({ initial }: { initial: CredentialsSettings | null }) {
  const { isAdmin } = useShell()
  const [settings, setSettings] = useState(initial)
  const [storageOff, setStorageOff] = useState(false)

  // The server answers 403 to a viewer, so the page passes null and asks for nothing.
  if (!isAdmin || !settings) {
    return <ReadOnlyNotice>Only admins can view API keys and integrations.</ReadOnlyNotice>
  }

  const disabled = !settings.storage_enabled || storageOff
  return (
    <div className="flex flex-col">
      {disabled && <ReadOnlyNotice className="mb-8 max-w-2xl">{CREDENTIALS_OFF_MESSAGE}</ReadOnlyNotice>}
      {SECTIONS.map((def) => (
        <Section
          key={def.name}
          def={def}
          current={settings[def.name] as unknown as Values}
          disabled={disabled}
          onSaved={setSettings}
          onStorageOff={() => setStorageOff(true)}
        />
      ))}
    </div>
  )
}
