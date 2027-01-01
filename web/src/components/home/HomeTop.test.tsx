// @vitest-environment jsdom
import { describe, expect, it, vi } from 'vitest'
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { renderToString } from 'react-dom/server'
import type { DashboardNodePool, DashboardResponse } from '../../api/client'
import { HomeTop, acceleratorSummaryNote } from './HomeTop'

const capacity = vi.hoisted(() => ({ data: undefined as unknown, isError: false, isPending: false }))
vi.mock('../../api/client', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../../api/client')>()),
  useCapacityOverview: () => ({ data: capacity.data, isError: capacity.isError, isPending: capacity.isPending }),
}))
const navigate = vi.hoisted(() => vi.fn())
vi.mock('../workspace/useWorkspaceNavigate', () => ({ useWorkspaceNavigate: () => navigate }))
vi.mock('./HomeAgentBlock', () => ({ HomeAgentBlock: () => null }))

function dashboard(overrides: Partial<DashboardResponse> = {}): DashboardResponse {
  return {
    cluster: { name: 'test', platform: 'eks', version: 'v1.35.0', connected: true },
    health: { healthy: 4, warning: 0, error: 0, warningEvents: 0 },
    resourceCounts: {
      pods: { total: 4, running: 4, pending: 0, failed: 0, succeeded: 0 },
      deployments: { total: 2, available: 2, unavailable: 0 },
      statefulSets: { total: 0, ready: 0, unready: 0 },
      daemonSets: { total: 0, ready: 0, unready: 0 },
      services: 0,
      ingresses: 0,
      nodes: { total: 2, ready: 2, notReady: 0, cordoned: 0 },
      namespaces: 3,
      jobs: { total: 0, active: 0, succeeded: 0, failed: 0 },
      cronJobs: { total: 0, active: 0, suspended: 0 },
      configMaps: 0,
      secrets: 0,
      pvcs: { total: 0, bound: 0, pending: 0, unbound: 0 },
    },
    metrics: {
      usageAvailable: true,
      cpu: { usageMillis: 2500, requestsMillis: 4000, capacityMillis: 8000, usagePercent: 31, requestPercent: 50 },
      memory: { usageMillis: 4096, requestsMillis: 8192, capacityMillis: 16384, usagePercent: 25, requestPercent: 50 },
    },
    metricsServerAvailable: true,
    nodeVersionSkew: null,
    ...overrides,
  } as DashboardResponse
}

function pool(overrides: Partial<DashboardNodePool>): DashboardNodePool {
  return {
    id: 'eks-nodegroup/default',
    name: 'default',
    instanceTypes: [],
    instanceTypeCount: 0,
    versions: [],
    karpenter: false,
    counts: { total: 2, ready: 2, notReady: 0, cordoned: 0, removing: 0, removingUnhealthy: 0 },
    pressure: 0,
    unhealthy: 0,
    cpuAllocatableMillis: 4000,
    memoryAllocatableMiB: 8192,
    ...overrides,
  }
}

function render(data: DashboardResponse, namespaces: string[] = [], capacityEnabled = true, capacitySyncing = false) {
  const html = renderToString(
    <HomeTop data={data} namespaces={namespaces} freshness={null} onNavigateToKind={() => {}} onNavigateToView={() => {}} capacityEnabled={capacityEnabled} capacitySyncing={capacitySyncing} />,
  )
  const host = document.createElement('div')
  host.innerHTML = html
  return host
}

const text = (host: HTMLElement) => host.textContent ?? ''

describe('HomeTop heading', () => {
  it('names the heading with the full context, which the middle cut hides from screen readers', () => {
    const name = 'gitlab-org/infra/platform/k8s-agents:production-eu-west-agent'
    const host = render(dashboard({ cluster: { name, kubeconfigCluster: 'gitlab_com', platform: 'kind', version: '', connected: true } }))
    expect(host.querySelector('h2')?.getAttribute('aria-label')).toBe(name)
  })
})

describe('HomeTop when nodes cannot be listed', () => {
  it('says so rather than claiming zero nodes, all ready', () => {
    const c = dashboard().resourceCounts
    const host = render(dashboard({ resourceCounts: { ...c, nodes: { total: 0, ready: 0, notReady: 0, cordoned: 0 }, restricted: ['nodes'] }, metrics: null }))
    expect(text(host)).toContain('CPU and memory by node pool aren’t shown: you don’t have permission to list Nodes.')
    expect(text(host)).not.toContain('all ready')
    expect(text(host)).not.toContain('CPU requested')
    expect(text(host)).not.toContain('metrics-server')
  })

  const restricted = (namespaceRequests: DashboardResponse['namespaceRequests']) => {
    const c = dashboard().resourceCounts
    return text(render(dashboard({ resourceCounts: { ...c, restricted: ['nodes'] }, metrics: null, namespaceRequests })))
  }
  const sums = { namespaces: 2, pods: 23, cpuRequestMillis: 1400, memoryRequestBytes: 16.5 * 2 ** 30, cpuLimitMillis: 22600, memoryLimitBytes: 29.2 * 2 ** 30, podsWithoutRequests: 0, podsWithoutLimits: 0 }

  it('shows what the Pods in the caller’s namespaces request instead', () => {
    const t = restricted({ ...sums, quota: { namespaces: 0, cpuHardMillis: 0, cpuUsedMillis: 0, memoryHardBytes: 0, memoryUsedBytes: 0 } })
    expect(t).toContain('1.4 cpu · 17 GiB requested by 23 Pods in your 2 namespaces')
    expect(t).toContain('limits 23 cpu · 29 GiB')
    expect(t).toContain('No ResourceQuota caps them')
    expect(t).not.toContain('request nothing')
    expect(t).not.toContain('no limit')
    expect(restricted({ ...sums, podsWithoutLimits: 1 })).toContain('limits 23 cpu · 29 GiB · 1 Pod has no limit')
  })

  it('marks floors, Pods without requests and quota use', () => {
    const t = restricted({ ...sums, partial: true, podsWithoutRequests: 3, podsWithoutLimits: 2, quota: { namespaces: 1, cpuHardMillis: 4000, cpuUsedMillis: 1000, memoryHardBytes: 0, memoryUsedBytes: 0 } })
    expect(t).toContain('≥1.4 cpu')
    expect(t).toContain('requested by ≥23 Pods')
    expect(t).toContain('limits ≥22 cpu · ≥29 GiB · 2 Pods have no limit')
    expect(t).toContain('3 Pods request nothing')
    expect(t).toContain('Quota: 1 of 4 cpu used in 1 of 2 namespaces')
  })

  it('reads one Pod in the singular, and no Pods as none', () => {
    expect(restricted({ ...sums, pods: 1, namespaces: 1, podsWithoutRequests: 1 })).toContain('requested by 1 Pod in your namespace')
    expect(restricted({ ...sums, pods: 1, namespaces: 1, podsWithoutRequests: 1 })).toContain('1 Pod requests nothing')
    expect(restricted({ ...sums, pods: 0, namespaces: 0 })).toContain('No running Pods in your namespaces.')
  })

  it('leaves quota out when it couldn’t be read everywhere', () => {
    const t = restricted(sums)
    expect(t).not.toContain('Quota')
    expect(t).not.toContain('ResourceQuota')
  })
})

