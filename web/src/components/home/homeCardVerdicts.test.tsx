// @vitest-environment jsdom
import { renderToStaticMarkup } from 'react-dom/server'
import { afterEach, describe, expect, it, vi } from 'vitest'
import type { SveltosDeliveryRollup } from '@skyhook-io/k8s-ui/types/sveltos'
import type { DashboardResponse } from '../../api/client'

const state = vi.hoisted(() => ({
  inventory: [] as unknown[] | undefined,
  inventoryFailed: false,
  storageDenied: undefined as { count: number; names?: string[] } | undefined,
  helmPoll: undefined as boolean | undefined,
  lists: {} as Record<string, { data?: unknown[]; sveltos?: Record<string, SveltosDeliveryRollup>; coverage?: { status: string } }>,
}))
vi.mock('../../api/client', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../../api/client')>()),
  useHelmInventory: (_ns: string[], options?: { poll?: boolean }) => { state.helmPoll = options?.poll; return { data: state.inventory ? { releases: state.inventory, observed: [], storageDenied: state.storageDenied } : undefined, isError: state.inventoryFailed } },
  useResources: (kind: string) => state.lists[kind] ?? { data: undefined },
}))
vi.mock('react-router-dom', async (importOriginal) => ({
  ...(await importOriginal<typeof import('react-router-dom')>()),
  useLocation: () => ({ search: '' }),
}))
vi.mock('../workspace/useWorkspaceNavigate', () => ({ useWorkspaceNavigate: () => () => {} }))

const { CertificatesCard, ChecksCard, GitOpsCard, HelmCard, RightsizingCard, RolloutsCard, VulnerabilitiesCard } = await import('./homeStatusCards')

afterEach(() => {
  state.inventory = []
  state.inventoryFailed = false
  state.storageDenied = undefined
  state.lists = {}
  vi.unstubAllGlobals()
})

const dashboard = (overrides: Partial<DashboardResponse>) => ({ ...overrides }) as DashboardResponse

describe('Best practices verdict', () => {
  it('gives no all-clear when nothing was checked', () => {
    const html = renderToStaticMarkup(<ChecksCard onNavigate={() => {}} data={dashboard({ audit: { passing: 0, warning: 0, danger: 0, categories: {} } })} />)
    expect(html).toContain('Nothing checked yet')
    expect(html).not.toContain('All passing')
  })

  it('links to the Kubernetes NetworkPolicy audit separately from the broader coverage figure', () => {
    const html = renderToStaticMarkup(
      <ChecksCard
        onNavigate={() => {}}
        onOpenCheck={() => {}}
        data={dashboard({
          audit: { passing: 1, warning: 2, danger: 0, categories: {} },
          networkPolicyCoverage: {
            totalPolicies: 1,
            coveredWorkloads: 2,
            coveredWorkloadsIfStaged: 2,
            totalWorkloads: 5,
            ignoredNamespaceWorkloads: 4,
            hostNetworkWorkloads: 2,
          },
        })}
      />,
    )
    expect(html).toContain('aria-label="Show workloads not selected by a Kubernetes NetworkPolicy"')
    expect(html).toContain('Kubernetes NetworkPolicy gaps')
    expect(html).toContain('title="Checks only Kubernetes NetworkPolicies, not Cilium or Calico policies"')
    expect(html).toContain('2 of 5 covered')
  })

  it('gives no all-clear when some inputs were not read', () => {
    const html = renderToStaticMarkup(<ChecksCard onNavigate={() => {}} data={dashboard({ audit: { passing: 40, warning: 0, danger: 0, categories: {}, missingInputs: ['pods'] } })} />)
    expect(html).toContain('Partly checked')
    expect(html).not.toContain('All passing')
  })

  for (const [missingInputs, onlyProtectedSecretsUnread, warning] of [
    [['secrets'], true, undefined],
    [['secrets', 'pods'], true, 'pods not read'],
    [['secrets'], undefined, 'secrets not read'],
  ] as const) {
    it(`warns of ${warning ?? 'nothing'} with ${missingInputs.join(', ')} missing${onlyProtectedSecretsUnread ? ', Secrets only in Radar’s own namespace' : ''}`, () => {
      const html = renderToStaticMarkup(<ChecksCard onNavigate={() => {}} data={dashboard({ audit: { passing: 40, warning: 0, danger: 0, categories: {}, missingInputs: [...missingInputs], onlyProtectedSecretsUnread } })} />)
      expect(html).toContain(warning ?? 'All passing')
      expect(html.includes('Partly checked')).toBe(!!warning)
      expect(html.includes('not read')).toBe(!!warning)
    })
  }
})

