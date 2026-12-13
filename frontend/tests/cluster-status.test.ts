import {
  buildHeartbeatCommand,
  clusterStatusInfo,
  DEFAULT_BACKEND_URL,
  ENVIRONMENT_OPTIONS,
  environmentLabel,
  modeLabel,
  noDataSentence,
  nodeCountText,
  validateBackendUrl,
  validateClusterName,
} from '@/lib/cluster-status'

describe('clusterStatusInfo', () => {
  test.each([
    ['connected', 'agent', 'Connected', 'good'],
    ['connected', 'in_cluster', 'Connected', 'good'],
    ['pending', 'agent', 'Waiting for agent', 'neutral'],
    ['pending', 'in_cluster', 'Starting', 'neutral'],
    ['degraded', 'agent', 'Degraded', 'warn'],
    ['degraded', 'in_cluster', 'Degraded', 'warn'],
    ['disconnected', 'agent', 'Disconnected', 'bad'],
    ['disconnected', 'in_cluster', 'Disconnected', 'bad'],
  ] as const)('%s / %s reads "%s" with a %s tone', (status, mode, label, tone) => {
    expect(clusterStatusInfo({ status, mode })).toEqual({ label, tone })
  })

  test('a status this build does not know still reads as words, never blank', () => {
    expect(clusterStatusInfo({ status: 'paused' as never, mode: 'agent' })).toEqual({
      label: 'Paused',
      tone: 'neutral',
    })
  })
})

describe('words for environment and mode', () => {
  test('environments are capitalised words, in the order the wizard lists them', () => {
    expect(environmentLabel('production')).toBe('Production')
    expect(environmentLabel('staging')).toBe('Staging')
    expect(environmentLabel('development')).toBe('Development')
    expect(ENVIRONMENT_OPTIONS).toEqual([
      { value: 'production', label: 'Production' },
      { value: 'staging', label: 'Staging' },
      { value: 'development', label: 'Development' },
    ])
  })

  test('an unknown environment falls back to the raw word', () => {
    expect(environmentLabel('lab' as never)).toBe('Lab')
  })

  test('modes', () => {
    expect(modeLabel('in_cluster')).toBe('In-cluster')
    expect(modeLabel('agent')).toBe('Agent')
  })
})

describe('validateClusterName', () => {
  test.each(['ab', 'a1', 'prod-eu', 'Prod EU 2', 'a.b_c-d', '9lives', 'x'.repeat(63)])('accepts %j', (name) => {
    expect(validateClusterName(name)).toBeNull()
  })

  test('asks for a name when empty', () => {
    expect(validateClusterName('')).toBe('Enter a name for the cluster.')
  })

  test.each(['a', 'x'.repeat(64)])('the length limits are 2 and 63 (%#)', (name) => {
    expect(validateClusterName(name)).toBe('Use 2 to 63 characters.')
  })

  test.each(['-ab', '.ab', '_ab', 'ab!', 'été', 'a/b', 'a;b', 'a"b', "a'b", 'a$b'])(
    'rejects %j with the allowed characters spelled out',
    (name) => {
      expect(validateClusterName(name)).toBe(
        'Start with a letter or digit, then use only letters, digits, spaces, dots, dashes or underscores.',
      )
    },
  )

  test('does not trim: a leading space is an error the server would report too', () => {
    expect(validateClusterName(' prod')).not.toBeNull()
  })

  test.each([' prod', 'prod ', ' prod ', '   ', 'prod\n', '\tprod'])('rejects leading or trailing whitespace in %j', (name) => {
    expect(validateClusterName(name)).toBe('Remove the spaces at the start and end of the name.')
  })
})