describe('HomeTop node health', () => {
  it('counts each unhealthy node once, from the server', () => {
    const host = render(dashboard({
      nodePools: { pools: [pool({ counts: { total: 2, ready: 1, notReady: 1, cordoned: 0, removing: 0, removingUnhealthy: 0 }, pressure: 1, unhealthy: 1 })], poolCount: 1, podsAllocatable: 20, unhealthy: 1 },
    }))
    expect(text(host)).toContain('1 not healthy')
    expect(text(host)).not.toContain('2 not healthy')
  })

  it('keeps tiles for small pools and lets a narrow table show counts for larger ones', () => {
    const nodes = (n: number) => Array.from({ length: n }, (_, i) => ({ name: `n${i}`, bucket: 'ready' as const }))
    const host = render(dashboard({
      nodePools: {
        pools: [
          pool({ id: 'small', name: 'small', counts: { total: 3, ready: 3, notReady: 0, cordoned: 0, removing: 0, removingUnhealthy: 0 }, nodes: nodes(3) }),
          pool({ id: 'mid', name: 'mid', counts: { total: 6, ready: 6, notReady: 0, cordoned: 0, removing: 0, removingUnhealthy: 0 }, nodes: nodes(6) }),
        ],
        poolCount: 2, podsAllocatable: 90, unhealthy: 0,
      },
    }))
    const tileRows = [...host.querySelectorAll('div.items-center.gap-1')].filter((el) => el.children.length >= 3)
    expect(tileRows.map((el) => [el.children.length, el.classList.contains('hidden')])).toEqual([[3, false], [6, true]])
    expect(host.querySelector('span[class*="@[440px]/pools:hidden"]')?.textContent).toBe('6')
  })

  it('reads an unlabeled pool with empty lists', () => {
    expect(() => render(dashboard({ nodePools: { pools: [pool({ id: 'unpooled', name: 'unpooled' })], poolCount: 1, podsAllocatable: 20, unhealthy: 0 } }))).not.toThrow()
  })
})

