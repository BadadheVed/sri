import fs from 'fs'
import path from 'path'

import {
  ACTION_DESCRIPTIONS,
  ACTION_NOTES,
  MODE_DESCRIPTIONS,
  autoSwitchPlan,
  AUTO_ONLY_ACTIONS,
  FLOOR_DESCRIPTIONS,
  READ_TOOL_NOTES,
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

describe('effectiveState for an auto-only action', () => {
  test.each([
    ['auto', true, 'auto'],
    ['manual', true, 'disabled'],
    ['auto', false, 'disabled'],
    ['manual', false, 'disabled'],
  ] as const)('mode %s, enabled %s is %s', (mode, enabled, expected) => {
    expect(effectiveState(mode, enabled, true)).toBe(expected)
  })
})

describe('mode copy', () => {
  test('manual says approving runs the fix and names the auto-only exception; auto names the approval-only ones', () => {
    expect(MODE_DESCRIPTIONS.manual).toMatch(/approving there runs it/)
    expect(MODE_DESCRIPTIONS.manual).toMatch(/cleanup_failed_pod, which does nothing in manual mode/)
    for (const name of ['loosen_probes', 'suspend_cronjob', 'set_image_pull_secret']) expect(MODE_DESCRIPTIONS.auto).toContain(name)
  })

  test('autoSwitchPlan splits the enabled actions into those that run and those that still ask', () => {
    expect(autoSwitchPlan(['a', 'b', 'c'], ['b', 'z'])).toEqual({ runs: ['a', 'c'], asks: ['b'] })
    expect(autoSwitchPlan([], ['b'])).toEqual({ runs: [], asks: [] })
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

  test('manual mode says an enabled auto-only action does nothing, instead of calling it held', () => {
    const withCleanup = [...all, 'cleanup_failed_pod']
    expect(permissionSentence('manual', ['restart_pod', 'cleanup_failed_pod'], withCleanup, [], ['cleanup_failed_pod'])).toBe(
      'In manual mode SAGE holds every enabled fix for approval, except cleanup_failed_pod, which does nothing in manual mode (it runs only in auto mode); disabled ones are skipped.',
    )
    // Switched off, there is nothing to say about it.
    expect(permissionSentence('manual', ['restart_pod'], withCleanup, [], ['cleanup_failed_pod'])).toBe(
      'In manual mode SAGE holds every enabled fix for approval; disabled ones are skipped.',
    )
  })

  test('auto mode lists an enabled auto-only action as running', () => {
    const withCleanup = [...all, 'cleanup_failed_pod']
    expect(permissionSentence('auto', ['cleanup_failed_pod'], withCleanup, [], ['cleanup_failed_pod'])).toBe(
      'In auto mode SAGE will run: cleanup_failed_pod. It will hold or skip: restart_pod, scale_deployment, patch_resources, rollback_deployment.',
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
      'describe_cronjob',
      'list_pull_secret_candidates',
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
      'suspend_cronjob',
      'set_image_pull_secret',
      'cleanup_failed_pod',
    ])
    expect(ACTION_DESCRIPTIONS.cleanup_failed_pod).toBe(
      'Remove a pod left behind in Failed state after eviction (never a running pod, never one without a controller)',
    )
    expect(ACTION_DESCRIPTIONS.set_image_pull_secret).toBe(
      'Add an existing image pull secret, which you pick in Slack, to a deployment (always asks first)',
    )
    expect(READ_TOOL_DESCRIPTIONS.list_pull_secret_candidates).toBe(
      'List the names of image pull secrets a namespace already uses (never their contents)',
    )
    expect(ACTION_DESCRIPTIONS.suspend_cronjob).toBe(
      'Pause a CronJob whose last 3 runs all failed, so it starts no new ones (always asks first)',
    )
    expect(READ_TOOL_DESCRIPTIONS.describe_cronjob).toBe("Read a CronJob's schedule and how its last runs went")
    expect([...AUTO_ONLY_ACTIONS]).toEqual(['cleanup_failed_pod'])
    // The notes say what each new action never does.
    expect(Object.keys(ACTION_NOTES)).toEqual(['suspend_cronjob', 'set_image_pull_secret', 'cleanup_failed_pod'])
    expect(ACTION_NOTES.suspend_cronjob).toMatch(/only stops new Jobs/)
    expect(ACTION_NOTES.suspend_cronjob).toMatch(/fixes nothing/)
    expect(ACTION_NOTES.set_image_pull_secret).toMatch(/never reads Secrets/)
    expect(ACTION_NOTES.cleanup_failed_pod).toMatch(/does nothing and does not ask/)
    expect(READ_TOOL_NOTES.list_pull_secret_candidates).toMatch(/never reads a Secret/)
    expect(READ_TOOL_NOTES.list_pull_secret_candidates).toMatch(/Not available to the cluster chat/)
    expect(READ_TOOL_NOTES.describe_cronjob).toMatch(/cluster chat/)
    expect(ACTION_DESCRIPTIONS.rollout_restart).toBe('Restart all pods of a deployment, one batch at a time')
    expect(ACTION_DESCRIPTIONS.loosen_probes).toBe("Relax a deployment's health-check timing (always asks first)")
    expect(Object.keys(FLOOR_DESCRIPTIONS)).toEqual(['delete_pvc', 'scale_to_zero', 'delete_node'])
  })
})

// The backend is the one definition: every catalog action and every read tool
// it knows has a fallback description here, and nothing extra.
describe('descriptions follow the backend', () => {
  const backend = path.join(__dirname, '..', '..', 'backend', 'internal')
  const actionsGo = path.join(backend, 'analyze', 'actions.go')
  const validateGo = path.join(backend, 'settingsvc', 'validate.go')
  const run = fs.existsSync(actionsGo) && fs.existsSync(validateGo) ? test : test.skip

  run('action names match analyze/actions.go', () => {
    const names = [...fs.readFileSync(actionsGo, 'utf8').matchAll(/^\s*Action\w+\s*=\s*"([a-z_]+)"/gm)].map((m) => m[1])
    expect(Object.keys(ACTION_DESCRIPTIONS).sort()).toEqual(names.filter((n) => n !== 'none').sort())
  })

  run('read tool names match settingsvc/validate.go', () => {
    const src = fs.readFileSync(validateGo, 'utf8')
    const list = src.slice(src.indexOf('var readTools = []string{'), src.indexOf('}', src.indexOf('var readTools = []string{')))
    const names = [...list.matchAll(/"([a-z_]+)"/g)].map((m) => m[1])
    expect(Object.keys(READ_TOOL_DESCRIPTIONS)).toEqual(names)
  })

  run('docs/remediation-options.md names every catalog action, so its list cannot fall behind', () => {
    const doc = path.join(__dirname, '..', '..', 'docs', 'remediation-options.md')
    if (!fs.existsSync(doc)) return
    const text = fs.readFileSync(doc, 'utf8')
    const names = [...fs.readFileSync(actionsGo, 'utf8').matchAll(/^\s*Action\w+\s*=\s*"([a-z_]+)"/gm)].map((m) => m[1]).filter((n) => n !== 'none')
    expect(names.filter((n) => !text.includes('`' + n + '`'))).toEqual([])
    // The count in the prose and one table row per action must match the catalog too.
    const words = ['zero', 'one', 'two', 'three', 'four', 'five', 'six', 'seven', 'eight', 'nine', 'ten', 'eleven', 'twelve']
    const stated = /^(\w+) switchable actions\./m.exec(text)?.[1].toLowerCase()
    expect(words.indexOf(stated ?? '')).toBe(names.length)
    const rows = text.slice(text.indexOf('## Where SAGE is today'), text.indexOf('Never automatic')).match(/^\| `[a-z_]+` \|/gm) ?? []
    expect(rows).toHaveLength(names.length)
  })

  run('every action the backend flags NeedsEvictedPod is auto-only here, and no other', () => {
    const src = fs.readFileSync(actionsGo, 'utf8')
    const consts = new Map([...src.matchAll(/^\s*(Action\w+)\s*=\s*"([a-z_]+)"/gm)].map((m) => [m[1], m[2]]))
    const flagged = [...src.matchAll(/Name:\s*(Action\w+),[^}]*?NeedsEvictedPod:\s*true/g)].map((m) => consts.get(m[1]))
    expect(flagged.length).toBeGreaterThan(0)
    expect([...AUTO_ONLY_ACTIONS].sort()).toEqual(flagged.sort())
  })

  run('the ApprovalOnly actions in the backend catalog are the three that always ask', () => {
    const src = fs.readFileSync(actionsGo, 'utf8')
    const consts = new Map([...src.matchAll(/^\s*(Action\w+)\s*=\s*"([a-z_]+)"/gm)].map((m) => [m[1], m[2]]))
    const approval = [...src.matchAll(/Name:\s*(Action\w+),[^}]*?ApprovalOnly:\s*true/g)].map((m) => consts.get(m[1]))
    expect(approval.sort()).toEqual(['loosen_probes', 'set_image_pull_secret', 'suspend_cronjob'])
  })
})