describe('An integration with nothing readable', () => {
  it('says it couldn’t check instead of disappearing', () => {
    state.lists.rollouts = { data: [], coverage: { status: 'partial' } }
    const html = renderToStaticMarkup(<RolloutsCard namespaces={['a', 'b']} apiResources={[{ name: 'rollouts', group: 'argoproj.io' }] as never} onNavigateToKind={() => {}} />)
    expect(html).toContain('Couldn&#x27;t check')
  })

  it('stays hidden when the read was complete and empty', () => {
    state.lists.rollouts = { data: [], coverage: { status: 'complete' } }
    expect(renderToStaticMarkup(<RolloutsCard namespaces={[]} apiResources={[{ name: 'rollouts', group: 'argoproj.io' }] as never} onNavigateToKind={() => {}} />)).toBe('')
  })
})

describe('A stalled rollout', () => {
  it('is not called stable while its phase still reads Healthy', () => {
    const stalled = { apiVersion: 'argoproj.io/v1alpha1', kind: 'Rollout', metadata: { name: 'api', namespace: 'a', uid: '1', generation: 2 }, spec: { replicas: 2 }, status: { phase: 'Healthy', observedGeneration: '2', conditions: [{ type: 'Progressing', status: 'False', reason: 'ProgressDeadlineExceeded', message: 'ReplicaSet api-7 has timed out progressing.' }] } }
    state.lists.rollouts = { data: [stalled], coverage: { status: 'complete' } }
    const html = renderToStaticMarkup(<RolloutsCard namespaces={[]} apiResources={[{ name: 'rollouts', group: 'argoproj.io' }] as never} onNavigateToKind={() => {}} />)
    expect(html).toContain('1 degraded')
    expect(html).toContain('ReplicaSet api-7 has timed out progressing.')
    expect(html).not.toContain('All on their stable version')
  })
})

describe('Certificates read in only some namespaces', () => {
  it('gives no all-clear', () => {
    const certificateHealth = { total: 2, healthy: 2, warning: 0, critical: 0, expired: 0, partial: true }
    const html = renderToStaticMarkup(<CertificatesCard onNavigate={() => {}} data={dashboard({ certificateHealth })} />)
    expect(html).not.toContain('none expiring soon')
    expect(html).toContain('Secrets weren’t read in every namespace')
  })
})

describe('Certificates with none found in a partial read', () => {
  it('says the read was partial instead of hiding or claiming none', () => {
    const certificateHealth = { total: 0, healthy: 0, warning: 0, critical: 0, expired: 0, partial: true }
    const html = renderToStaticMarkup(<CertificatesCard onNavigate={() => {}} data={dashboard({ certificateHealth })} />)
    expect(html).toContain('Partly checked')
    expect(html).not.toContain('none expiring soon')
    expect(html).not.toContain('0 TLS certificates')
  })

  it('stays hidden after a complete read that found none', () => {
    expect(renderToStaticMarkup(<CertificatesCard onNavigate={() => {}} data={dashboard({ certificateHealth: null })} />)).toBe('')
  })

  it('doesn’t call Certificates partly checked when only Radar’s own namespace is unread', () => {
    const card = (health: object) => renderToStaticMarkup(<CertificatesCard onNavigate={() => {}} data={dashboard({ certificateHealth: { total: 3, healthy: 3, warning: 0, critical: 0, expired: 0, partial: true, ...health } })} />)
    expect(card({ onlyProtectedUnread: true })).not.toContain('Partly checked')
    expect(card({ onlyProtectedUnread: true })).toContain('none expiring soon')
    expect(card({ total: 0, healthy: 0, unread: true, onlyProtectedUnread: true })).toBe('')
    // A real gap, and an older Radar, which can't tell them apart.
    expect(card({})).toContain('Partly checked')
  })
})