describe('HomeTop requests', () => {
  it('names the namespaces the requests cover', () => {
    const m = dashboard().metrics!
    const host = render(dashboard({ metrics: { ...m, requestsNamespaces: { count: 1, names: ['istio-system'] } } }), ['istio-system'])
    expect(text(host)).toContain('requests in istio-system')
  })

  it('shows requests as unknown instead of 0% when no pods were read', () => {
    const m = dashboard().metrics!
    const host = render(dashboard({
      metrics: { ...m, cpu: { ...m.cpu!, requestsMillis: 0, requestPercent: 0 }, memory: { ...m.memory!, requestsMillis: 0, requestPercent: 0 }, requestsNamespaces: { count: 0, names: [] } },
    }), ['uncollected-ns'])
    expect(text(host)).toContain('no pods read in this scope')
    expect(text(host)).not.toMatch(/(?<!\d)0%/)
  })

  it('joins Capacity requests on the group ID, not the pool name', () => {
    capacity.data = {
      summary: { pendingPodCount: 0, actions: [] },
      coverage: { pods: {} },
      groups: [
        { id: 'karpenter-nodepool/default', name: 'default', nodeCount: 2, allocatable: { resources: { cpu: '4', memory: '8Gi' } }, scheduledRequests: { resources: { cpu: '3', memory: '2Gi' } } },
        { id: 'eks-nodegroup/default', name: 'default', nodeCount: 2, allocatable: { resources: { cpu: '4', memory: '8Gi' } }, scheduledRequests: { resources: { cpu: '1', memory: '2Gi' } } },
      ],
    }
    try {
      const host = render(dashboard({ nodePools: { pools: [pool({})], poolCount: 1, podsAllocatable: 20, unhealthy: 0 } }))
      expect(text(host)).toContain('25%')
      expect(text(host)).not.toContain('75%')
    } finally {
      capacity.data = undefined
    }
  })

  it('reads requests unknown when Capacity counts a different set of nodes in the pool', () => {
    capacity.data = {
      summary: { pendingPodCount: 0, actions: [] },
      coverage: { pods: {} },
      // A third node is linked to the pool by its NodeClaim before it carries the pool label.
      groups: [{ id: 'eks-nodegroup/default', name: 'default', nodeCount: 3, allocatable: { resources: { cpu: '6', memory: '12Gi' } }, scheduledRequests: { resources: { cpu: '3', memory: '6Gi' }, certainty: 'exact' } }],
    }
    try {
      const host = render(dashboard({ metrics: null, nodePools: { pools: [pool({})], poolCount: 1, podsAllocatable: 20, unhealthy: 0 } }))
      expect(text(host)).not.toContain('50%')
      expect(text(host)).not.toContain('3 / 6 cpu')
    } finally {
      capacity.data = undefined
    }
  })

  it('reads requests unknown when a pool swapped a node for another size', () => {
    capacity.data = {
      summary: { pendingPodCount: 0, actions: [] },
      coverage: { pods: {} },
      groups: [{ id: 'eks-nodegroup/default', name: 'default', nodeCount: 2, allocatable: { resources: { cpu: '6', memory: '8Gi' } }, scheduledRequests: { resources: { cpu: '3', memory: '4Gi' }, certainty: 'exact' } }],
    }
    try {
      const host = render(dashboard({ metrics: null, nodePools: { pools: [pool({})], poolCount: 1, podsAllocatable: 20, unhealthy: 0 } }))
      expect(text(host)).not.toContain('3 / 6 cpu')
    } finally {
      capacity.data = undefined
    }
  })

  it('keeps requests when Capacity’s CPU matches the pool after unit conversion', () => {
    capacity.data = {
      summary: { pendingPodCount: 0, actions: [] },
      coverage: { pods: {} },
      groups: [{ id: 'eks-nodegroup/default', name: 'default', nodeCount: 2, allocatable: { resources: { cpu: '11700m', memory: '8Gi' } }, scheduledRequests: { resources: { cpu: '1', memory: '2Gi' }, certainty: 'exact' } }],
    }
    try {
      const host = render(dashboard({ metrics: null, nodePools: { pools: [pool({ cpuAllocatableMillis: 11700 })], poolCount: 1, podsAllocatable: 20, unhealthy: 0 } }))
      expect(text(host)).toContain('1 / 12 cpu')
    } finally {
      capacity.data = undefined
    }
  })

  it('leaves the requests out when the pool’s memory differs from Capacity’s', () => {
    capacity.data = {
      summary: { pendingPodCount: 0, actions: [] },
      coverage: { pods: {} },
      groups: [{ id: 'eks-nodegroup/default', name: 'default', nodeCount: 2, allocatable: { resources: { cpu: '4', memory: '16Gi' } }, scheduledRequests: { resources: { cpu: '1', memory: '2Gi' }, certainty: 'exact' } }],
    }
    try {
      const host = render(dashboard({ metrics: null, nodePools: { pools: [pool({})], poolCount: 1, podsAllocatable: 20, unhealthy: 0 } }))
      expect(text(host)).not.toContain('1 / 4 cpu')
      expect(text(host)).not.toContain('2 / 16 GiB')
    } finally {
      capacity.data = undefined
    }
  })

  it('drops cached requests when the Capacity refresh failed', () => {
    capacity.data = {
      summary: { pendingPodCount: 0, actions: [] },
      coverage: { pods: {} },
      groups: [{ id: 'eks-nodegroup/default', name: 'default', nodeCount: 2, allocatable: { resources: { cpu: '4', memory: '8Gi' } }, scheduledRequests: { resources: { cpu: '1', memory: '2Gi' }, certainty: 'exact' } }],
    }
    capacity.isError = true
    try {
      const host = render(dashboard({ metrics: null, nodePools: { pools: [pool({})], poolCount: 1, podsAllocatable: 20, unhealthy: 0 } }))
      expect(text(host)).not.toContain('1 / 4 cpu')
    } finally {
      capacity.data = undefined
      capacity.isError = false
    }
  })

  describe('says why the pool rows have no requests', () => {
    const pools = () => dashboard({ metrics: null, nodePools: { pools: [pool({})], poolCount: 1, podsAllocatable: 20, unhealthy: 0 } })
    const group = (nodeCount: number) => ({ id: 'eks-nodegroup/default', name: 'default', nodeCount, allocatable: { resources: { cpu: '4', memory: '8Gi' } }, scheduledRequests: { resources: { cpu: '1', memory: '2Gi' }, certainty: 'exact' } })
    const cases: Array<[string, { data?: unknown; isError?: boolean; isPending?: boolean }, string]> = [
      ['while Capacity loads its first answer', { isPending: true }, 'Per-pool requests appear once Capacity finishes loading'],
      ['while Capacity is still syncing', { data: { state: 'syncing', summary: { pendingPodCount: 0, actions: [] }, coverage: { pods: {} }, groups: [] } }, 'Per-pool requests appear once Capacity finishes loading'],
      ['when the refresh failed', { data: { state: 'available', summary: { pendingPodCount: 0, actions: [] }, coverage: { pods: {} }, groups: [group(2)] }, isError: true }, 'Per-pool requests are unknown: Capacity’s last refresh failed'],
      ['when Capacity counts other nodes for now', { data: { state: 'available', summary: { pendingPodCount: 0, actions: [] }, coverage: { pods: {} }, groups: [group(3)] } }, 'Per-pool requests appear once Capacity catches up with recent node changes'],
      ['when Capacity can’t answer here', { data: { state: 'not_detected', summary: { pendingPodCount: 0, actions: [] }, coverage: { pods: {} }, groups: [] } }, 'Per-pool requests come from Capacity, which isn’t available here'],
    ]
    for (const [name, state, note] of cases) {
      it(name, () => {
        Object.assign(capacity, { data: undefined, isError: false, isPending: false }, state)
        try {
          expect(text(render(pools()))).toContain(note)
        } finally {
          Object.assign(capacity, { data: undefined, isError: false, isPending: false })
        }
      })
    }

    it('while Radar is still syncing Karpenter, before Capacity applies', () => {
      expect(text(render(pools(), [], false, true))).toContain('Per-pool requests appear once Capacity finishes loading')
    })
  })

  it('leaves a pool meter empty when Capacity did not observe its requests', () => {
    capacity.data = {
      summary: { pendingPodCount: 0, actions: [] },
      coverage: { pods: {} },
      groups: [{ id: 'eks-nodegroup/default', name: 'default', nodeCount: 2, allocatable: { resources: { cpu: '4', memory: '8Gi' } } }],
    }
    try {
      const host = render(dashboard({ metrics: null, nodePools: { pools: [pool({})], poolCount: 1, podsAllocatable: 20, unhealthy: 0 } }))
      expect(text(host)).not.toMatch(/(?<!\d)0%/)
    } finally {
      capacity.data = undefined
    }
  })

  it('totals the pools in their own scope when the picker narrows Home', () => {
    const group = { id: 'eks-nodegroup/default', name: 'default', nodeCount: 2, allocatable: { resources: { cpu: '4', memory: '8Gi' } }, scheduledRequests: { resources: { cpu: '1', memory: '2Gi' }, certainty: 'exact' } }
    capacity.data = { summary: { pendingPodCount: 0, actions: [], clusterScheduling: group }, coverage: { pods: {} }, groups: [group] }
    try {
      const m = dashboard().metrics!
      // The picked namespace requests half the cluster's capacity; the pools, and so their total, read 25%.
      const host = render(dashboard({ metrics: { ...m, requestsNamespaces: { count: 1, names: ['team-a'] } }, nodePools: { pools: [pool({})], poolCount: 1, podsAllocatable: 20, unhealthy: 0 } }), ['team-a'])
      expect(text(host)).toContain('requests in all namespaces')
      expect(text(host)).not.toContain('50%')
    } finally {
      capacity.data = undefined
    }
  })

  it('marks requests Capacity could only partly read as a lower bound', () => {
    const group = { id: 'eks-nodegroup/default', name: 'default', nodeCount: 2, allocatable: { resources: { cpu: '4', memory: '8Gi' } }, scheduledRequests: { resources: { cpu: '1', memory: '2Gi' }, certainty: 'lower_bound' } }
    capacity.data = { summary: { pendingPodCount: 0, actions: [], clusterScheduling: group }, coverage: { pods: {} }, groups: [group] }
    try {
      const host = render(dashboard({ nodePools: { pools: [pool({})], poolCount: 1, podsAllocatable: 20, unhealthy: 0 } }))
      expect(text(host)).toContain('≥25%')
    } finally {
      capacity.data = undefined
    }
  })

  it('ignores a cached Capacity answer once the host turns Capacity off', () => {
    capacity.data = { summary: { pendingPodCount: 3, actions: [] }, coverage: { pods: {} }, groups: [] }
    try {
      expect(text(render(dashboard(), [], false))).not.toContain('waiting for room')
      expect(text(render(dashboard()))).toContain('waiting for room')
    } finally {
      capacity.data = undefined
    }
  })

  it('notes GPUs when the cluster can allocate them', () => {
    capacity.data = {
      summary: { pendingPodCount: 0, actions: [], clusterScheduling: { allocatable: { resources: { 'nvidia.com/gpu': '8' }, certainty: 'exact' } } },
      coverage: { pods: {} },
      groups: [],
    }
    try {
      const host = render(dashboard({ metrics: { ...dashboard().metrics!, usageMissingNodes: 1 }, nodePools: { pools: [pool({})], poolCount: 1, podsAllocatable: 20, unhealthy: 0 } }))
      expect(text(host)).toContain('NVIDIA GPUs')
      // A fact about the pools isn't counted among the gaps in the data.
      expect(text(host)).toContain('2 gaps in this data')
    } finally {
      capacity.data = undefined
    }
  })
})

