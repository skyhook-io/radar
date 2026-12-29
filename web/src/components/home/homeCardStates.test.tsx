// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { renderToStaticMarkup } from 'react-dom/server'
import { afterEach, describe, expect, it, vi } from 'vitest'
import type { DashboardResponse } from '../../api/client'
import { RadarFeatureUnsupportedError } from '../../api/radarFeatures'

type Q = { data?: unknown; isError?: boolean; error?: unknown; coverage?: { status: string } }
const state = vi.hoisted(() => ({
  lists: {} as Record<string, Q>,
  cnpg: { fleet: null as unknown, query: { isError: false, error: null as unknown } },
  velero: {} as Q,
  substrate: {} as Q,
  sandbox: {} as Q,
  kagent: {} as Q,
  kagentSupport: 'supported',
  veleroAttention: 0,
  recentChanges: { data: undefined as unknown, truncated: false, isError: false },
}))
const q = (x: Q) => ({ isError: false, error: null, ...x })
vi.mock('../../api/client', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../../api/client')>()),
  useResources: (kind: string) => q(state.lists[kind] ?? {}),
  useRadarFeature: () => ({ support: state.kagentSupport }),
}))
vi.mock('../cnpg/useCNPGSidebarWorkspace', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../cnpg/useCNPGSidebarWorkspace')>()),
  useCNPGFleet: () => state.cnpg,
}))
vi.mock('../../api/velero', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../../api/velero')>()),
  useVeleroWorkspace: () => q(state.velero),
}))
vi.mock('../velero/attention', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../velero/attention')>()),
  veleroAttentionCount: () => ({ count: state.veleroAttention, lowerBound: false, title: '' }),
}))
vi.mock('../../api/substrateWorkspace', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../../api/substrateWorkspace')>()),
  useSubstrateWorkspace: () => q(state.substrate),
}))
vi.mock('../../api/agentSandbox', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../../api/agentSandbox')>()),
  useAgentSandboxWorkspace: () => q(state.sandbox),
}))
vi.mock('../../api/kagent', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../../api/kagent')>()),
  useKagentWorkspace: () => q(state.kagent),
}))
vi.mock('../workspace/useWorkspaceNavigate', () => ({ useWorkspaceNavigate: () => () => {} }))
vi.mock('../../api/timelineSource', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../../api/timelineSource')>()),
  useRecentChangesRing: () => state.recentChanges,
}))

const { AgentsCard, BackupsCard, ChangesCard, GitOpsCard, PostgresCard, RolloutsCard } = await import('./homeStatusCards')

afterEach(() => {
  state.lists = {}
  state.cnpg = { fleet: null, query: { isError: false, error: null } }
  state.velero = {}
  state.substrate = {}
  state.sandbox = {}
  state.kagent = {}
  state.kagentSupport = 'supported'
  state.veleroAttention = 0
  state.recentChanges = { data: undefined, truncated: false, isError: false }
})

