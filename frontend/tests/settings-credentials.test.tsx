import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import '@testing-library/jest-dom'
import { CredentialsForm } from '@/components/settings/CredentialsForm'
import { SecretField } from '@/components/settings/SecretField'
import { ApiError, settings as settingsApi } from '@/lib/api'
import type { CredentialsSettings } from '@/lib/types'
import { admin, Shell, viewer } from './shell-fixtures'

jest.mock('next/navigation', () => ({
  usePathname: () => '/settings/credentials',
  useRouter: () => ({ replace: jest.fn(), refresh: jest.fn(), push: jest.fn() }),
  useSearchParams: () => new URLSearchParams(),
}))
jest.mock('@/lib/api', () => {
  const actual = jest.requireActual('@/lib/api')
  return { ...actual, settings: { putCredentials: jest.fn() } }
})
const api = jest.mocked(settingsApi)

// A dummy that cannot be mistaken for real material, and unique enough to grep for.
const CANARY = 'CANARY-not-a-real-key-0123456789'
const CANARY_TOKEN = 'xoxb-CANARY-not-a-real-token-01'

const none = { set: false, last4: '', source: 'none' as const }

function creds(overrides: Partial<CredentialsSettings> = {}): CredentialsSettings {
  return {
    storage_enabled: true,
    llm: { provider: 'anthropic', model: 'claude-sonnet-4-5', key: { set: true, last4: 'a1b2', source: 'stored' } },
    slack: {
      channel: '#sage-alerts',
      bot_token: { set: true, last4: '', source: 'stored' },
      signing_secret: { set: true, last4: '', source: 'env' },
    },
    langfuse: { host: 'https://cloud.langfuse.com', public_key: 'pk-lf-demo', secret_key: none },
    ...overrides,
  }
}

function setup(initial: CredentialsSettings | null = creds(), role = admin) {
  const user = userEvent.setup()
  render(
    <Shell me={role}>
      <CredentialsForm initial={initial} />
    </Shell>,
  )
  return user
}

function section(name: string) {
  return within(screen.getByRole('region', { name }))
}

function secret(sectionName: string, label: string) {
  return within(section(sectionName).getByRole('group', { name: label }))
}

beforeEach(() => jest.resetAllMocks())

describe('layout', () => {
  test('three ruled sections, each with its own Save', () => {
    setup()
    expect(screen.getAllByRole('region').map((r) => within(r).getByRole('heading', { level: 2 }).textContent)).toEqual([
      'Language model',
      'Slack',
      'Langfuse',
    ])
    for (const name of ['Language model', 'Slack', 'Langfuse']) {
      expect(section(name).getByRole('button', { name: new RegExp(`^Save ${name}$`, 'i') })).toBeDisabled()
    }
  })

  test('provider offers the four providers', () => {
    setup()
    const select = section('Language model').getByRole('combobox', { name: 'Provider' })
    expect(select).toHaveValue('anthropic')
    expect(within(select).getAllByRole('option').map((o) => [o.textContent, (o as HTMLOptionElement).value])).toEqual([
      ['Anthropic', 'anthropic'],
      ['OpenAI', 'openai'],
      ['OpenRouter', 'openrouter'],
      ['Google', 'google'],
    ])
  })

  test('the provider field says changing it removes the saved key', () => {
    setup()
    const select = section('Language model').getByRole('combobox', { name: 'Provider' })
    const sentence =
      'Changing the provider removes the saved API key, because it belongs to the old provider. Enter a key for the new one. Until you save one, the AI service keeps using the provider it was installed with.'
    expect(section('Language model').getByText(sentence)).toBeInTheDocument()
    // Read out with the field, not left as loose text beside it.
    expect(select).toHaveAccessibleDescription(sentence)
  })

  test('the host field says changing it removes the saved secret key', () => {
    setup()
    const host = section('Langfuse').getByRole('textbox', { name: 'Host' })
    const sentence =
      'Use an https:// URL. Changing the host removes the saved secret key, because it belongs to the old host. Enter a key for the new one.'
    expect(section('Langfuse').getByText(sentence)).toBeInTheDocument()
    expect(host).toHaveAccessibleDescription(sentence)
  })

  test('shows the plain fields with their stored values', async () => {
    const user = setup()
    expect(section('Language model').getByRole('textbox', { name: 'Model' })).toHaveValue('claude-sonnet-4-5')
    expect(section('Slack').getByRole('textbox', { name: 'Channel' })).toHaveValue('#sage-alerts')
    expect(section('Langfuse').getByRole('textbox', { name: 'Host' })).toHaveValue('https://cloud.langfuse.com')
    expect(section('Langfuse').getByRole('textbox', { name: 'Public key' })).toHaveValue('pk-lf-demo')
    await user.click(secret('Slack', 'Bot token').getByRole('button', { name: 'Replace Bot token' }))
    expect(section('Slack').getByText(/starts with xoxb-/i)).toBeInTheDocument()
  })

  test('a viewer gets only a notice, no form', () => {
    setup(null, viewer)
    expect(screen.getByRole('note')).toHaveTextContent('Only admins can view API keys and integrations.')
    expect(screen.queryByRole('region')).not.toBeInTheDocument()
    expect(screen.queryByRole('textbox')).not.toBeInTheDocument()
  })
})