describe('HomeTop workloads Radar cannot list', () => {
  it('keeps a denied kind’s row, unknown rather than zero or hidden', () => {
    const c = dashboard().resourceCounts
    const host = render(dashboard({ resourceCounts: { ...c, deployments: { total: 0, available: 0, unavailable: 0 }, restricted: ['deployments'] } }))
    const row = [...host.querySelectorAll('div.col-span-4')].find((el) => el.textContent?.startsWith('Deployments'))
    expect(row?.textContent).toContain('—')
    expect(row?.textContent).toContain('can’t list')
  })

  it('marks Pods unknown when pods can’t be listed, since the health counts are zero then', () => {
    const c = dashboard().resourceCounts
    const host = render(dashboard({ health: { healthy: 0, warning: 0, error: 0, warningEvents: 0 }, resourceCounts: { ...c, restricted: ['pods'] } }))
    const row = [...host.querySelectorAll('div.col-span-4')].find((el) => el.textContent?.startsWith('Pods'))
    expect(row?.textContent).toContain('can’t list')
  })

  it('says so when every workload kind is denied', () => {
    const c = dashboard().resourceCounts
    const host = render(dashboard({
      health: { healthy: 0, warning: 0, error: 0, warningEvents: 0 },
      resourceCounts: { ...c, deployments: { total: 0, available: 0, unavailable: 0 }, restricted: ['pods', 'deployments', 'statefulsets', 'daemonsets', 'jobs'] },
    }))
    expect(text(host)).toContain('Workloads and pods can’t be listed here')
  })

  it('makes the kind name the row’s control, not a button wrapping the filtered links', () => {
    const host = render(dashboard({ health: { healthy: 3, warning: 1, error: 0, warningEvents: 0 } }))
    expect(host.querySelector('[role="button"]')).toBeNull()
    const pods = [...host.querySelectorAll('button')].find((b) => b.textContent === 'Pods')
    expect(pods).toBeTruthy()
    expect(pods?.querySelector('button')).toBeNull()
    expect(text(host)).toContain('1 degraded')
  })
})