describe('validateBackendUrl', () => {
  test.each(['https://sage.example.com', 'HTTPS://sage.example.com/', 'https://10.0.0.5:8443'])('accepts %j with no warning', (value) => {
    expect(validateBackendUrl(value)).toEqual({})
  })

  test('an empty value is fine: the command falls back to the placeholder', () => {
    expect(validateBackendUrl('')).toEqual({})
    expect(validateBackendUrl('   ')).toEqual({})
  })

  test('http:// is allowed but warned about, because the token would cross the network in clear text', () => {
    expect(validateBackendUrl('http://sage.internal:8080')).toEqual({
      warning: 'This address is not https://, so the agent token would travel unencrypted. Use https:// unless this is a local test.',
    })
  })

  test.each(['-o/tmp/x', ' --config=evil', '-https://a.b'])('rejects %j: curl would read it as an option', (value) => {
    expect(validateBackendUrl(value)).toEqual({ error: 'The address cannot start with a dash.' })
  })

  test.each(['sage.example.com', 'ftp://sage.example.com', 'file:///etc/passwd', 'javascript:alert(1)', '//sage.example.com'])(
    'rejects %j: it must start with http:// or https://',
    (value) => {
      expect(validateBackendUrl(value)).toEqual({ error: 'Start the address with https:// (or http:// for a local test).' })
    },
  )
})

describe('nodeCountText', () => {
  const base = { status: 'connected', k8s_version: 'v1.30.0', node_count: 3 } as const
  test('shows the count when known', () => {
    expect(nodeCountText(base)).toBe('3')
    expect(nodeCountText({ ...base, node_count: 0 })).toBe('0')
  })
  test('null is a dash', () => {
    expect(nodeCountText({ ...base, node_count: null })).toBe('—')
  })
  test.each(['degraded', 'disconnected'] as const)('a %s cluster that never reported (0 nodes, no version) is a dash, not 0', (status) => {
    expect(nodeCountText({ status, k8s_version: '', node_count: 0 })).toBe('—')
  })
  test('0 nodes with a version is a real 0, and a connected cluster with 0 stays 0', () => {
    expect(nodeCountText({ status: 'degraded', k8s_version: 'v1.30.0', node_count: 0 })).toBe('0')
    expect(nodeCountText({ status: 'connected', k8s_version: '', node_count: 0 })).toBe('0')
  })
})

describe('noDataSentence', () => {
  test('a remote cluster needs the agent', () => {
    expect(noDataSentence({ mode: 'agent' }, 'incident')).toBe(
      'SAGE has no incident data for this cluster yet. Remote clusters need the cluster agent, which is not built yet.',
    )
  })
  test('the in-cluster cluster never blames a missing agent', () => {
    expect(noDataSentence({ mode: 'in_cluster' }, 'incident')).toBe('SAGE has no data for this cluster yet.')
  })
})

describe('buildHeartbeatCommand', () => {
  test('is the curl from the brief, with the base URL and token filled in', () => {
    expect(buildHeartbeatCommand('https://sage.example.com', 'tok_123')).toBe(
      [
        'curl -sS -X POST "https://sage.example.com/api/agent/v1/heartbeat" \\',
        '  -H "Authorization: Bearer tok_123" \\',
        '  -H "Content-Type: application/json" \\',
        `  -d '{"k8s_version":"v1.30.0","node_count":3}'`,
      ].join('\n'),
    )
  })

  test('drops trailing slashes and surrounding spaces from the base URL', () => {
    expect(buildHeartbeatCommand('  https://sage.example.com//  ', 't')).toContain('"https://sage.example.com/api/agent/v1/heartbeat"')
  })

  test('an empty base URL falls back to the placeholder, so the command is still valid', () => {
    expect(buildHeartbeatCommand('', 't')).toContain(`"${DEFAULT_BACKEND_URL}/api/agent/v1/heartbeat"`)
  })

  test('characters that mean something inside double quotes cannot break out of them', () => {
    const command = buildHeartbeatCommand('https://x.test/"; rm -rf ~ #$(id)`id`\\', 't')
    expect(command).toContain('"https://x.test/\\"; rm -rf ~ #\\$(id)\\`id\\`\\\\/api/agent/v1/heartbeat"')
  })

  test('the placeholder address is the one from the brief', () => {
    expect(DEFAULT_BACKEND_URL).toBe('https://sage.example.com')
  })
})