describe('secret status', () => {
  test('shows the last four characters only when there are some', () => {
    setup()
    expect(secret('Language model', 'API key').getByText('Set, ends in …a1b2')).toBeInTheDocument()
  })

  test('says the value is hidden when set without last four', () => {
    setup()
    expect(secret('Slack', 'Bot token').getByText('Set, value hidden')).toBeInTheDocument()
  })

  test('says so when the value comes from the server environment', () => {
    setup()
    expect(secret('Slack', 'Signing secret').getByText('Set from the server environment')).toBeInTheDocument()
  })

  test('says Not set', () => {
    setup()
    expect(secret('Langfuse', 'Secret key').getByText('Not set')).toBeInTheDocument()
  })

  test('Remove is offered only for a stored value', () => {
    setup()
    expect(secret('Language model', 'API key').getByRole('button', { name: 'Remove API key' })).toBeInTheDocument()
    expect(secret('Slack', 'Signing secret').queryByRole('button', { name: /Remove/ })).not.toBeInTheDocument()
    expect(secret('Langfuse', 'Secret key').queryByRole('button', { name: /Remove/ })).not.toBeInTheDocument()
  })

  test('an environment value can still be replaced', () => {
    setup()
    expect(secret('Slack', 'Signing secret').getByRole('button', { name: 'Replace Signing secret' })).toBeInTheDocument()
  })
})