describe('Certificates when no Secrets were read', () => {
  it('says certificates aren’t checked', () => {
    const certificateHealth = { total: 0, healthy: 0, warning: 0, critical: 0, expired: 0, unread: true, partial: true }
    const html = renderToStaticMarkup(<CertificatesCard onNavigate={() => {}} data={dashboard({ certificateHealth })} />)
    expect(html).toContain('Secrets can’t be listed here, so certificates aren’t checked.')
    expect(html).not.toContain('Partly checked')
  })
})

describe('Certificates when access to Secrets couldn’t be checked', () => {
  it('says access couldn’t be checked rather than that Secrets can’t be listed', () => {
    const certificateHealth = { total: 0, healthy: 0, warning: 0, critical: 0, expired: 0, unread: true }
    const html = renderToStaticMarkup(<CertificatesCard onNavigate={() => {}} data={dashboard({ certificateHealth, resourceCounts: { accessUnchecked: ['secrets'] } as never })} />)
    expect(html).toContain('Access to Secrets couldn’t be checked here')
    expect(html).not.toContain('can’t be listed')
  })
})

describe('Rightsizing with unknown requests or unreported nodes', () => {
  const pools = { pools: [{ cpuUsageMillis: 1000 }], poolCount: 1, podsAllocatable: 0, unhealthy: 0 }
  const cpu = { usageMillis: 1000, requestsMillis: 5000, capacityMillis: 8000, usagePercent: 12, requestPercent: 62 }
  it('shows no idle figure', () => {
    for (const extra of [{ requestsUnavailable: true }, { requestsLoading: true }, { requestsFailed: true }, { usageUnreportedNodes: 1 }, { usageMissingNodes: 1 }]) {
      const html = renderToStaticMarkup(<RightsizingCard prometheus data={dashboard({ metrics: { usageAvailable: true, cpu, ...extra }, nodePools: pools } as never)} />)
      expect(html).not.toContain('requested but not in use')
    }
  })
})

describe('Vulnerabilities with nothing scanned', () => {
  it('says so instead of showing zeros', () => {
    const html = renderToStaticMarkup(<VulnerabilitiesCard row={{ imagesWithCritical: 0, fixableCriticalHigh: 0, certainty: 'unknown', onNavigate: () => {} }} />)
    expect(html).toContain('No reports yet')
    expect(html).not.toContain('No critical CVEs')
  })
})

