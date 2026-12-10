import {
  ACTION_DESCRIPTIONS,
  FLOOR_DESCRIPTIONS,
  READ_TOOL_DESCRIPTIONS,
  diffSelection,
  effectiveState,
  permissionSentence,
} from '@/lib/permissions'

describe('effectiveState', () => {
  test.each([
    ['auto', true, 'auto'],
    ['manual', true, 'approval'],
    ['auto', false, 'disabled'],
    ['manual', false, 'disabled'],
  ] as const)('mode %s, enabled %s is %s', (mode, enabled, expected) => {
    expect(effectiveState(mode, enabled)).toBe(expected)
  })
})

describe('diffSelection', () => {
  test('reports names added and removed against the baseline', () => {
    expect(diffSelection(['a', 'b'], ['b', 'c', 'd'])).toEqual({ added: ['c', 'd'], removed: ['a'] })
  })

  test('is empty when nothing changed, whatever the order', () => {
    expect(diffSelection(['a', 'b'], ['b', 'a'])).toEqual({ added: [], removed: [] })
  })

  test('handles empty sides', () => {
    expect(diffSelection([], ['a'])).toEqual({ added: ['a'], removed: [] })
    expect(diffSelection(['a'], [])).toEqual({ added: [], removed: ['a'] })
  })
})

describe('permissionSentence', () => {
  const all = ['restart_pod', 'scale_deployment', 'patch_resources', 'rollback_deployment']

  test('manual mode holds every fix', () => {
    expect(permissionSentence('manual', ['restart_pod'], all)).toBe('In manual mode SAGE holds every enabled fix for approval; disabled ones are skipped.')
    expect(permissionSentence('manual', [], all)).toBe('In manual mode SAGE holds every enabled fix for approval; disabled ones are skipped.')
  })

  test('auto mode lists what runs and what is held or skipped, in the order of the full list', () => {
    expect(permissionSentence('auto', ['rollback_deployment', 'restart_pod'], all)).toBe(
      'In auto mode SAGE will run: restart_pod, rollback_deployment. It will hold or skip: scale_deployment, patch_resources.',
    )
  })

  test('auto mode with everything enabled has nothing held', () => {
    expect(permissionSentence('auto', all, all)).toBe(
      'In auto mode SAGE will run: restart_pod, scale_deployment, patch_resources, rollback_deployment.',
    )
  })

  test('auto mode does not claim an always-asks action runs by itself', () => {
    const withLoosen = [...all, 'loosen_probes']
    expect(permissionSentence('auto', ['restart_pod', 'loosen_probes'], withLoosen, ['loosen_probes'])).toBe(
      'In auto mode SAGE will run: restart_pod. Always asks on Slack first: loosen_probes. It will hold or skip: scale_deployment, patch_resources, rollback_deployment.',
    )
    expect(permissionSentence('auto', ['loosen_probes'], withLoosen, ['loosen_probes'])).toBe(
      'In auto mode SAGE will run no fixes. Always asks on Slack first: loosen_probes. It will hold or skip: restart_pod, scale_deployment, patch_resources, rollback_deployment.',
    )
    // Switched off, it is just held or skipped like any other.
    expect(permissionSentence('auto', ['restart_pod'], withLoosen, ['loosen_probes'])).toBe(
      'In auto mode SAGE will run: restart_pod. It will hold or skip: scale_deployment, patch_resources, rollback_deployment, loosen_probes.',
    )
  })

  test('auto mode with nothing enabled says it runs no fixes', () => {
    expect(permissionSentence('auto', [], all)).toBe(
      'In auto mode SAGE will run no fixes. It will hold or skip: restart_pod, scale_deployment, patch_resources, rollback_deployment.',
    )
    expect(permissionSentence('auto', [], [])).toBe('In auto mode SAGE will run no fixes.')
  })
})

describe('descriptions', () => {
  test('cover every named tool', () => {
    expect(Object.keys(READ_TOOL_DESCRIPTIONS)).toEqual([
      'get_pod_logs',
      'get_pod_events',
      'describe_pod',
      'describe_deployment',
      'cluster_overview',
      'list_namespaces',
      'list_pods',
      'list_deployments',
      'list_nodes',
    ])
    expect(READ_TOOL_DESCRIPTIONS.cluster_overview).toBe('See the state of the whole cluster')
    expect(Object.keys(ACTION_DESCRIPTIONS)).toEqual([
      'restart_pod',
      'scale_deployment',
      'patch_resources',
      'rollback_deployment',
      'rollout_restart',
      'loosen_probes',
    ])
    expect(ACTION_DESCRIPTIONS.rollout_restart).toBe('Restart all pods of a deployment, one batch at a time')
    expect(ACTION_DESCRIPTIONS.loosen_probes).toBe("Relax a deployment's health-check timing (always asks first)")
    expect(Object.keys(FLOOR_DESCRIPTIONS)).toEqual(['delete_pvc', 'scale_to_zero', 'delete_node'])
  })
})