describe('replacing a secret', () => {
  test('Replace reveals a password input that opts out of autofill, Cancel closes and clears it', async () => {
    const user = setup()
    const key = secret('Language model', 'API key')
    expect(key.queryByLabelText(/New value/)).not.toBeInTheDocument()
    await user.click(key.getByRole('button', { name: 'Replace API key' }))
    const input = key.getByLabelText('New value for API key')
    expect(input).toHaveAttribute('type', 'password')
    expect(input).toHaveAttribute('autocomplete', 'off')
    await user.type(input, CANARY)
    await user.click(key.getByRole('button', { name: 'Cancel' }))
    expect(key.queryByLabelText(/New value/)).not.toBeInTheDocument()
    expect(section('Language model').getByRole('button', { name: 'Save language model' })).toBeDisabled()
    await user.click(key.getByRole('button', { name: 'Replace API key' }))
    expect(key.getByLabelText('New value for API key')).toHaveValue('')
  })

  test('the secret is sent, and is nowhere in the page afterwards', async () => {
    api.putCredentials.mockResolvedValue(
      creds({ llm: { provider: 'anthropic', model: 'claude-sonnet-4-5', key: { set: true, last4: '6789', source: 'stored' } } }),
    )
    const user = setup()
    const key = secret('Language model', 'API key')
    await user.click(key.getByRole('button', { name: 'Replace API key' }))
    await user.type(key.getByLabelText('New value for API key'), CANARY)
    await user.click(section('Language model').getByRole('button', { name: 'Save language model' }))

    expect(api.putCredentials).toHaveBeenCalledTimes(1)
    expect(JSON.stringify(api.putCredentials.mock.calls[0][0])).toContain(CANARY)
    expect(api.putCredentials.mock.calls[0][0]).toEqual({ llm: { key: CANARY } })

    await screen.findByText('Saved')
    expect(document.body.innerHTML).not.toContain(CANARY)
    for (const input of Array.from(document.querySelectorAll('input'))) expect(input.value).not.toContain(CANARY)
    expect(key.queryByLabelText(/New value/)).not.toBeInTheDocument()
    // The status now comes from the response.
    expect(key.getByText('Set, ends in …6789')).toBeInTheDocument()
  })

  test('the secret is not in the page while it is being sent either, apart from the box being typed in', async () => {
    let finish: (value: CredentialsSettings) => void = () => {}
    api.putCredentials.mockReturnValue(new Promise((resolve) => (finish = resolve)))
    const user = setup()
    const key = secret('Language model', 'API key')
    await user.click(key.getByRole('button', { name: 'Replace API key' }))
    await user.type(key.getByLabelText('New value for API key'), CANARY)
    expect(document.body.textContent).not.toContain(CANARY)
    finish(creds())
  })

  test('an open but empty replace box sends nothing', async () => {
    const user = setup()
    await user.click(secret('Language model', 'API key').getByRole('button', { name: 'Replace API key' }))
    const save = section('Language model').getByRole('button', { name: 'Save language model' })
    expect(save).toBeDisabled()
  })

  test('SecretField on its own never renders what was typed outside the input', async () => {
    const onChange = jest.fn()
    render(
      <SecretField
        label="API key"
        status={{ set: false, last4: '', source: 'none' }}
        open
        value={CANARY}
        onOpen={() => {}}
        onCancel={() => {}}
        onChange={onChange}
        onRemove={() => {}}
      />,
    )
    expect(document.body.textContent).not.toContain(CANARY)
  })
})

describe('removing a secret', () => {
  test('asks first and sends null for just that key', async () => {
    api.putCredentials.mockResolvedValue(
      creds({ llm: { provider: 'anthropic', model: 'claude-sonnet-4-5', key: none } }),
    )
    const user = setup()
    await user.click(secret('Language model', 'API key').getByRole('button', { name: 'Remove API key' }))
    const dialog = await screen.findByRole('dialog', { name: 'Remove API key?' })
    expect(api.putCredentials).not.toHaveBeenCalled()
    await user.click(within(dialog).getByRole('button', { name: 'Remove' }))
    expect(api.putCredentials).toHaveBeenCalledWith({ llm: { key: null } })
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument())
    expect(secret('Language model', 'API key').getByText('Not set')).toBeInTheDocument()
  })

  test('cancelling sends nothing', async () => {
    const user = setup()
    await user.click(secret('Language model', 'API key').getByRole('button', { name: 'Remove API key' }))
    await user.click(await screen.findByRole('button', { name: 'Cancel' }))
    expect(api.putCredentials).not.toHaveBeenCalled()
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
  })
})