describe('GitOps coverage', () => {
  const argo = [{ name: 'applications', group: 'argoproj.io' }] as never

  const profile = { kind: 'Profile', metadata: { uid: 'p', name: 'orchard', namespace: 'grove' } }
  const renderProfile = (counts: Record<string, number>, status = 'Active', withArgo = false, resource = profile) => {
    state.lists.profiles = {
      data: [resource],
      sveltos: { p: { state: status, worst: Object.keys(counts)[0], counts } },
    }
    const resources = [{ name: 'profiles', group: 'config.projectsveltos.io' }]
    if (withArgo) {
      resources.push({ name: 'applications', group: 'argoproj.io' })
      state.lists.applications = { data: [{ metadata: { name: 'fern' }, status: { sync: { status: 'Synced' }, health: { status: 'Healthy' } } }] }
    }
    return renderToStaticMarkup(<GitOpsCard namespaces={[]} apiResources={resources as never} onNavigate={() => {}} data={dashboard({})} />)
  }

  it('counts a delivered profile once across its targets', () => {
    const out = renderProfile({ Delivered: 3 })
    expect(out).toContain('GitOps · Sveltos')
    expect(out).toContain('1 profile</span> delivered.')
  })

  it.each([['Failed', false], ['In conflict', true], ['Blocked', false]] as const)('names the profile and its %s result', (reason, withArgo) => {
    const out = renderProfile({ [reason]: 1, Delivered: 2 }, 'Active', withArgo)
    expect(out).toContain('orchard')
    expect(out).toContain('1 needs attention')
    expect(out).toContain(reason)
    expect(out).toContain('1 of 3')
    if (withArgo) {
      expect(out).toContain('GitOps')
      expect(out).not.toContain('GitOps ·')
      expect(out).toContain('1/1')
      expect(out).toContain('Health')
      expect(out).toContain('Delivery')
      expect(out).toContain('0/1')
      expect(out).not.toContain('1/2')
    }
  })

  it.each([['Paused', 'Failed'], ['Active', 'Dry run failed']] as const)('shows the recorded problem once for %s', (state, reason) => {
    const resource = state === 'Active' ? { ...profile, spec: { syncMode: 'DryRun' } } : profile
    const out = renderProfile({ [reason]: 1, Delivered: 1 }, state, false, resource)
    expect(out).toContain(`${reason} · 1 of 2`)
    expect(out).not.toContain(`${reason} · ${reason}`)
  })

  it('distinguishes missing reports from denied reads', () => {
    const out = renderProfile({ 'Not reported': 1, Delivered: 1 })
    expect(out).toContain('1 not reported')
    expect(out).not.toContain('couldn’t be read')
    expect(out).toContain('0/1')
  })

  it('keeps the same two failures across list reorderings', () => {
    const resources = [{ name: 'profiles', group: 'config.projectsveltos.io' }]
    const data = ['willow', 'ash', 'elm'].map(name => ({ ...profile, metadata: { ...profile.metadata, uid: name, name } }))
    const sveltos = Object.fromEntries(data.map(({ metadata }) => [metadata.uid, { state: 'Active', worst: 'Failed', counts: { Failed: 1 } }]))
    for (const order of [data, [...data].reverse()]) {
      state.lists.profiles = { data: order, sveltos }
      const out = renderToStaticMarkup(<GitOpsCard namespaces={[]} apiResources={resources as never} onNavigate={() => {}} data={dashboard({})} />)
      expect(out).toContain('ash')
      expect(out).toContain('elm')
      expect(out).not.toContain('willow')
    }
  })

  it('explains neutral delivery states and ignores pause during deletion', () => {
    const resources = [{ name: 'profiles', group: 'config.projectsveltos.io' }]
    const card = () => renderToStaticMarkup(<GitOpsCard namespaces={[]} apiResources={resources as never} onNavigate={() => {}} data={dashboard({})} />)
    state.lists.profiles = {
      data: ['a', 'b', 'c', 'd'].map(uid => ({ kind: 'Profile', metadata: { uid, name: uid, deletionTimestamp: uid === 'd' ? '2025-01-02T00:00:00Z' : undefined } })),
      sveltos: {
        a: { state: 'Active', worst: 'Dry run', counts: { 'Dry run': 1 } },
        b: { state: 'Not reported', worst: '', counts: {} },
        c: { state: 'Paused', worst: 'Paused', counts: { Paused: 1 } },
        d: { state: 'Paused', worst: 'Paused', counts: { Paused: 1 } },
      },
    }
    expect(card()).toContain('1 dry run · 1 not reported · 1 paused · 1 terminating')
    state.lists.profiles.data = [profile]
    state.lists.profiles.sveltos = { p: { state: 'Not reported', worst: '', counts: {} } }
    expect(card()).toContain('1 not reported')
  })

  it('keeps paused delivery neutral', () => {
    const out = renderProfile({ 'Delivered earlier': 1 }, 'Paused')
    expect(out).toContain('1 paused')
    expect(out).not.toContain('needs attention')
    expect(out).toContain('0/1')
  })

  it('keeps a visible failure when another result is denied', () => {
    const out = renderProfile({ Failed: 1, 'No access': 1 })
    expect(out).toContain('≥1 need attention')
    expect(out).toContain('Failed')
    expect(out).toContain('some delivery results couldn’t be read')
  })

  it('ignores a missing or unchecked Sveltos controller when there are no profiles', () => {
    const resources = [{ name: 'profiles', group: 'config.projectsveltos.io' }, { name: 'applications', group: 'argoproj.io' }]
    const controller = (total: number, crashReason?: string) => ({ name: 'addon-controller', tool: 'sveltos', namespace: 'projectsveltos', ready: 0, total, status: crashReason ? 'crashing' : 'degraded', crashReason })
    const card = (gitopsControllers: object) => renderToStaticMarkup(<GitOpsCard namespaces={[]} apiResources={resources as never} onNavigate={() => {}} data={dashboard({ gitopsControllers } as never)} />)
    state.lists.applications = { data: [{ metadata: { name: 'fern' }, status: { sync: { status: 'Synced' }, health: { status: 'Healthy' } } }] }
    state.lists.profiles = { data: [] }
    expect(card({ status: 'degraded', controllers: [controller(0)] })).toContain('synced and healthy')
    expect(card({ status: 'unknown', controllers: [], uncheckedTools: ['sveltos'] })).toContain('synced and healthy')
    expect(card({ status: 'crashing', controllers: [controller(1, 'CrashLoopBackOff')] })).toContain('addon-controller CrashLoopBackOff')
    state.lists.profiles = { data: [profile], sveltos: { p: { state: 'Active', worst: 'Delivered', counts: { Delivered: 1 } } } }
    expect(card({ status: 'degraded', controllers: [controller(0)] })).toContain('addon-controller not running')
  })

  it('reports an unchecked controller beside another tool’s crash', () => {
    const resources = [{ name: 'profiles', group: 'config.projectsveltos.io' }, { name: 'applications', group: 'argoproj.io' }]
    state.lists.applications = { data: [{ metadata: { name: 'fern' }, status: { sync: { status: 'Synced' }, health: { status: 'Healthy' } } }] }
    state.lists.profiles = { data: [profile], sveltos: { p: { state: 'Active', worst: 'Delivered', counts: { Delivered: 1 } } } }
    const data = dashboard({ gitopsControllers: {
      status: 'degraded', uncheckedTools: ['sveltos'],
      controllers: [{ name: 'argocd-repo-server', tool: 'argocd', namespace: 'argocd', ready: 0, total: 1, status: 'crashing', crashReason: 'CrashLoopBackOff' }],
    } })
    const out = renderToStaticMarkup(<GitOpsCard namespaces={[]} apiResources={resources as never} onNavigate={() => {}} data={data} />)
    expect(out).toContain('argocd-repo-server CrashLoopBackOff')
    expect(out).toContain('controller health not checked')
    expect(out).not.toContain('projectsveltos')
  })

  it('withholds the all-clear when results are missing', () => {
    const out = renderProfile({ 'No access': 1, Delivered: 1 })
    expect(out).toContain('0/1')
    expect(out).toContain('some delivery results couldn’t be read')
  })

  it('does not call a partly read list synced and healthy', () => {
    state.lists.applications = {
      data: [{ metadata: { name: 'web' }, status: { sync: { status: 'Synced' }, health: { status: 'Healthy' } } }],
      coverage: { status: 'partial' },
    }
    const html = renderToStaticMarkup(<GitOpsCard namespaces={['a', 'b']} apiResources={argo} onNavigate={() => {}} data={dashboard({})} />)
    expect(html).toContain('some namespaces weren’t read')
    expect(html).not.toContain('synced and healthy')
  })

  it('does not claim namespaces were skipped when an older Radar reports no coverage', () => {
    state.lists.applications = {
      data: [{ metadata: { name: 'web' }, status: { sync: { status: 'Synced' }, health: { status: 'Healthy' } } }],
      coverage: { status: 'unknown' },
    }
    const html = renderToStaticMarkup(<GitOpsCard namespaces={[]} apiResources={argo} onNavigate={() => {}} data={dashboard({})} />)
    expect(html).not.toContain('weren’t read')
  })

  it('treats a list Radar’s collection narrowed as partial', () => {
    state.lists.applications = {
      data: [{ metadata: { name: 'web' }, status: { sync: { status: 'Synced' }, health: { status: 'Healthy' } } }],
      coverage: { status: 'complete', narrowedBy: ['namespace_collection'] } as never,
    }
    const html = renderToStaticMarkup(<GitOpsCard namespaces={[]} apiResources={argo} onNavigate={() => {}} data={dashboard({})} />)
    expect(html).not.toContain('synced and healthy')
  })

  it('finds Flux from HelmReleases alone', () => {
    state.lists.helmreleases = { data: [], coverage: { status: 'complete' } }
    const html = renderToStaticMarkup(
      <GitOpsCard namespaces={[]} apiResources={[{ name: 'helmreleases', group: 'helm.toolkit.fluxcd.io' }] as never} showWhenAbsent onNavigate={() => {}} data={dashboard({})} />,
    )
    expect(html).toContain('Flux')
    expect(html).not.toContain('No Argo CD or Flux')
  })
})