describe('HomeTop node pressure', () => {
  const frame = (host: HTMLElement) => host.querySelector('div.rounded-xl')!.className
  const pools = (counts: Partial<DashboardNodePool['counts']>, pressure: number, unhealthy: number) => ({
    pools: [pool({ counts: { total: 2, ready: 2, notReady: 0, cordoned: 0, removing: 0, removingUnhealthy: 0, ...counts }, pressure, unhealthy })],
    poolCount: 1, podsAllocatable: 20, unhealthy,
  })

  it('reads pressure alone as a warning, not a red cluster', () => {
    const host = render(dashboard({ nodePools: pools({}, 1, 1) }))
    expect(text(host)).toContain('1 not healthy')
    expect(frame(host)).toContain('border-amber-500/40')
    expect(frame(host)).not.toContain('border-red-500')
    expect(host.innerHTML).not.toMatch(/text-red-600[^"]*">1 not healthy/)
  })

  it('turns red when a node is down', () => {
    const c = dashboard().resourceCounts
    const host = render(dashboard({ resourceCounts: { ...c, nodes: { total: 2, ready: 1, notReady: 1, cordoned: 0 } }, nodePools: pools({ ready: 1, notReady: 1 }, 0, 1) }))
    expect(frame(host)).toContain('border-red-500/45')
  })

  it('turns red when a node is being removed while unhealthy', () => {
    const c = dashboard().resourceCounts
    const host = render(dashboard({ resourceCounts: { ...c, nodes: { total: 2, ready: 1, notReady: 0, cordoned: 0, removing: 1, removingUnhealthy: 1 } }, nodePools: pools({ ready: 1, removing: 1, removingUnhealthy: 1 }, 0, 1) }))
    expect(frame(host)).toContain('border-red-500/45')
  })
})

describe('HomeTop while the Node informer loads', () => {
  it('shows a loading state, not zero nodes or an older-Radar note', () => {
    const c = dashboard().resourceCounts
    const host = render(dashboard({ partialData: ['Node'], metrics: null, nodePools: undefined, resourceCounts: { ...c, nodes: { total: 0, ready: 0, notReady: 0, cordoned: 0 } } }))
    expect(text(host)).toContain('Reading nodes…')
    expect(text(host)).not.toContain('all ready')
    expect(text(host)).not.toContain('No nodes')
    expect(text(host)).not.toContain('newer Radar')
    expect(text(host)).not.toContain('metrics-server')
  })
})

describe('HomeTop requests the caller can’t read', () => {
  it('reads requested as unknown, never 0%', () => {
    const m = dashboard().metrics!
    const host = render(dashboard({ metrics: { ...m, requestsUnavailable: true, cpu: { ...m.cpu!, requestsMillis: 0, requestPercent: 0 }, memory: { ...m.memory!, requestsMillis: 0, requestPercent: 0 } } }), [], false)
    expect(text(host)).not.toMatch(/(?<!\d)0%/)
    expect(text(host)).toContain('—')
    expect(text(host)).toContain('requests unknown')
  })
})

describe('HomeTop usage with nodes not reporting', () => {
  // Nodes that just joined report within a scrape or two; a note would come and go with ordinary churn.
  it('adds no note for nodes that just joined, and reads in use as a floor', () => {
    const m = dashboard().metrics!
    const host = render(dashboard({ metrics: { ...m, usageUnreportedNodes: 2 } }), [], false)
    expect(text(host)).not.toContain('just joined')
    expect(host.querySelector('span.border-dashed')).toBeNull()
  })
})

describe('HomeTop round 2 states', () => {
  it('decides every workload kind denied from the refused set, even with volume claims shown', () => {
    const c = dashboard().resourceCounts
    const host = render(dashboard({
      health: { healthy: 0, warning: 0, error: 0, warningEvents: 0 },
      resourceCounts: { ...c, deployments: { total: 0, available: 0, unavailable: 0 }, pvcs: { total: 2, bound: 2, pending: 0, unbound: 0 }, restricted: ['pods', 'deployments', 'statefulsets', 'daemonsets', 'jobs'] },
    }))
    expect(text(host)).toContain('Workloads and pods can’t be listed here')
    expect(text(host)).toContain('Volume claims')
    expect(text(host)).not.toContain('You can’t')
  })

  it('reads requests as loading while pods load, not as denied or 0%', () => {
    const m = dashboard().metrics!
    const host = render(dashboard({ metrics: { ...m, requestsLoading: true, cpu: { ...m.cpu!, requestsMillis: 0, requestPercent: 0 }, memory: { ...m.memory!, requestsMillis: 0, requestPercent: 0 } } }), [], false)
    expect(text(host)).toContain('reading pods…')
    expect(text(host)).not.toContain('can’t be listed')
    expect(text(host)).not.toMatch(/(?<!\d)0%/)
  })

  it('says the node read failed instead of loading or zero', () => {
    const c = dashboard().resourceCounts
    const host = render(dashboard({ nodesFailed: true, metrics: null, nodePools: undefined, resourceCounts: { ...c, nodes: { total: 0, ready: 0, notReady: 0, cordoned: 0 } } }))
    expect(text(host)).toContain('Radar couldn’t load nodes')
    expect(text(host)).not.toContain('Reading nodes')
    expect(text(host)).not.toContain('all ready')
  })

  it('leaves the running-pod count out when pods can’t be listed', () => {
    const c = dashboard().resourceCounts
    const host = render(dashboard({ metrics: null, resourceCounts: { ...c, restricted: ['pods'] }, nodePools: { pools: [pool({})], poolCount: 1, podsAllocatable: 20, unhealthy: 0 } }), [], false)
    expect(text(host)).toContain('20 pod slots')
    expect(text(host)).not.toContain('running pods')
  })
})

describe('HomeTop filter links', () => {
  it('wraps the filter links instead of clamping them, and links failing pods to the Failing filter', () => {
    const host = render(dashboard({ health: { healthy: 1, warning: 2, error: 3, warningEvents: 0 } }))
    const links = [...host.querySelectorAll('button[aria-label]')].filter((b) => b.getAttribute('aria-label')?.includes('show only these pods'))
    expect(links.map((b) => b.textContent)).toEqual(['2 degraded', '3 failing'])
    const container = links[0].closest('span.flex-wrap')
    expect(container).toBeTruthy()
    expect(container?.className).not.toContain('line-clamp')
  })
})

describe('HomeTop round 3', () => {
  it('reads pods counted in only some namespaces as a floor, and says so', () => {
    const c = dashboard().resourceCounts
    const host = render(dashboard({ resourceCounts: { ...c, podsPartial: true }, nodePools: { pools: [pool({})], poolCount: 1, podsAllocatable: 20, unhealthy: 0 } }), [], false)
    const row = [...host.querySelectorAll('div.col-span-4')].find((el) => el.textContent?.startsWith('Pods'))
    expect(row?.textContent).toContain('≥4')
    expect(row?.textContent).toContain('some namespaces’ pods weren’t counted')
    expect(text(host)).toContain('≥4 running pods')
  })

  it('marks in use as a floor for ready nodes with no sample, without claiming no in-use data', () => {
    const m = dashboard().metrics!
    const host = render(dashboard({ metricsServerAvailable: false, metrics: { ...m, usageMissingNodes: 1 } }), [], false)
    expect(text(host)).toContain('1 ready node has no metrics-server sample')
    expect(text(host)).not.toContain('No in-use data from metrics-server')
  })

  it('reads requests as unknown when the pod read failed', () => {
    const m = dashboard().metrics!
    const host = render(dashboard({ metrics: { ...m, requestsFailed: true, cpu: { ...m.cpu!, requestsMillis: 0, requestPercent: 0 }, memory: { ...m.memory!, requestsMillis: 0, requestPercent: 0 } } }), [], false)
    expect(text(host)).toContain('couldn’t load pods')
    expect(text(host)).not.toContain('reading pods')
    expect(text(host)).not.toMatch(/(?<!\d)0%/)
  })

  it('says access couldn’t be checked for a kind whose permission check errored', () => {
    const c = dashboard().resourceCounts
    const host = render(dashboard({ health: { healthy: 0, warning: 0, error: 0, warningEvents: 0 }, resourceCounts: { ...c, accessUnchecked: ['pods'] } }))
    const row = [...host.querySelectorAll('div.col-span-4')].find((el) => el.textContent?.startsWith('Pods'))
    expect(row?.textContent).toContain('couldn’t check access')
    expect(row?.textContent).not.toContain('can’t list')
  })

  it('keeps the Pods counted where access was checked, as a floor', () => {
    const c = dashboard().resourceCounts
    const host = render(dashboard({ resourceCounts: { ...c, pods: { ...c.pods, failed: 1 }, podsPartial: true, accessUnchecked: ['pods'] } }))
    const row = [...host.querySelectorAll('div.col-span-4')].find((el) => el.textContent?.startsWith('Pods'))
    expect(row?.textContent).not.toContain('couldn’t check access')
    expect(row?.textContent).toContain('≥4')
  })
})

describe('HomeTop pods still loading or failed to load', () => {
  const podsRow = (host: HTMLElement) => [...host.querySelectorAll('div.col-span-4')].find((el) => el.textContent?.startsWith('Pods'))
  const withSlots = { nodePools: { pools: [pool({})], poolCount: 1, podsAllocatable: 20, unhealthy: 0 } }

  it('reads pods as loading, with no exact count, while the Pod informer syncs', () => {
    const host = render(dashboard({ partialData: ['Pod'], ...withSlots }), [], false)
    expect(podsRow(host)?.textContent).toContain('reading pods…')
    expect(podsRow(host)?.textContent).not.toContain('4')
    expect(text(host)).not.toContain('running pods')
    expect(text(host)).toContain('20 pod slots')
  })

  it('reads pods as failed, with no exact count, when the Pods read failed', () => {
    const c = dashboard().resourceCounts
    const host = render(dashboard({ resourceCounts: { ...c, podsFailed: true }, ...withSlots }), [], false)
    expect(podsRow(host)?.textContent).toContain('couldn’t load pods')
    expect(podsRow(host)?.textContent).not.toContain('reading pods')
    expect(text(host)).not.toContain('running pods')
  })
})

describe('HomeTop pools past the table’s rows', () => {
  const group = (id: string, cpu: string, req: string, certainty = 'exact') => ({ id, name: id, nodeCount: 2, allocatable: { resources: { cpu, memory: '8Gi' } }, scheduledRequests: { resources: { cpu: req, memory: '4Gi' }, certainty } })
  const named = (name: string, more: Partial<DashboardNodePool> = {}) => pool({ id: name, name, ...more })
  const row = (host: HTMLElement, start: string) => [...host.querySelectorAll('div.col-span-4')].find((el) => el.textContent?.startsWith(start))

  it('sums the pools it doesn’t show into one row, unhealthy nodes coloured', () => {
    capacity.data = {
      summary: { pendingPodCount: 0, actions: [] },
      coverage: { pods: {} },
      groups: [group('a', '4', '4'), group('b', '4', '4'), group('c', '4', '1'), group('d', '4', '2'), group('e', '4', '3')],
    }
    try {
      const host = render(dashboard({
        nodePools: {
          pools: [named('a'), named('b'), named('c'), named('d', { counts: { total: 2, ready: 1, notReady: 0, cordoned: 0, removing: 0, removingUnhealthy: 0 }, pressure: 1, unhealthy: 1 }), named('e')],
          poolCount: 5, podsAllocatable: 50, unhealthy: 1,
        },
      }))
      expect(row(host, 'a')).toBeTruthy()
      expect(row(host, 'c')).toBeUndefined()
      const others = row(host, '3 more pools →')!
      expect(others).toBeTruthy()
      // c, d and e: 6 of 12 cores requested, 5 of their 6 nodes healthy.
      expect(others.textContent).toContain('50%')
      expect(others.textContent).toContain('6 / 12 cpu')
      expect(others.querySelector('span.text-amber-600')?.textContent).toBe('5')
      expect(others.textContent).toContain('5/6')
      expect(text(host)).toContain('All 5 pools →')
    } finally {
      capacity.data = undefined
    }
  })

  it('past the pools the server lists, takes the cluster total minus the pools shown', () => {
    capacity.data = {
      summary: { pendingPodCount: 0, actions: [], clusterScheduling: { allocatable: { resources: { cpu: '60', memory: '120Gi' } }, scheduledRequests: { resources: { cpu: '30', memory: '60Gi' }, certainty: 'exact' } } },
      coverage: { pods: {} },
      groups: Array.from({ length: 12 }, (_, i) => group(`p${i}`, '4', '2')),
    }
    try {
      const c = dashboard().resourceCounts
      const host = render(dashboard({
        resourceCounts: { ...c, nodes: { total: 40, ready: 40, notReady: 0, cordoned: 0 } },
        nodePools: { pools: Array.from({ length: 12 }, (_, i) => named(`p${i}`)), poolCount: 15, podsAllocatable: 400, unhealthy: 0 },
      }))
      const others = row(host, '13 more pools →')!
      // 60 − 8 cores allocatable, 30 − 4 requested, 40 − 4 nodes.
      expect(others.textContent).toContain('26 / 52 cpu')
      expect(others.textContent).toContain('50%')
      expect(others.textContent).toContain('36')
    } finally {
      capacity.data = undefined
    }
  })

  it('reads the rest’s requests as unknown when the total is only a lower bound', () => {
    capacity.data = {
      summary: { pendingPodCount: 0, actions: [], clusterScheduling: { allocatable: { resources: { cpu: '60', memory: '120Gi' } }, scheduledRequests: { resources: { cpu: '30', memory: '60Gi' }, certainty: 'lower_bound' } } },
      coverage: { pods: {} },
      groups: Array.from({ length: 12 }, (_, i) => group(`p${i}`, '4', '2')),
    }
    try {
      const host = render(dashboard({ nodePools: { pools: Array.from({ length: 12 }, (_, i) => named(`p${i}`)), poolCount: 15, podsAllocatable: 400, unhealthy: 0 } }))
      const others = row(host, '13 more pools →')!
      expect(others.textContent).not.toMatch(/\d%/)
      expect(others.textContent).toContain('—')
    } finally {
      capacity.data = undefined
    }
  })

  it('shows every pool, and no sum row, when they fit', () => {
    const host = render(dashboard({ nodePools: { pools: [named('a'), named('b'), named('c')], poolCount: 3, podsAllocatable: 30, unhealthy: 0 } }))
    expect(row(host, 'c')).toBeTruthy()
    expect(text(host)).not.toContain('more pools')
    expect(text(host)).toContain('All nodes →')
  })
})

describe('HomeTop pool names', () => {
  it('open the node list on the pool’s label, and stay text without one', () => {
    ;(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true
    const host = document.createElement('div')
    const root = createRoot(host)
    const pools = [
      pool({ id: 'a', name: 'general', labelSelector: 'karpenter.sh/nodepool=general' }),
      pool({ id: 'b', name: 'etcd+worker' }),
    ]
    act(() => root.render(
      <HomeTop data={dashboard({ nodePools: { pools, poolCount: 2, podsAllocatable: 20, unhealthy: 0 } })} namespaces={[]} freshness={null} onNavigateToKind={() => {}} onNavigateToView={() => {}} />,
    ))
    try {
      const button = (name: string) => [...host.querySelectorAll('button')].find((el) => el.textContent === name)
      act(() => button('general')!.click())
      expect(navigate).toHaveBeenCalledExactlyOnceWith('/resources/nodes?labels=karpenter.sh%2Fnodepool%3Dgeneral')
      expect(text(host)).toContain('etcd+worker')
      expect(button('etcd+worker')).toBeUndefined()
    } finally {
      act(() => root.unmount())
    }
  })
})

describe('HomeTop data gaps', () => {
  it('collapses several notes into one focusable chip that carries each note', () => {
    const m = dashboard().metrics!
    const host = render(dashboard({ metrics: { ...m, usageMissingNodes: 1 }, nodePools: { pools: [pool({})], poolCount: 1, podsAllocatable: 20, unhealthy: 0 } }), [], false)
    const chip = [...host.querySelectorAll('span[tabindex="0"]')].find((el) => el.textContent === '2 gaps in this data')
    expect(chip).toBeTruthy()
    expect(chip?.getAttribute('aria-label')).toContain('1 ready node has no metrics-server sample')
    expect(chip?.getAttribute('aria-label')).toContain('Per-pool requests come from Capacity')
  })

  it('says how to get usage when metrics-server is missing', () => {
    const m = dashboard().metrics!
    const host = render(dashboard({ metricsServerAvailable: false, metrics: { ...m, usageAvailable: false } }), [], false)
    const chip = host.querySelector('span.border-dashed[tabindex="0"]')
    expect(chip?.textContent).toContain('No in-use data from metrics-server')
    expect(chip?.textContent).toContain('kubectl apply -f https://github.com/kubernetes-sigs/metrics-server')
  })

  it('shows a single note in full, with no tooltip repeating it', () => {
    const m = dashboard().metrics!
    const host = render(dashboard({ metrics: { ...m, usageMissingNodes: 1 } }), [], false)
    expect(text(host)).toContain('1 ready node has no metrics-server sample')
    expect(host.querySelector('span.border-dashed[tabindex]')).toBeNull()
  })
})

describe('HomeTop layout', () => {
  it('keeps Workloads statuses on one line only where the split gives Workloads the room', () => {
    const host = render(dashboard())
    const cls = (needle: string) => [...host.querySelectorAll('div')].map((el) => el.className).filter((c) => typeof c === 'string' && c.includes(needle))
    // The status column stops wrapping at the same width that narrows Workloads, never below it.
    expect(cls('@[1150px]:grid-cols-[minmax(0,1.9fr)_minmax(0,1fr)]')).toHaveLength(1)
    const workloads = cls('grid-cols-[max-content_minmax(40px,0.7fr)_auto_minmax(6rem,1.6fr)]')
    expect(workloads).toHaveLength(1)
    expect(workloads[0]).toContain('@[1150px]:grid-cols-[max-content_minmax(40px,36rem)_auto_minmax(6rem,max-content)]')
  })
})

describe('HomeTop round 3', () => {
  const row = (host: HTMLElement, label: string) => [...host.querySelectorAll('div.col-span-4')].find((el) => el.textContent?.startsWith(label))

  it('reads a workload kind still syncing as loading, not as none', () => {
    const c = dashboard().resourceCounts
    const host = render(dashboard({ partialData: ['StatefulSet'], resourceCounts: { ...c, statefulSets: { total: 0, ready: 0, unready: 0 } } }), [], false)
    expect(row(host, 'StatefulSets')?.textContent).toContain('reading…')
  })

  it('shows a Jobs row reading while Jobs still sync', () => {
    const c = dashboard().resourceCounts
    const host = render(dashboard({ partialData: ['Job'], resourceCounts: { ...c, jobs: { total: 0, active: 0, succeeded: 0, failed: 0 } } }), [], false)
    expect(row(host, 'Jobs')?.textContent).toContain('reading…')
  })

  it('reads pool requests unknown when Capacity couldn’t observe the pods, and 0% for an empty pool', () => {
    const group = (scheduledRequests: unknown) => ({ id: 'eks-nodegroup/default', name: 'default', nodeCount: 2, allocatable: { resources: { cpu: '4', memory: '8Gi' } }, scheduledRequests })
    capacity.data = { summary: { pendingPodCount: 0, actions: [] }, coverage: { pods: {} }, groups: [group({ certainty: 'unknown', resources: {} })] }
    try {
      let host = render(dashboard({ nodePools: { pools: [pool({})], poolCount: 1, podsAllocatable: 20, unhealthy: 0 } }))
      expect(text(host)).not.toMatch(/(?<!\d)0%/)
      capacity.data = { summary: { pendingPodCount: 0, actions: [] }, coverage: { pods: {} }, groups: [group({ certainty: 'exact', resources: {} })] }
      host = render(dashboard({ nodePools: { pools: [pool({})], poolCount: 1, podsAllocatable: 20, unhealthy: 0 } }))
      expect(text(host)).toMatch(/(?<!\d)0%/)
    } finally {
      capacity.data = undefined
    }
  })

  it('says zero nodes without calling them all ready', () => {
    const c = dashboard().resourceCounts
    const host = render(dashboard({ resourceCounts: { ...c, nodes: { ...c.nodes, total: 0, ready: 0 } } }), [], false)
    expect(text(host)).not.toContain('all ready')
  })
})

describe('the accelerator note', () => {
  const e = (key: string, isGpu = true) => ({ key, isGpu })
  it('names one kind of GPU, with the resource names on hover', () => {
    expect(acceleratorSummaryNote([e('nvidia.com/gpu')], 'exact')).toEqual({ text: 'NVIDIA GPUs', detail: 'nvidia.com/gpu' })
    expect(acceleratorSummaryNote([e('amd.com/gpu')], 'exact')?.text).toBe('AMD GPUs')
    expect(acceleratorSummaryNote([e('nvidia.com/mig-1g.5gb'), e('nvidia.com/mig-2g.10gb')], 'exact')?.text).toBe('MIG GPUs')
    expect(acceleratorSummaryNote([e('nvidia.com/gpu.shared')], 'exact')?.text).toBe('Shared GPUs')
    expect(acceleratorSummaryNote([e('google.com/tpu', false)], 'exact')?.text).toBe('TPU accelerators')
  })
  it('counts types when there are several, as a lower bound when Nodes went unread', () => {
    expect(acceleratorSummaryNote([e('nvidia.com/gpu'), e('nvidia.com/mig-1g.5gb')], 'exact')).toEqual({ text: '2 GPU types', detail: 'nvidia.com/gpu, nvidia.com/mig-1g.5gb' })
    expect(acceleratorSummaryNote([e('nvidia.com/gpu'), e('google.com/tpu', false)], 'exact')?.text).toBe('2 accelerator types')
    const partial = acceleratorSummaryNote([e('nvidia.com/gpu'), e('nvidia.com/mig-1g.5gb')], 'lowerBound')
    expect(partial?.text).toBe('≥ 2 GPU types')
    expect(partial?.detail).toContain('may be other types')
    // A single name never gets the ≥; its hover says other types may exist.
    const one = acceleratorSummaryNote([e('nvidia.com/gpu')], 'lowerBound')
    expect(one?.text).toBe('NVIDIA GPUs')
    expect(one?.detail).toContain('may be other types')
  })
  it('says nothing when there are no accelerators', () => {
    expect(acceleratorSummaryNote([], 'exact')).toBeUndefined()
  })
})

describe('node capacity Radar doesn’t collect', () => {
  it('says the gap is Radar’s, not the caller’s', () => {
    const d = dashboard({ resourceCounts: { ...dashboard().resourceCounts, restricted: ['nodes'] }, nodesUncollected: true, namespaceRequests: { namespaces: 1, pods: 2, cpuRequestMillis: 500, memoryRequestBytes: 0, cpuLimitMillis: 0, memoryLimitBytes: 0, podsWithoutRequests: 0, podsWithoutLimits: 0 } } as Partial<DashboardResponse>)
    const out = render(d).textContent ?? ''
    expect(out).toContain('Radar doesn’t collect Nodes here')
    expect(out).not.toContain('permission to list Nodes')
  })
})