describe('partial payloads', () => {
  test('a changed model alone sends only the model, in its own section', async () => {
    api.putCredentials.mockResolvedValue(creds())
    const user = setup()
    const model = section('Language model').getByRole('textbox', { name: 'Model' })
    await user.clear(model)
    await user.type(model, 'gpt-5')
    expect(section('Slack').getByRole('button', { name: 'Save Slack' })).toBeDisabled()
    await user.click(section('Language model').getByRole('button', { name: 'Save language model' }))
    expect(api.putCredentials).toHaveBeenCalledWith({ llm: { model: 'gpt-5' } })
  })

  test('provider, model and key together', async () => {
    api.putCredentials.mockResolvedValue(creds())
    const user = setup()
    const llm = section('Language model')
    await user.selectOptions(llm.getByRole('combobox', { name: 'Provider' }), 'openai')
    const model = llm.getByRole('textbox', { name: 'Model' })
    await user.clear(model)
    await user.type(model, 'gpt-5')
    await user.click(llm.getByRole('button', { name: 'Replace API key' }))
    await user.type(llm.getByLabelText('New value for API key'), CANARY)
    await user.click(llm.getByRole('button', { name: 'Save language model' }))
    expect(api.putCredentials).toHaveBeenCalledWith({ llm: { provider: 'openai', model: 'gpt-5', key: CANARY } })
  })

  test('slack sends only the changed channel', async () => {
    api.putCredentials.mockResolvedValue(creds())
    const user = setup()
    const channel = section('Slack').getByRole('textbox', { name: 'Channel' })
    await user.clear(channel)
    await user.type(channel, '#ops')
    await user.click(section('Slack').getByRole('button', { name: 'Save Slack' }))
    expect(api.putCredentials).toHaveBeenCalledWith({ slack: { channel: '#ops' } })
  })

  test('editing a value back to what is stored is no change', async () => {
    const user = setup()
    const channel = section('Slack').getByRole('textbox', { name: 'Channel' })
    await user.type(channel, 'x')
    await user.type(channel, '{Backspace}')
    expect(section('Slack').getByRole('button', { name: 'Save Slack' })).toBeDisabled()
  })

  test('an edit in another section survives a save elsewhere', async () => {
    api.putCredentials.mockResolvedValue(creds())
    const user = setup()
    const channel = section('Slack').getByRole('textbox', { name: 'Channel' })
    await user.clear(channel)
    await user.type(channel, '#ops')
    const model = section('Language model').getByRole('textbox', { name: 'Model' })
    await user.clear(model)
    await user.type(model, 'gpt-5')
    await user.click(section('Language model').getByRole('button', { name: 'Save language model' }))
    await screen.findByText('Saved')
    expect(channel).toHaveValue('#ops')
    expect(section('Slack').getByRole('button', { name: 'Save Slack' })).toBeEnabled()
  })
})

describe('validation', () => {
  async function tryKey(user: ReturnType<typeof userEvent.setup>, sectionName: string, label: string, text: string) {
    const group = secret(sectionName, label)
    await user.click(group.getByRole('button', { name: `Replace ${label}` }))
    await user.type(group.getByLabelText(`New value for ${label}`), text)
    await user.click(section(sectionName).getByRole('button', { name: new RegExp(`^Save ${sectionName}$`, 'i') }))
  }

  test.each([
    ['too short', 'short'],
    ['has a space', 'abcdefgh ijklmnop'],
    ['too long', 'a'.repeat(513)],
  ])('a key that is %s is refused', async (_name, text) => {
    const user = setup()
    await tryKey(user, 'Language model', 'API key', text)
    expect(api.putCredentials).not.toHaveBeenCalled()
    expect(secret('Language model', 'API key').getByRole('alert')).toHaveTextContent(
      'Enter a value of 8 to 512 characters with no spaces.',
    )
  })

  test('the Slack bot token must start with xoxb-', async () => {
    const user = setup()
    await tryKey(user, 'Slack', 'Bot token', 'abcdefghijklmnop')
    expect(api.putCredentials).not.toHaveBeenCalled()
    expect(secret('Slack', 'Bot token').getByRole('alert')).toHaveTextContent('Slack bot tokens start with xoxb-.')
  })

  test('a valid bot token is sent', async () => {
    api.putCredentials.mockResolvedValue(creds())
    const user = setup()
    await tryKey(user, 'Slack', 'Bot token', CANARY_TOKEN)
    expect(api.putCredentials).toHaveBeenCalledWith({ slack: { bot_token: CANARY_TOKEN } })
  })

  test('the Langfuse host must be an https URL', async () => {
    const user = setup()
    const host = section('Langfuse').getByRole('textbox', { name: 'Host' })
    await user.clear(host)
    await user.type(host, 'http://langfuse.local')
    await user.click(section('Langfuse').getByRole('button', { name: 'Save Langfuse' }))
    expect(api.putCredentials).not.toHaveBeenCalled()
    expect(section('Langfuse').getByRole('alert')).toHaveTextContent('Enter a URL that starts with https://.')
  })

  test('the model is limited to 100 characters', async () => {
    const user = setup()
    const model = section('Language model').getByRole('textbox', { name: 'Model' })
    await user.clear(model)
    await user.click(model)
    await user.paste('m'.repeat(101))
    await user.click(section('Language model').getByRole('button', { name: 'Save language model' }))
    expect(api.putCredentials).not.toHaveBeenCalled()
    expect(section('Language model').getByRole('alert')).toHaveTextContent('Use 100 characters or fewer.')
  })

  test('a validation message never repeats the secret', async () => {
    const user = setup()
    await tryKey(user, 'Slack', 'Bot token', CANARY.slice(0, 7))
    expect(document.body.textContent).not.toContain(CANARY.slice(0, 7))
  })
})