describe('Helm all-clear', () => {
  it('waits for the inventory, and says when it failed', () => {
    state.inventory = undefined
    expect(renderToStaticMarkup(<HelmCard namespaces={[]} onNavigate={() => {}} />)).not.toContain('All deployed')
    state.inventoryFailed = true
    const html = renderToStaticMarkup(<HelmCard namespaces={[]} onNavigate={() => {}} />)
    expect(html).not.toContain('All deployed')
    expect(html).toContain('Couldn')
  })

  it('counts an uninstalling release as mid-operation', () => {
    state.inventory = [{ name: 'web', namespace: 'a', chart: 'web', chartVersion: '1.0.0', status: 'uninstalling', updated: '2026-12-01T00:00:00Z' }]
    const html = renderToStaticMarkup(<HelmCard namespaces={[]} onNavigate={() => {}} />)
    expect(html).toContain('1 pending')
    expect(html).not.toContain('All deployed')
  })

  it('gives no all-clear when a refresh failed or a release is only kept in history', () => {
    state.inventory = [{ name: 'web', namespace: 'a', chart: 'web', chartVersion: '1.0.0', status: 'deployed', updated: '2026-12-01T00:00:00Z' }]
    state.inventoryFailed = true
    expect(renderToStaticMarkup(<HelmCard namespaces={[]} onNavigate={() => {}} />)).toContain('didn’t refresh')
    state.inventoryFailed = false
    state.inventory = [{ name: 'web', namespace: 'a', chart: 'web', chartVersion: '1.0.0', status: 'uninstalled', updated: '2026-12-01T00:00:00Z' }]
    const html = renderToStaticMarkup(<HelmCard namespaces={[]} onNavigate={() => {}} />)
    expect(html).not.toContain('All deployed')
    expect(html).toContain('1 uninstalled')
    expect(html).not.toContain('Partly checked')
  })

  it('gives no all-clear when a release’s workload health is unknown', () => {
    state.inventory = [{ name: 'web', namespace: 'a', chart: 'web', chartVersion: '1.0.0', status: 'deployed', resourceHealth: 'unknown', updated: '2026-12-01T00:00:00Z' }]
    const html = renderToStaticMarkup(<HelmCard namespaces={[]} onNavigate={() => {}} />)
    expect(html).not.toContain('All deployed')
    expect(html).toContain('workload health unknown for 1 release')
  })

  it('says when a release’s workload status wasn’t read', () => {
    state.inventory = [{ name: 'web', namespace: 'a', chart: 'web', chartVersion: '1.0.0', status: 'deployed', statusUnreadCount: 1, updated: '2026-12-01T00:00:00Z' }]
    const html = renderToStaticMarkup(<HelmCard namespaces={[]} onNavigate={() => {}} />)
    expect(html).toContain('live status wasn’t read')
  })
})

