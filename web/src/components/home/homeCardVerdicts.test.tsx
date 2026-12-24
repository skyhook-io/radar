// @vitest-environment jsdom
import { renderToStaticMarkup } from 'react-dom/server'
import { afterEach, describe, expect, it, vi } from 'vitest'
import type { DashboardResponse } from '../../api/client'

const state = vi.hoisted(() => ({
  inventory: [] as unknown[] | undefined,
  inventoryFailed: false,
  storageDenied: undefined as { count: number; names?: string[] } | undefined,
  helmPoll: undefined as boolean | undefined,
  profilesUnread: false,
  profiles: undefined as { items: unknown[]; total: number } | undefined,
  lists: {} as Record<string, { data?: unknown[]; coverage?: { status: string }; isError?: boolean }>,
}))
vi.mock('../../api/client', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../../api/client')>()),
  useHelmInventory: (_ns: string[], options?: { poll?: boolean }) => { state.helmPoll = options?.poll; return { data: state.inventory ? { releases: state.inventory, observed: [], storageDenied: state.storageDenied } : undefined, isError: state.inventoryFailed } },
  useResources: (kind: string) => state.lists[kind] ?? { data: undefined },
}))
vi.mock('../../api/sveltos', () => ({ useSveltosOverview: () => ({ data: state.profiles && { profiles: state.profiles }, isError: state.profilesUnread }) }))
vi.mock('react-router-dom', async (importOriginal) => ({
  ...(await importOriginal<typeof import('react-router-dom')>()),
  useLocation: () => ({ search: '' }),
}))
vi.mock('../workspace/useWorkspaceNavigate', () => ({ useWorkspaceNavigate: () => () => {} }))

const { CertificatesCard, ChecksCard, GitOpsCard, HelmCard, RightsizingCard, RolloutsCard, VulnerabilitiesCard } = await import('./homeStatusCards')

afterEach(() => {
  state.profiles = undefined
  state.profilesUnread = false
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

  it('gives no all-clear when some inputs were not read', () => {
    const html = renderToStaticMarkup(<ChecksCard onNavigate={() => {}} data={dashboard({ audit: { passing: 40, warning: 0, danger: 0, categories: {}, missingInputs: ['pods'] } })} />)
    expect(html).toContain('Partly checked')
    expect(html).not.toContain('All passing')
  })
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

it('counts Sveltos profiles and names their failed delivery on Home', () => {
  state.profiles = { total: 3, items: [{
    kind: 'ClusterProfile', name: 'podinfo', namespace: '',
    delivery: { bucket: 'failed', counts: { total: 2, failed: 1 }, reason: 'Chart version 9.0 was not found' },
  }] }
  const html = renderToStaticMarkup(<GitOpsCard namespaces={[]} apiResources={[{ name: 'clusterprofiles', group: 'config.projectsveltos.io' }] as never}
    showWhenAbsent onNavigate={() => {}} data={dashboard({})} />)
  expect(html).toContain('3 Sveltos profiles')
  expect(html).toContain('podinfo')
  expect(html).toContain('Chart version 9.0 was not found')
})

it('shows delivery, empty, and unavailable verdicts on Sveltos-only Home cards', () => {
  const render = () => renderToStaticMarkup(<GitOpsCard namespaces={[]}
    apiResources={[{ name: 'clusterprofiles', group: 'config.projectsveltos.io' }] as never}
    onNavigate={() => {}} data={dashboard({})} />)
  state.profiles = { total: 1, items: [{
    kind: 'ClusterProfile', name: 'podinfo', namespace: '',
    delivery: { bucket: 'delivered', certainty: 'exact', counts: { total: 1, delivered: 1 } },
  }] }
  expect(render()).toContain('All observed Sveltos profiles delivered.')
  state.profiles = { total: 0, items: [] }
  expect(render()).toContain('No Sveltos profiles in this scope.')
  state.profiles = undefined
  state.profilesUnread = true
  expect(render()).toContain('Delivery status is unavailable.')
})

it('preserves Argo CD empty and partial states when Sveltos is also installed', () => {
  const render = () => renderToStaticMarkup(<GitOpsCard namespaces={['fleet']}
    apiResources={[
      { name: 'applications', group: 'argoproj.io' },
      { name: 'clusterprofiles', group: 'config.projectsveltos.io' },
    ] as never} onNavigate={() => {}} data={dashboard({})} />)
  state.profiles = { total: 0, items: [] }
  state.lists.applications = { data: [] }
  expect(render()).toContain('No Argo CD applications in the picked namespaces.')
  state.profilesUnread = true
  state.lists.applications = { data: [], isError: true }
  expect(render()).toContain('Sveltos profiles couldn’t be read')
  expect(render()).toContain('Argo CD didn’t refresh')
})