describe('server errors', () => {
  // The Go service names a bad field invalid_<section>_<field> (dots as underscores).
  const cases: [string, string, string, 'text' | 'select' | 'secret', string, string][] = [
    ['Language model', 'invalid_llm_provider', 'Provider', 'select', 'openai', 'Invalid llm.provider: must be one of anthropic, openai.'],
    ['Language model', 'invalid_llm_model', 'Model', 'text', 'gpt-5', 'Invalid llm.model: must be at most 100 characters.'],
    ['Language model', 'invalid_llm_key', 'API key', 'secret', 'abcdefghijklmnop', 'Invalid llm.key: must be 8 to 512 characters.'],
    ['Slack', 'invalid_slack_channel', 'Channel', 'text', '#ops', 'Invalid slack.channel: must be a channel name.'],
    ['Slack', 'invalid_slack_bot_token', 'Bot token', 'secret', CANARY_TOKEN, 'Invalid slack.bot_token: must start with xoxb-.'],
    ['Slack', 'invalid_slack_signing_secret', 'Signing secret', 'secret', 'abcdefghijklmnop', 'Invalid slack.signing_secret: must be 8 to 512 characters.'],
    ['Langfuse', 'invalid_langfuse_host', 'Host', 'text', 'https://x.example', 'Invalid langfuse.host: must be https.'],
    ['Langfuse', 'invalid_langfuse_public_key', 'Public key', 'text', 'pk-lf-new', 'Invalid langfuse.public_key: too long.'],
    ['Langfuse', 'invalid_langfuse_secret_key', 'Secret key', 'secret', 'abcdefghijklmnop', 'Invalid langfuse.secret_key: must be 8 to 512 characters.'],
  ]

  test.each(cases)('%s: %s lands on the %s field', async (sectionName, code, label, kind, input, message) => {
    api.putCredentials.mockRejectedValue(new ApiError(400, code, message))
    const user = setup()
    const part = section(sectionName)
    if (kind === 'secret') {
      const group = secret(sectionName, label)
      await user.click(group.getByRole('button', { name: new RegExp(`^(Replace|Add) ${label}$`) }))
      await user.type(group.getByLabelText(`New value for ${label}`), input)
    } else if (kind === 'select') {
      await user.selectOptions(part.getByRole('combobox', { name: label }), input)
    } else {
      const box = part.getByRole('textbox', { name: label })
      await user.clear(box)
      await user.type(box, input)
    }
    await user.click(part.getByRole('button', { name: new RegExp(`^Save ${sectionName}$`, 'i') }))
    const alert = await part.findByRole('alert')
    expect(alert).toHaveTextContent(message)
    // The error sits with its own field, not at the foot of the form.
    const control =
      kind === 'secret'
        ? secret(sectionName, label).getByLabelText(`New value for ${label}`)
        : part.getByRole(kind === 'select' ? 'combobox' : 'textbox', { name: label })
    expect(control).toBeInvalid()
    expect(part.getAllByRole('alert')).toHaveLength(1)
  })

  test('a secret edit stays open after a server error so it can be corrected', async () => {
    api.putCredentials.mockRejectedValue(new ApiError(400, 'invalid_slack_bot_token', 'Invalid slack.bot_token: x.'))
    const user = setup()
    const group = secret('Slack', 'Bot token')
    await user.click(group.getByRole('button', { name: 'Replace Bot token' }))
    await user.type(group.getByLabelText('New value for Bot token'), CANARY_TOKEN)
    await user.click(section('Slack').getByRole('button', { name: 'Save Slack' }))
    await group.findByRole('alert')
    expect(group.getByLabelText('New value for Bot token')).toBeInTheDocument()
  })

  test('a code without the section prefix still finds its field', async () => {
    api.putCredentials.mockRejectedValue(new ApiError(400, 'invalid_host', 'host must be https'))
    const user = setup()
    const host = section('Langfuse').getByRole('textbox', { name: 'Host' })
    await user.clear(host)
    await user.type(host, 'https://x.example')
    await user.click(section('Langfuse').getByRole('button', { name: 'Save Langfuse' }))
    await waitFor(() => expect(host).toBeInvalid())
  })

  test('a code for a field of another section is not pinned on a field here', async () => {
    api.putCredentials.mockRejectedValue(new ApiError(400, 'invalid_slack_channel', 'Invalid slack.channel: x.'))
    const user = setup()
    const model = section('Language model').getByRole('textbox', { name: 'Model' })
    await user.type(model, 'x')
    await user.click(section('Language model').getByRole('button', { name: 'Save language model' }))
    await section('Language model').findByRole('alert')
    expect(model).not.toBeInvalid()
  })

  test('an unmapped failure shows in the section', async () => {
    api.putCredentials.mockRejectedValue(new ApiError(500, 'internal', 'boom'))
    const user = setup()
    const channel = section('Slack').getByRole('textbox', { name: 'Channel' })
    await user.type(channel, 'x')
    await user.click(section('Slack').getByRole('button', { name: 'Save Slack' }))
    expect(await section('Slack').findByRole('alert')).toHaveTextContent("The server couldn't save this. Try again.")
  })

  test('a gateway error still says the backend could not be reached', async () => {
    api.putCredentials.mockRejectedValue(new ApiError(502, 'unknown', 'Bad Gateway'))
    const user = setup()
    await user.type(section('Slack').getByRole('textbox', { name: 'Channel' }), 'x')
    await user.click(section('Slack').getByRole('button', { name: 'Save Slack' }))
    expect(await section('Slack').findByRole('alert')).toHaveTextContent('SAGE could not reach its backend')
  })
})