describe('Helm when both reads failed', () => {
  it('says it couldn’t check instead of disappearing', () => {
    state.inventory = undefined
    state.inventoryFailed = true
    const html = renderToStaticMarkup(<HelmCard namespaces={[]} onNavigate={() => {}} />)
    expect(html).toContain('Couldn&#x27;t check')
  })
})

describe('Helm overflow line', () => {
  it('counts every hidden release in its plural', () => {
    state.inventory = Array.from({ length: 52 }, (_, i) => ({ name: `r${i}`, namespace: 'a', chart: `r${i}`, chartVersion: '1.0.0', status: 'deployed', updated: '2026-12-01T00:00:00Z' }))
    const html = renderToStaticMarkup(<HelmCard namespaces={[]} onNavigate={() => {}} />)
    expect(html).toMatch(/\+\d+ more releases/)
    expect(html).not.toMatch(/\+\d+ more release</)
  })
})

describe('Helm verdict from the inventory alone', () => {
  it('says partly checked when no release is visible and some namespaces weren’t read', () => {
    state.inventory = []
    state.storageDenied = { count: 2, names: ['a', 'b'] }
    const html = renderToStaticMarkup(<HelmCard namespaces={[]} onNavigate={() => {}} />)
    expect(html).toContain('Partly checked')
    expect(html).not.toContain('All deployed')
  })

  it('says it couldn’t check when an empty list then fails to refresh', () => {
    state.inventory = []
    state.inventoryFailed = true
    expect(renderToStaticMarkup(<HelmCard namespaces={[]} onNavigate={() => {}} />)).toContain('Couldn')
  })

  it('says the list didn’t refresh even where some namespaces weren’t read', () => {
    state.inventory = [{ name: 'web', namespace: 'a', chart: 'web', chartVersion: '1.0.0', status: 'failed', updated: '2026-12-01T00:00:00Z' }]
    state.storageDenied = { count: 1, names: ['b'] }
    state.inventoryFailed = true
    expect(renderToStaticMarkup(<HelmCard namespaces={[]} onNavigate={() => {}} />)).toContain('didn’t refresh')
  })

  it('shows nothing for an empty cluster read in full', () => {
    state.inventory = []
    const html = renderToStaticMarkup(<HelmCard namespaces={[]} onNavigate={() => {}} />)
    expect(html).not.toContain('All deployed')
  })
})