const html = (el: React.ReactElement) => renderToStaticMarkup(el).replace(/&#x27;|&#39;/g, "'")
const argo = [{ name: 'applications', group: 'argoproj.io' }] as never
const gitops = (namespaces: string[] = []) => html(<GitOpsCard namespaces={namespaces} apiResources={argo} onNavigate={() => {}} data={{} as DashboardResponse} />)

describe('GitOps card states', () => {
  it('keeps ClusterProfiles in scope when the picked namespaces contain no Profiles', () => {
    const resources = ['clusterprofiles', 'profiles'].map(name => ({ name, group: 'config.projectsveltos.io' }))
    const card = () => html(<GitOpsCard namespaces={['grove']} apiResources={resources as never} onNavigate={() => {}} data={{} as DashboardResponse} />)
    state.lists.profiles = { data: [] }
    state.lists.clusterprofiles = { data: [{ kind: 'ClusterProfile', metadata: { name: 'canopy' } }] }
    expect(card()).toContain('1 profile')
    expect(card()).not.toContain('delivered.')
    state.lists.clusterprofiles = { data: [] }
    expect(card()).toContain('No Sveltos profiles in the picked namespaces.')
  })

  it('identifies a missing list and a stale sibling separately', () => {
    const resources = ['clusterprofiles', 'profiles'].map(name => ({ name, group: 'config.projectsveltos.io' }))
    const card = () => html(<GitOpsCard namespaces={[]} apiResources={resources as never} onNavigate={() => {}} data={{} as DashboardResponse} />)
    state.lists.clusterprofiles = { data: [] }
    state.lists.profiles = { isError: true }
    expect(card()).toContain('namespaced Profiles couldn’t be read')
    state.lists.profiles = { data: [] }
    state.lists.clusterprofiles = { data: [], isError: true }
    expect(card()).toContain('ClusterProfiles didn’t refresh')
  })

  it('shows a crashing Argo CD controller alongside Flux without the application API', () => {
    state.lists.kustomizations = { data: [] }
    const resources = [{ name: 'kustomizations', group: 'kustomize.toolkit.fluxcd.io' }]
    const data = { gitopsControllers: { controllers: [{ tool: 'argocd', name: 'repo-server', status: 'crashing' }] } } as unknown as DashboardResponse
    expect(html(<GitOpsCard namespaces={[]} apiResources={resources as never} onNavigate={() => {}} data={data} />)).toContain('repo-server crashing')
  })

  it('names a failed Sveltos refresh alongside a readable list', () => {
    state.lists.clusterprofiles = { data: [], isError: true }
    state.lists.applications = { data: [] }
    const resources = [{ name: 'applications', group: 'argoproj.io' }, { name: 'clusterprofiles', group: 'config.projectsveltos.io' }]
    const out = html(<GitOpsCard namespaces={[]} apiResources={resources as never} onNavigate={() => {}} data={{} as DashboardResponse} />)
    expect(out).toContain('Sveltos didn’t refresh')
    expect(out).toContain('No Argo CD applications or Sveltos profiles in what Radar could read here.')
  })

  it('shows no count before the list loads', () => {
    const out = gitops()
    expect(out).toContain('GitOps · Argo CD')
    expect(out).toContain('Reading applications')
    expect(out).not.toContain('0 apps')
    expect(out).not.toContain('Partly checked')
  })

  it('says it couldn’t check when the read failed, with no counts', () => {
    state.lists.applications = { isError: true, error: new Error('boom') }
    const out = gitops()
    expect(out).toContain("Couldn't check")
    expect(out).not.toContain('Partly checked')
    expect(out).not.toContain('0/0')
    expect(out).not.toContain('0 apps')
  })

  it('answers a complete, empty read of the picked namespaces plainly', () => {
    state.lists.applications = { data: [], coverage: { status: 'complete' } }
    const out = gitops(['team-a'])
    expect(out).toContain('None in the picked namespaces')
    expect(out).not.toContain('Partly checked')
  })

  it('says there are none when a complete read of every namespace finds none', () => {
    state.lists.applications = { data: [], coverage: { status: 'complete' } }
    const out = gitops()
    expect(out).toContain('No Argo CD applications yet.')
    expect(out).not.toContain('Partly checked')
    expect(out).not.toContain('0/0')
  })

  it('keeps the all-clear rule: a partly read list is still partial', () => {
    state.lists.applications = { data: [], coverage: { status: 'partial' } }
    expect(gitops(['team-a'])).toContain('Partly checked')
  })
})

describe('Platform cards on a failed read', () => {
  it('Postgres says it couldn’t check instead of vanishing', () => {
    state.cnpg = { fleet: null, query: { isError: true, error: new Error('boom') } }
    const out = html(<PostgresCard namespaces={[]} apiResources={[{ group: 'postgresql.cnpg.io', name: 'clusters' }] as never} />)
    expect(out).toContain("Couldn't check")
    expect(out).not.toContain('Partly checked')
  })

  it('Postgres stays hidden on an older Radar', () => {
    state.cnpg = { fleet: null, query: { isError: true, error: new RadarFeatureUnsupportedError('cnpgWorkspace', {}) } }
    expect(html(<PostgresCard namespaces={[]} apiResources={[{ group: 'postgresql.cnpg.io', name: 'clusters' }] as never} />)).toBe('')
  })

  it('Backups says it couldn’t check instead of vanishing', () => {
    state.velero = { isError: true, error: new Error('boom') }
    expect(html(<BackupsCard apiResources={[{ group: 'velero.io', name: 'backups' }] as never} />)).toContain("Couldn't check")
  })

  it('Backups is not calm while an active schedule has no good run', () => {
    state.velero = {
      data: {
        installed: true,
        schedules: [
          { namespace: 'velero', name: 'nightly', cron: '0 1 * * *', state: 'onSchedule', runs: { read: 'complete', newestCompleted: { completed: '2026-12-01T00:00:00Z' } } },
          { namespace: 'velero', name: 'hourly', cron: '0 * * * *', state: 'onSchedule', runs: { read: 'complete' } },
        ],
      },
    }
    const out = html(<BackupsCard apiResources={[{ group: 'velero.io', name: 'backups' }] as never} />)
    expect(out).toContain('no good run')
    expect(out).not.toContain('on time')
  })
})

describe('Card rows put the broken first', () => {
  it('Backups lists a late schedule even when it comes fifth', () => {
    const onTime = (name: string) => ({ namespace: 'velero', name, cron: '0 1 * * *', state: 'onSchedule', runs: { read: 'complete', newestCompleted: { completed: '2026-12-01T00:00:00Z' } } })
    state.velero = { data: { installed: true, schedules: [onTime('a'), onTime('b'), onTime('c'), onTime('d'), { ...onTime('late-one'), state: 'late' }] } }
    expect(html(<BackupsCard apiResources={[{ group: 'velero.io', name: 'backups' }] as never} />)).toContain('late-one')
  })
})

describe('Failed and empty reads', () => {
  it('Rollouts says a failed read failed, not that some namespaces weren’t read', () => {
    state.lists.rollouts = { isError: true, error: new Error('boom') }
    const out = html(<RolloutsCard namespaces={[]} apiResources={[{ name: 'rollouts', group: 'argoproj.io' }] as never} onNavigateToKind={() => {}} />)
    expect(out).toContain("Couldn't check")
    expect(out).not.toContain('some namespaces weren’t read')
  })

  it('GitOps with no applications and unchecked controllers says there are none, not 0 apps', () => {
    state.lists.applications = { data: [], coverage: { status: 'complete' } }
    const data = { gitopsControllers: { status: 'unknown', controllers: [], unreadNamespaces: ['argocd'], uncheckedTools: ['argocd'] } } as unknown as DashboardResponse
    const out = html(<GitOpsCard namespaces={[]} apiResources={argo} onNavigate={() => {}} data={data} />)
    expect(out).toContain('None you can see')
    expect(out).toContain('No Argo CD applications in what Radar could read here.')
    expect(out).toContain('controller health not checked')
    expect(out).not.toContain('0 apps')
  })
})

describe('AI agents card while loading', () => {
  const sandbox = [{ group: 'agents.x-k8s.io', name: 'sandboxes' }] as never

  it('does not call a workspace that hasn’t loaded yet unread', () => {
    const out = html(<AgentsCard namespaces={[]} apiResources={sandbox} />)
    expect(out).not.toContain('not read')
    expect(out).not.toContain('Partly checked')
  })

  it('names a workspace whose read failed', () => {
    state.sandbox = { isError: true, error: new Error('boom') }
    expect(html(<AgentsCard namespaces={[]} apiResources={sandbox} />)).toContain('Agent Sandbox not read')
  })
})

describe('Round 2: partial sources', () => {
  it('GitOps renders what loaded and names the source that failed', () => {
    state.lists.applications = { data: [{ metadata: { name: 'web' }, status: { sync: { status: 'Synced' }, health: { status: 'Healthy' } } }], coverage: { status: 'complete' } }
    state.lists.kustomizations = { isError: true, error: new Error('boom') }
    const out = html(<GitOpsCard namespaces={[]} apiResources={[{ name: 'applications', group: 'argoproj.io' }, { name: 'kustomizations', group: 'kustomize.toolkit.fluxcd.io' }] as never} onNavigate={() => {}} data={{} as DashboardResponse} />)
    expect(out).not.toContain("Couldn't check")
    expect(out).toContain('Flux couldn’t be read')
    expect(out).not.toContain('synced and healthy')
  })

  it('an application being deleted is not an all-clear', () => {
    const app = (deletionTimestamp?: string) => ({ metadata: { name: 'web', deletionTimestamp }, status: { sync: { status: 'Synced' }, health: { status: 'Healthy' } } })
    const card = () => html(<GitOpsCard namespaces={[]} apiResources={[{ name: 'applications', group: 'argoproj.io' }] as never} onNavigate={() => {}} data={{} as DashboardResponse} />)
    state.lists.applications = { data: [app()], coverage: { status: 'complete' } }
    expect(card()).toContain('synced and healthy')
    state.lists.applications = { data: [app('2026-12-10T00:00:00Z')], coverage: { status: 'complete' } }
    expect(card()).not.toContain('synced and healthy')
  })

  it('a HelmRelease whose current spec Flux hasn’t reconciled is not an all-clear', () => {
    const hr = (observedGeneration: number) => ({ metadata: { name: 'app', generation: 3 }, status: { observedGeneration, conditions: [{ type: 'Ready', status: 'True' }] } })
    const card = () => html(<GitOpsCard namespaces={[]} apiResources={[{ name: 'helmreleases', group: 'helm.toolkit.fluxcd.io' }] as never} onNavigate={() => {}} data={{} as DashboardResponse} />)
    state.lists.helmreleases = { data: [hr(3)], coverage: { status: 'complete' } }
    expect(card()).toContain('synced and healthy')
    state.lists.helmreleases = { data: [hr(2)], coverage: { status: 'complete' } }
    expect(card()).not.toContain('synced and healthy')
  })

  it('an Argo CD row shows a failed sync operation, not the status it left behind', () => {
    state.lists.applications = { data: [
      { metadata: { name: 'prom' }, status: { sync: { status: 'OutOfSync' }, health: { status: 'Healthy' }, operationState: { phase: 'Failed' } } },
    ], coverage: { status: 'complete' } }
    const out = html(<GitOpsCard namespaces={[]} apiResources={[{ name: 'applications', group: 'argoproj.io' }] as never} onNavigate={() => {}} data={{} as DashboardResponse} />)
    expect(out).toContain('>Failed<')
  })

  it('a healthy Argo CD list is no all-clear when its controller went unchecked, named or not', () => {
    state.lists.applications = { data: [{ metadata: { name: 'web' }, status: { sync: { status: 'Synced' }, health: { status: 'Healthy' } } }], coverage: { status: 'complete' } }
    const data = { gitopsControllers: { status: 'unknown', controllers: [], uncheckedTools: ['argocd'] } } as unknown as DashboardResponse
    const out = html(<GitOpsCard namespaces={[]} apiResources={[{ name: 'applications', group: 'argoproj.io' }] as never} onNavigate={() => {}} data={data} />)
    expect(out).not.toContain('synced and healthy')
    expect(out).toContain('controller health not checked')
    expect(out).not.toContain('controller health not checked (')
  })

  it('names a crashing controller even when the application list failed or is still loading', () => {
    const data = { gitopsControllers: { status: 'degraded', controllers: [{ name: 'argocd-application-controller', tool: 'argocd', namespace: 'argocd', ready: 0, total: 1, status: 'crashing', crashReason: 'CrashLoopBackOff' }] } } as unknown as DashboardResponse
    const card = () => html(<GitOpsCard namespaces={[]} apiResources={[{ name: 'applications', group: 'argoproj.io' }] as never} onNavigate={() => {}} data={data} />)
    state.lists.applications = { isError: true, error: new Error('boom') }
    expect(card()).toContain('argocd-application-controller CrashLoopBackOff')
    expect(card()).not.toContain("Couldn't check")
    state.lists.applications = {}
    expect(card()).toContain('argocd-application-controller CrashLoopBackOff')
    expect(card()).not.toContain('Reading applications')
  })

  it('says a reconciler that isn’t running is not running, not 0/0 ready', () => {
    state.lists.applications = { data: [{ metadata: { name: 'web' }, status: { sync: { status: 'Synced' }, health: { status: 'Healthy' } } }], coverage: { status: 'complete' } }
    const data = { gitopsControllers: { status: 'degraded', controllers: [{ name: 'argocd-application-controller', tool: 'argocd', namespace: 'argocd', ready: 0, total: 0, status: 'degraded' }] } } as unknown as DashboardResponse
    const out = html(<GitOpsCard namespaces={[]} apiResources={[{ name: 'applications', group: 'argoproj.io' }] as never} onNavigate={() => {}} data={data} />)
    expect(out).toContain('argocd-application-controller not running')
    expect(out).not.toContain('synced and healthy')
  })

  it('a Flux controller nobody could check leaves an Argo CD card alone', () => {
    state.lists.applications = { data: [{ metadata: { name: 'web' }, status: { sync: { status: 'Synced' }, health: { status: 'Healthy' } } }], coverage: { status: 'complete' } }
    const data = { gitopsControllers: { status: 'healthy', controllers: [], uncheckedTools: ['fluxcd'] } } as unknown as DashboardResponse
    const out = html(<GitOpsCard namespaces={[]} apiResources={[{ name: 'applications', group: 'argoproj.io' }] as never} onNavigate={() => {}} data={data} />)
    expect(out).toContain('synced and healthy')
  })

  it('an Argo CD row names only the status that is wrong', () => {
    state.lists.applications = { data: [
      { metadata: { name: 'hub' }, status: { sync: { status: 'Synced' }, health: { status: 'Degraded' } } },
      { metadata: { name: 'prom' }, status: { sync: { status: 'OutOfSync' }, health: { status: 'Healthy' } } },
    ], coverage: { status: 'complete' } }
    const out = html(<GitOpsCard namespaces={[]} apiResources={[{ name: 'applications', group: 'argoproj.io' }] as never} onNavigate={() => {}} data={{} as DashboardResponse} />)
    expect(out).toContain('>Degraded<')
    expect(out).not.toContain('Degraded · Synced')
  })

  it('AI agents holds the all-clear while another source is still reading', () => {
    state.sandbox = { data: { counts: { sandboxes: { running: 1, total: 1 } }, attentionTotal: 0, attentionComplete: true } }
    const out = html(<AgentsCard namespaces={[]} apiResources={[{ group: 'agents.x-k8s.io', name: 'sandboxes' }, { group: 'api.kagent.dev', name: 'agents' }] as never} />)
    expect(out).not.toContain('Nothing needs attention')
    expect(out).toContain('reading kagent…')
  })
})

describe('AI agents with a stale source', () => {
  it('gives no all-clear when the latest refresh failed over cached data', () => {
    state.sandbox = { data: { counts: { sandboxes: { running: 1, total: 1 } }, attentionTotal: 0, attentionComplete: true }, isError: true, error: new Error('boom') }
    const out = html(<AgentsCard namespaces={[]} apiResources={[{ group: 'agents.x-k8s.io', name: 'sandboxes' }] as never} />)
    expect(out).not.toContain('Nothing needs attention')
    expect(out).toContain('Agent Sandbox didn’t refresh')
  })
})

describe('GitOps with controllers Radar could not read', () => {
  it('gives no all-clear and says controller health was not checked', () => {
    state.lists.applications = { data: [{ metadata: { name: 'a' }, status: { sync: { status: 'Synced' }, health: { status: 'Healthy' } } }], coverage: { status: 'complete' } }
    const data = { gitopsControllers: { status: 'unknown', controllers: [], unreadNamespaces: ['argocd'], uncheckedTools: ['argocd'] } } as unknown as DashboardResponse
    const out = html(<GitOpsCard namespaces={[]} apiResources={argo} onNavigate={() => {}} data={data} />)
    expect(out).toContain('controller health not checked (argocd)')
    expect(out).not.toContain('synced and healthy')
  })
})

describe('Cards over a failed refresh of cached data', () => {
  const boom = { isError: true, error: new Error('boom') }

  it('Backups gives no on-time verdict and says Velero didn’t refresh', () => {
    state.velero = {
      ...boom,
      data: { installed: true, schedules: [{ namespace: 'velero', name: 'nightly', cron: '0 1 * * *', state: 'onSchedule', runs: { read: 'complete', newestCompleted: { completed: '2026-12-01T00:00:00Z' } } }] },
    }
    const out = html(<BackupsCard apiResources={[{ group: 'velero.io', name: 'backups' }] as never} />)
    expect(out).toContain('Velero didn’t refresh')
    expect(out).toContain('Partly checked')
  })

  it('Postgres gives no all-clear and says it didn’t refresh', () => {
    state.cnpg = {
      fleet: { rows: [{ key: 'db/pg', name: 'pg', attention: false, hibernated: false, problems: [], instances: { ready: 1, desired: 1 }, protection: { summary: { text: 'backed up' } } }], incompleteKinds: [], attentionCount: 0, categoryCounts: { protection: {} } },
      query: boom,
    }
    const out = html(<PostgresCard namespaces={[]} apiResources={[{ group: 'postgresql.cnpg.io', name: 'clusters' }] as never} />)
    expect(out).toContain('Postgres didn’t refresh')
    expect(out).not.toContain('All running instances ready')
  })

  it('GitOps names the source that didn’t refresh instead of blaming namespaces', () => {
    state.lists.applications = { ...boom, data: [{ metadata: { name: 'web' }, status: { sync: { status: 'Synced' }, health: { status: 'Healthy' } } }], coverage: { status: 'complete' } }
    const out = gitops()
    expect(out).toContain('Argo CD didn’t refresh')
    expect(out).not.toContain('synced and healthy')
  })

  it('Rollouts gives no all-clear and says it didn’t refresh', () => {
    state.lists.rollouts = { ...boom, data: [{ metadata: { name: 'r' }, spec: {}, status: { phase: 'Healthy' } }], coverage: { status: 'complete' } }
    const out = html(<RolloutsCard namespaces={[]} apiResources={[{ name: 'rollouts', group: 'argoproj.io' }] as never} onNavigateToKind={() => {}} />)
    expect(out).toContain('Argo Rollouts didn’t refresh')
    expect(out).not.toContain('some namespaces')
  })
})

describe('Round 3 card states', () => {
  it('a reconciler that isn’t running warns, even over healthy applications', () => {
    state.lists.applications = { data: [{ metadata: { name: 'web', namespace: 'argocd' }, status: { sync: { status: 'Synced' }, health: { status: 'Healthy' } } }], coverage: { status: 'complete' } }
    const data = { gitopsControllers: { status: 'degraded', controllers: [{ name: 'argocd-application-controller', tool: 'argocd', namespace: 'argocd', ready: 0, total: 1, status: 'degraded' }] } } as unknown as DashboardResponse
    expect(html(<GitOpsCard namespaces={[]} apiResources={argo} onNavigate={() => {}} data={data} />)).toContain('border-amber-500/40')
  })

  it('an Argo CD card names only Argo CD’s unread controller namespace', () => {
    state.lists.applications = { data: [], coverage: { status: 'complete' } }
    const data = { gitopsControllers: { status: 'unknown', controllers: [], unreadNamespaces: ['argocd', 'flux-system'], uncheckedTools: ['argocd', 'fluxcd'] } } as unknown as DashboardResponse
    const out = html(<GitOpsCard namespaces={[]} apiResources={argo} onNavigate={() => {}} data={data} />)
    expect(out).toContain('argocd')
    expect(out).not.toContain('flux-system')
  })

  it('Backups shows Velero needing attention even with no schedules', () => {
    state.velero = { data: { installed: true, schedules: [] } }
    state.veleroAttention = 2
    expect(html(<BackupsCard apiResources={[{ group: 'velero.io', name: 'backups' }] as never} />)).toContain('2 need attention')
  })

  it('Backups stays hidden with no schedules and nothing to look at', () => {
    state.velero = { data: { installed: true, schedules: [] } }
    expect(html(<BackupsCard apiResources={[{ group: 'velero.io', name: 'backups' }] as never} />)).toBe('')
  })
})

describe('Final review card states', () => {
  it('Postgres gives no all-clear when an instance reports no readiness', () => {
    state.cnpg = {
      fleet: { rows: [{ key: 'db/pg', name: 'pg', attention: false, hibernated: false, problems: [], instances: { ready: null, desired: null }, protection: { summary: { text: 'backed up' } } }], incompleteKinds: [], attentionCount: 0, categoryCounts: { protection: {} } },
      query: { isError: false, error: null },
    }
    const out = html(<PostgresCard namespaces={[]} apiResources={[{ group: 'postgresql.cnpg.io', name: 'clusters' }] as never} />)
    expect(out).not.toContain('All running instances ready')
    expect(out).toContain('readiness not reported')
  })

  it('AI agents says it couldn’t check when every source failed', () => {
    state.sandbox = { isError: true, error: new Error('boom') }
    const out = html(<AgentsCard namespaces={[]} apiResources={[{ group: 'agents.x-k8s.io', name: 'sandboxes' }] as never} />)
    expect(out).toContain('Couldn’t check')
  })

  it('GitOps names one object in the singular, and Argo CD with Flux as GitOps objects', () => {
    const healthy = { metadata: { name: 'web' }, status: { sync: { status: 'Synced' }, health: { status: 'Healthy' } } }
    state.lists.applications = { data: [healthy], coverage: { status: 'complete' } }
    expect(gitops()).toContain('1 application</span> synced and healthy')
    state.lists.kustomizations = { data: [{ metadata: { name: 'k', generation: 1 }, status: { observedGeneration: 1, conditions: [{ type: 'Ready', status: 'True' }] } }], coverage: { status: 'complete' } }
    const both = html(<GitOpsCard namespaces={[]} apiResources={[{ name: 'applications', group: 'argoproj.io' }, { name: 'kustomizations', group: 'kustomize.toolkit.fluxcd.io' }] as never} onNavigate={() => {}} data={{} as DashboardResponse} />)
    expect(both).toContain('2 GitOps objects</span>')
  })
})

describe('ChangesCard markers', () => {
  it('snaps marker positions to track slots so 5s ticks stay stable within a slot and advance across slots', () => {
    vi.useFakeTimers()
    const baseNow = Date.parse('2026-12-18T12:00:00Z')
    vi.setSystemTime(baseNow)
    vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
    state.recentChanges = {
      data: [{
        id: 'evt-1',
        kind: 'Deployment',
        namespace: 'default',
        name: 'api',
        eventType: 'update',
        timestamp: new Date(baseNow - 2 * 3_600_000).toISOString(),
      }],
      truncated: false,
      isError: false,
    }
    const container = document.createElement('div')
    document.body.appendChild(container)
    const root = createRoot(container)
    try {
      act(() => { root.render(<ChangesCard namespaces={[]} onNavigate={() => {}} />) })
      const marker = () => Array.from(container.querySelectorAll('span')).find((el) => el.style.left.includes('clamp('))
      const initialLeft = marker()?.style.left
      expect(initialLeft).toBeTruthy()

      // Within the 6h window (180s per slot), a 5s tick keeps left identical so no CSS transition fires.
      act(() => { vi.advanceTimersByTime(5_000) })
      expect(marker()?.style.left).toBe(initialLeft)

      // Advancing past a slot boundary moves the marker to the next slot.
      act(() => { vi.advanceTimersByTime(180_000) })
      expect(marker()?.style.left).not.toBe(initialLeft)
    } finally {
      act(() => { root.unmount() })
      container.remove()
      vi.unstubAllGlobals()
      vi.useRealTimers()
    }
  })
})