describe('storage disabled', () => {
  const OFF =
    'Credential storage is off. Set SETTINGS_ENCRYPTION_KEY on the backend to keep keys here. Keys already provided through the server environment keep working.'

  test('shows the banner and disables every input', () => {
    setup(creds({ storage_enabled: false }))
    expect(screen.getByRole('note')).toHaveTextContent(OFF)
    for (const box of screen.getAllByRole('textbox')) expect(box).toBeDisabled()
    for (const select of screen.getAllByRole('combobox')) expect(select).toBeDisabled()
    for (const button of screen.getAllByRole('button')) expect(button).toBeDisabled()
  })

  test('is not shown when storage is on', () => {
    setup()
    expect(screen.queryByRole('note')).not.toBeInTheDocument()
  })

  test('a 503 credentials_disabled on save turns it on', async () => {
    api.putCredentials.mockRejectedValue(new ApiError(503, 'credentials_disabled', 'credential storage is disabled'))
    const user = setup()
    const channel = section('Slack').getByRole('textbox', { name: 'Channel' })
    await user.type(channel, 'x')
    await user.click(section('Slack').getByRole('button', { name: 'Save Slack' }))
    expect(await section('Slack').findByRole('alert')).toHaveTextContent(OFF)
    expect(screen.getByRole('note')).toHaveTextContent(OFF)
    expect(channel).toBeDisabled()
  })
})