describe('Helm card freshness', () => {
  it('keeps the inventory polling while Home shows it', () => {
    renderToStaticMarkup(<HelmCard namespaces={[]} onNavigate={() => {}} />)
    expect(state.helmPoll).toBe(true)
  })
})

describe('Rightsizing idle cores', () => {
  const metrics = { usageAvailable: true, cpu: { usageMillis: 1000, requestsMillis: 5000, capacityMillis: 8000, usagePercent: 12, requestPercent: 62 } }

  it('subtracts usage from requests only when the server shows both cover the cluster', () => {
    const html = renderToStaticMarkup(<RightsizingCard prometheus data={dashboard({ metrics, nodePools: { pools: [{ cpuUsageMillis: 1000 }], poolCount: 1, podsAllocatable: 0, unhealthy: 0 } } as never)} />)
    expect(html).toContain('4.0')
  })

  it('shows no figure when some nodes have no usage sample', () => {
    const html = renderToStaticMarkup(<RightsizingCard prometheus data={dashboard({ metrics, nodePools: { pools: [{ cpuUsageMillis: 1000 }, {}], poolCount: 2, podsAllocatable: 0, unhealthy: 0 } } as never)} />)
    expect(html).not.toContain('requested but not in use')
  })

  it('shows no figure from an older Radar, which omits the requests scope even when narrowed', () => {
    const html = renderToStaticMarkup(<RightsizingCard prometheus data={dashboard({ metrics } as never)} />)
    expect(html).not.toContain('requested but not in use')
  })
})