describe('focus', () => {
  test('opening Replace moves focus into the new input, Cancel puts it back on the button', async () => {
    const user = setup()
    const key = secret('Language model', 'API key')
    await user.click(key.getByRole('button', { name: 'Replace API key' }))
    expect(key.getByLabelText('New value for API key')).toHaveFocus()
    await user.click(key.getByRole('button', { name: 'Cancel' }))
    expect(key.getByRole('button', { name: 'Replace API key' })).toHaveFocus()
  })

  test('Add on an unset secret does the same', async () => {
    const user = setup()
    const key = secret('Langfuse', 'Secret key')
    await user.click(key.getByRole('button', { name: 'Add Secret key' }))
    expect(key.getByLabelText('New value for Secret key')).toHaveFocus()
  })

  test('after Remove the focus lands on the secret status line, not on the page', async () => {
    api.putCredentials.mockResolvedValue(creds({ llm: { provider: 'anthropic', model: 'claude-sonnet-4-5', key: none } }))
    const user = setup()
    await user.click(secret('Language model', 'API key').getByRole('button', { name: 'Remove API key' }))
    await user.click(within(await screen.findByRole('dialog')).getByRole('button', { name: 'Remove' }))
    await waitFor(() => expect(secret('Language model', 'API key').getByText('Not set')).toHaveFocus())
  })

  test('a removal that fails leaves focus alone instead of moving it to the status line', async () => {
    api.putCredentials.mockRejectedValue(new ApiError(500, 'internal', 'boom'))
    const user = setup()
    await user.click(secret('Language model', 'API key').getByRole('button', { name: 'Remove API key' }))
    await user.click(within(await screen.findByRole('dialog')).getByRole('button', { name: 'Remove' }))
    await section('Language model').findByRole('alert')
    expect(secret('Language model', 'API key').getByText(/^Set/)).not.toHaveFocus()
  })

  test('SecretField focuses its status line only when onRemove reports success', async () => {
    const user = userEvent.setup()
    const status = { set: true, last4: '', source: 'stored' as const }
    const view = (onRemove: () => Promise<boolean>) => (
      <SecretField label="API key" status={status} open={false} value="" onOpen={() => {}} onCancel={() => {}} onChange={() => {}} onRemove={onRemove} />
    )
    const { rerender } = render(view(async () => false))
    await user.click(screen.getByRole('button', { name: 'Remove API key' }))
    await user.click(within(await screen.findByRole('dialog')).getByRole('button', { name: 'Remove' }))
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument())
    expect(screen.getByText(/^Set/)).not.toHaveFocus()

    rerender(view(async () => true))
    await user.click(screen.getByRole('button', { name: 'Remove API key' }))
    await user.click(within(await screen.findByRole('dialog')).getByRole('button', { name: 'Remove' }))
    await waitFor(() => expect(screen.getByText(/^Set/)).toHaveFocus())
  })

  test('after a save, which disables Save, focus moves to the Saved line', async () => {
    api.putCredentials.mockResolvedValue(creds())
    const user = setup()
    const channel = section('Slack').getByRole('textbox', { name: 'Channel' })
    await user.type(channel, 'x')
    await user.click(section('Slack').getByRole('button', { name: 'Save Slack' }))
    const status = await section('Slack').findByText('Saved')
    expect(status).toHaveFocus()
  })

  test('after saving a replaced secret, focus is on the Saved line even though the box closed', async () => {
    api.putCredentials.mockResolvedValue(creds())
    const user = setup()
    const key = secret('Language model', 'API key')
    await user.click(key.getByRole('button', { name: 'Replace API key' }))
    await user.type(key.getByLabelText('New value for API key'), CANARY)
    await user.click(section('Language model').getByRole('button', { name: 'Save language model' }))
    expect(await section('Language model').findByText('Saved')).toHaveFocus()
  })
})
