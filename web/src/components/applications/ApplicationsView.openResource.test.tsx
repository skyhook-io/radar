// @vitest-environment jsdom
import { act, useEffect } from 'react'
import { createRoot } from 'react-dom/client'
import { MemoryRouter, useLocation, useNavigationType } from 'react-router-dom'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { ToastProvider, workloadKey, type AppHistory, type AppRow, type AppWorkload, type FeatureCapabilities, type SelectedResource } from '@skyhook-io/k8s-ui'
import { radarFeatureSupport, type RadarFeature } from '../../api/radarFeatures'
import { ApplicationsView } from './ApplicationsView'

let apps: AppRow[] = []
const idle = { data: undefined, isLoading: false, isFetching: false, isPending: false, isSuccess: false, isError: false, error: null }
let history: Omit<typeof idle, 'data'> & { data?: AppHistory }
let timelineMode: 'local' | 'retained' = 'local'
let capabilities: { features?: FeatureCapabilities } | undefined = { features: { workloadSource: true, runningCodeHistory: true } }
const historyReads: Array<{ kind: string; name: string }> = []
let workloadHistory: unknown = undefined
let timelineEvents: unknown[] = []
let workloadSourceHandler: ((targets: Array<{ kind: string; group?: string; namespace: string; name: string }>) => Map<string, unknown> | null) | null = null

vi.mock('../../api/client', () => ({
  useApplications: () => ({ ...idle, data: { applications: apps }, isSuccess: true, dataUpdatedAt: 0, refetch: () => {} }),
  useApplicationHistory: () => history,
  useGitOpsTree: () => idle,
  useHelmRelease: () => idle,
  useIssues: () => idle,
  useRadarFeature: (feature: RadarFeature) => ({ support: radarFeatureSupport(feature, capabilities, undefined) }),
  useWorkloadHistory: (kind: string, _ns: string, name: string, _group?: string, enabled?: boolean) => {
    if (enabled) historyReads.push({ kind, name })
    return { ...idle, data: enabled ? workloadHistory : undefined, isSuccess: Boolean(enabled && workloadHistory !== undefined) }
  },
  useTopology: () => idle,
}))
vi.mock('../../api/workloadSource', () => ({
  supportsWorkloadSource: () => true,
  useWorkloadSources: (targets: Array<{ kind: string; group?: string; namespace: string; name: string }>) =>
    workloadSourceHandler ? workloadSourceHandler(targets) : null,
  WORKLOAD_SOURCES_MAX: 24,
  workloadSourceTargetKey: (t: { kind: string; group?: string; namespace: string; name: string }) =>
    `${(t.group ?? '').toLowerCase()}/${t.kind.toLowerCase()}/${t.namespace}/${t.name}`,
}))
vi.mock('../../context/ConnectionContext', () => ({ useConnection: () => ({ connection: { state: 'connected', context: 'test' } }) }))
vi.mock('../../context/TimelineSource', () => ({
  useTimelineSource: () => ({ capabilities: { mode: timelineMode }, useEvents: () => ({ data: timelineEvents, isLoading: false, isError: false }) }),
}))
// The workload view's own content is out of scope here: the stub stands in for
// any resource the user clicks inside it (a config chip or a topology node).
vi.mock('../workload/WorkloadView', () => ({
  WorkloadView: ({ name, onNavigateToResource }: { name: string; onNavigateToResource: (r: SelectedResource) => void }) => (
    <div data-testid="workload-view" data-name={name}>
      <button data-testid="open-cm" onClick={() => onNavigateToResource({ kind: 'ConfigMap', namespace: 'shop', name: 'web-config' })} />
      <button data-testid="open-ing" onClick={() => onNavigateToResource({ kind: 'Ingress', namespace: 'shop', name: 'web', group: 'networking.k8s.io' })} />
    </div>
  ),
}))
vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)

function deployment(name: string): AppWorkload {
  return { kind: 'Deployment', group: 'apps', namespace: 'shop', name, health: 'healthy', ready: 1, desired: 1, restarts: 0 }
}

function app(key: string, workloadNames: string[]): AppRow {
  return { key, name: key.split('/').pop() ?? key, namespace: 'shop', health: 'healthy', workloads: workloadNames.map(deployment) }
}

let root: ReturnType<typeof createRoot>
let container: HTMLDivElement
let client: QueryClient
let location = ''
let navigationType: ReturnType<typeof useNavigationType>

function LocationProbe() {
  const loc = useLocation()
  const action = useNavigationType()
  useEffect(() => {
    location = `${loc.pathname}${loc.search}`
    navigationType = action
  }, [loc, action])
  return null
}

beforeEach(() => {
  history = idle
  timelineMode = 'local'
  capabilities = { features: { workloadSource: true, runningCodeHistory: true } }
  historyReads.length = 0
  workloadHistory = undefined
  timelineEvents = []
  workloadSourceHandler = null
  vi.stubGlobal('matchMedia', () => ({ matches: false, addEventListener: () => {}, removeEventListener: () => {} }))
  container = document.createElement('div')
  document.body.appendChild(container)
  root = createRoot(container)
  client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
})

afterEach(async () => {
  await act(async () => root.unmount())
  container.remove()
  client.clear()
  vi.unstubAllGlobals()
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
})

async function renderAt(url: string, onOpenResource = vi.fn()) {
  await act(async () => {
    root.render(
      <QueryClientProvider client={client}>
        <ToastProvider>
          <MemoryRouter initialEntries={[url]}>
            <ApplicationsView namespaces={[]} onOpenResource={onOpenResource} />
            <LocationProbe />
          </MemoryRouter>
        </ToastProvider>
      </QueryClientProvider>,
    )
  })
  await act(async () => { await new Promise((resolve) => setTimeout(resolve, 0)) })
  return onOpenResource
}

async function click(testId: string) {
  const button = container.querySelector(`[data-testid="${testId}"]`)
  if (!(button instanceof HTMLElement)) throw new Error(`no ${testId} in the workload view`)
  await act(async () => button.click())
}

it('opens a ConfigMap clicked in a single-workload app on its resource page', async () => {
  apps = [app('shop/Deployment/web', ['web'])]
  await renderAt('/applications?app=shop%2FDeployment%2Fweb&tab=topology')
  await click('open-cm')
  const url = new URL(location, 'http://radar.invalid')
  expect(url.pathname).toBe('/resources/configmaps')
  expect(url.searchParams.get('resource')).toBe('shop/web-config')
})

it('keeps the API group, namespace filter and open investigation when opening an Ingress from a single-workload app', async () => {
  apps = [app('shop/Deployment/web', ['web'])]
  await renderAt('/applications?app=shop%2FDeployment%2Fweb&namespaces=shop&ai-run=run-1')
  await click('open-ing')
  const url = new URL(location, 'http://radar.invalid')
  expect(url.pathname).toBe('/resources/ingresses')
  expect(url.searchParams.get('resource')).toBe('shop/web')
  expect(url.searchParams.get('apiGroup')).toBe('networking.k8s.io')
  expect(url.searchParams.get('namespaces')).toBe('shop')
  expect(url.searchParams.get('ai-run')).toBe('run-1')
})

it.each(['initial fetch', 'background refresh'])('keeps a single-workload Deploys link during %s', async (phase) => {
  apps = [app('shop/Deployment/web', ['web'])]
  const initial = phase === 'initial fetch'
  history = { ...idle, isFetching: true, isLoading: initial, isPending: initial, isSuccess: !initial, data: initial ? undefined : { appKey: apps[0].key } }
  const url = '/applications?app=shop%2FDeployment%2Fweb&view=deploys&namespaces=shop'
  await renderAt(url)
  expect(new URLSearchParams(location.split('?')[1]).get('view')).toBe('deploys')
  expect(container.querySelector('[data-testid="workload-view"]')).toBeNull()

  history = { ...idle, isSuccess: true, data: { appKey: apps[0].key, sourceRef: { type: 'helm', kind: 'HelmRelease', namespace: 'shop', name: 'web' } } }
  await renderAt(url)
  const params = new URLSearchParams(location.split('?')[1])
  expect(params.get('view')).toBeNull()
  expect(params.get('tab')).toBe('deploys')
  expect(params.get('workload')).toBe(workloadKey(deployment('web')))
  expect(params.get('namespaces')).toBe('shop')
  expect(container.querySelector('[data-testid="workload-view"]')).not.toBeNull()
})

it('keeps app Deploys after clearing a stale workload, and drops Deploys from a valid child workload', async () => {
  apps = [{ ...app('shop/web', ['web', 'worker']), sourceRef: { type: 'helm', kind: 'HelmRelease', namespace: 'shop', name: 'web' } }]
  await renderAt('/applications?app=shop%2Fweb&view=&tab=deploys&workload=stale')
  let params = new URLSearchParams(location.split('?')[1])
  expect(params.get('workload')).toBeNull()
  expect(params.get('tab')).toBeNull()
  expect(params.get('view')).toBe('deploys')
  expect(container.textContent).toContain('Recorded deliveries')

  await act(async () => root.unmount())
  root = createRoot(container)
  const child = workloadKey(deployment('worker'))
  await renderAt(`/applications?app=shop%2Fweb&view=deploys&workload=${encodeURIComponent(child)}`)
  params = new URLSearchParams(location.split('?')[1])
  expect(params.get('workload')).toBe(child)
  expect(params.get('view')).toBeNull()
  expect(container.textContent).not.toContain('Recorded deliveries')
})

it('replaces a tab-only Deploys link with the app view once the source is known', async () => {
  apps = [app('shop/web', ['web', 'worker'])]
  const url = '/applications?app=shop%2Fweb&tab=deploys&namespaces=shop'
  history = { ...idle, isFetching: true, isPending: true, isLoading: true }
  await renderAt(url)
  expect(location).toBe(url)
  expect(container.querySelector('[role="tab"][aria-selected="true"]')).toBeNull()

  history = { ...idle, isSuccess: true, data: {
    appKey: apps[0].key,
    sourceRef: { type: 'helm', kind: 'HelmRelease', namespace: 'shop', name: 'web' },
  } }
  await renderAt(url)
  const params = new URLSearchParams(location.split('?')[1])
  expect(params.get('view')).toBe('deploys')
  expect(params.has('tab')).toBe(false)
  expect(params.get('namespaces')).toBe('shop')
  expect(navigationType).toBe('REPLACE')
  expect(container.querySelector('[role="tab"][aria-selected="true"]')?.textContent).toBe('Deploys')
  expect(container.textContent).toContain('Recorded deliveries')
})

it.each([false, true])('resolves a group-less Deploys workload link (ambiguous: %s)', async (ambiguous) => {
  const rollout = { ...deployment('api'), kind: 'Rollout', group: 'argoproj.io' }
  apps = [{
    ...app('shop/web', []),
    workloads: [rollout, ambiguous ? { ...rollout, group: 'example.io' } : deployment('worker')],
    sourceRef: { type: 'helm', kind: 'HelmRelease', namespace: 'shop', name: 'web' },
  }]
  const child = 'Rollout/shop/api'
  await renderAt(`/applications?app=shop%2Fweb&tab=deploys&workload=${encodeURIComponent(child)}`)
  const params = new URLSearchParams(location.split('?')[1])
  expect(params.has('tab')).toBe(false)
  expect(params.get('workload')).toBe(ambiguous ? null : child)
  expect(params.get('view')).toBe(ambiguous ? 'deploys' : null)
  expect(container.querySelector('[data-testid="workload-view"]')?.getAttribute('data-name')).toBe(ambiguous ? undefined : 'api')
})

it('keeps Deploys on a failed history refresh until a successful response rules out a source', async () => {
  apps = [app('shop/web', ['web', 'worker'])]
  const data: AppHistory = {
    appKey: 'shop/web',
    sourceRef: { type: 'helm', kind: 'HelmRelease', namespace: 'shop', name: 'web' },
    anchors: [{ type: 'helm', title: 'Release promoted', revision: '3', timestamp: '2026-11-23T12:00:00Z' }],
  }
  const url = '/applications?app=shop%2Fweb&view=deploys'
  history = { ...idle, isSuccess: true, data }
  await renderAt(url)
  expect(container.textContent).toContain('Release promoted')

  history = { ...idle, isError: true, data }
  await renderAt(url)
  expect(new URLSearchParams(location.split('?')[1]).get('view')).toBe('deploys')
  expect(container.querySelector('[role="tab"][aria-selected="true"]')?.textContent).toBe('Deploys')
  expect(container.textContent).toContain('Delivery records could not be refreshed')
  expect(container.textContent).not.toContain('Release promoted')

  history = { ...idle, isSuccess: true, data: { appKey: data.appKey } }
  await renderAt(url)
  expect(new URLSearchParams(location.split('?')[1]).has('view')).toBe(false)
  expect(container.querySelector('[role="tab"][aria-selected="true"]')?.textContent).toBe('Overview')
})

it('keeps Deploys and explains a partial source lookup until a complete response rules out a source', async () => {
  apps = [app('shop/web', ['web', 'worker'])]
  const appKey = apps[0].key
  const url = '/applications?app=shop%2Fweb&view=deploys'
  const reason = "Deployment-source history is unavailable because you don't have access to this app's deployment source."
  history = { ...idle, isSuccess: true, data: {
    appKey,
    partialSources: [reason],
    anchors: [{ type: 'helm', title: 'Release promoted', revision: '3', timestamp: '2026-11-23T12:00:00Z' }],
  } }
  await renderAt(url)
  expect(location).toBe(url)
  expect(container.querySelector('[role="tab"][aria-selected="true"]')?.textContent).toBe('Deploys')
  expect(container.textContent).toContain(reason)
  expect(container.textContent).not.toContain('Release promoted')

  history = { ...idle, isSuccess: true, data: { appKey } }
  await renderAt(url)
  expect(new URLSearchParams(location.split('?')[1]).has('view')).toBe(false)
  expect(container.querySelector('[role="tab"][aria-selected="true"]')?.textContent).toBe('Overview')
})

it('keeps the Environments panel past the code read limit and says why code is not compared', async () => {
  const names = Array.from({ length: 13 }, (_, i) => `svc-${i}`)
  const env = (envName: string): AppRow => ({
    ...app(`shop-${envName}/shop`, names),
    name: `shop-${envName}`,
    identity: { key: 'shop', env: envName, confidence: 'high', evidence: 'test' },
  })
  apps = [env('staging'), env('prod')]
  await renderAt('/applications?app=shop-staging%2Fshop')
  const text = container.textContent ?? ''
  expect(text).toContain('13 workloads')
  expect(text).toContain("Code isn't compared for apps with more than 24 workloads across environments.")
})

it('says nothing about the read limit while workload source support is not yet known', async () => {
  capabilities = undefined
  const names = Array.from({ length: 13 }, (_, i) => `svc-${i}`)
  const env = (envName: string): AppRow => ({
    ...app(`shop-${envName}/shop`, names),
    name: `shop-${envName}`,
    identity: { key: 'shop', env: envName, confidence: 'high', evidence: 'test' },
  })
  apps = [env('staging'), env('prod')]
  await renderAt('/applications?app=shop-staging%2Fshop')
  expect(container.textContent).not.toContain("Code isn't compared")
})

it('dates the Deploys history start from the oldest Deployment, StatefulSet or DaemonSet, and not on a retained store', async () => {
  const job: AppWorkload = { kind: 'Job', group: 'batch', namespace: 'shop', name: 'migrate', health: 'healthy', ready: 1, desired: 1, restarts: 0 }
  const newer = { ...deployment('worker'), creationTimestamp: '2026-11-23T12:00:00Z' }
  const older = { ...deployment('web'), creationTimestamp: '2026-11-20T12:00:00Z' }
  apps = [{ ...app('shop/app', []), workloads: [job, newer, older] }]
  await renderAt('/applications?app=shop%2Fapp&view=deploys')
  expect(historyReads.length).toBeGreaterThan(0)
  expect(historyReads.every((r) => r.kind === 'deployments' && r.name === 'web')).toBe(true)

  historyReads.length = 0
  apps = [{ ...app('shop/jobs', []), workloads: [job] }]
  await renderAt('/applications?app=shop%2Fjobs&view=deploys')
  expect(historyReads).toHaveLength(0)

  timelineMode = 'retained'
  apps = [app('shop/app2', ['web'])]
  await renderAt('/applications?app=shop%2Fapp2&view=deploys')
  expect(historyReads).toHaveLength(0)
})

it('ignores an unparseable creationTimestamp when picking the oldest Deploys boundary workload', async () => {
  const unparseable = { ...deployment('worker'), creationTimestamp: 'not-a-date' }
  const valid = { ...deployment('web'), creationTimestamp: '2026-11-20T12:00:00Z' }
  apps = [{ ...app('shop/app', []), workloads: [unparseable, valid] }]
  await renderAt('/applications?app=shop%2Fapp&view=deploys')
  expect(historyReads.length).toBeGreaterThan(0)
  expect(historyReads.every((r) => r.kind === 'deployments' && r.name === 'web')).toBe(true)
})

it('says the Deploys divider\'s earlier changes come from ReplicaSet history only when rebuilt rows are listed', async () => {
  const now = Date.now()
  const since = new Date(now - 2 * 3600_000).toISOString()
  workloadHistory = { historyCoverage: { incomplete: true, complete_since: since, reasons: ['observation_started_late'] } }
  const code = (id: string, hoursAgo: number, reconstructed: boolean) => ({
    id, timestamp: new Date(now - hoursAgo * 3600_000).toISOString(), source: 'informer', kind: 'Deployment', apiVersion: 'apps/v1',
    namespace: 'shop', name: 'web', eventType: 'update', reason: 'RunningCodeChanged',
    diff: { summary: '', fields: [{ path: 'running.app', oldValue: [{ digest: 'r@sha256:1', image: 'r/web:v1' }], newValue: { digest: 'r@sha256:2', image: 'r/web:v2', ...(reconstructed ? { reconstructed: true } : {}) } }] },
  })
  // Two workloads, so Deploys is the application's view rather than a workload tab.
  const gitopsApp = (): AppRow => ({ ...app('shop/web', ['web', 'worker']), sourceRef: { type: 'gitops', tool: 'argocd', kind: 'Application', namespace: 'argocd', name: 'web' } })

  apps = [gitopsApp()]
  timelineEvents = [code('new', 1, false), code('old', 3, false)]
  await renderAt('/applications?app=shop%2Fweb&view=deploys')
  const divider = () => container.querySelector('[data-history-boundary]')?.textContent ?? ''
  expect(divider()).toMatch(/^Radar started recording code changes at .+ · earlier code changes may be missing$/)

  timelineEvents = [code('new', 1, false), code('rebuilt', 3, true)]
  await renderAt('/applications?app=shop%2Fweb&view=deploys')
  expect(divider()).toMatch(/· earlier ones come only from ReplicaSet history$/)
})

describe('Deploys recording boundary and code notes', () => {
  const now = Date.now()
  const hoursAgo = (h: number) => new Date(now - h * 3600_000).toISOString()
  const dated = (h: number) => ({ historyCoverage: { incomplete: true, complete_since: hoursAgo(h), reasons: ['observation_started_late'] } })
  const sync = (h: number, rev: string) => ({ type: 'gitops' as const, title: 'Argo CD sync', revision: rev.repeat(40), timestamp: hoursAgo(h), status: 'Succeeded', id: rev })
  const gitopsApp = (workloads: AppWorkload[]): AppRow => ({
    ...app('shop/web', []), workloads,
    sourceRef: { type: 'gitops', tool: 'argocd', kind: 'Application', namespace: 'argocd', name: 'web' },
  })
  const notes = () => [...container.querySelectorAll('[data-code-note]')].map((n) => n.getAttribute('data-code-note'))
  const withDeliveries = () => {
    history = { ...idle, isSuccess: true, data: { appKey: 'shop/web', sourceRef: { type: 'gitops', tool: 'argocd', kind: 'Application', namespace: 'argocd', name: 'web' }, anchors: [sync(2, 'a'), sync(10, 'b')] } as AppHistory }
  }

  it('never claims running code unchanged, and drives divider and "code not recorded" from the same boundary', async () => {
    withDeliveries()
    workloadHistory = dated(5)
    apps = [gitopsApp([deployment('web'), deployment('worker')])]
    await renderAt('/applications?app=shop%2Fweb&view=deploys')
    expect(notes()).toEqual(['not_recorded'])
    expect(container.textContent).not.toContain('running code unchanged')
    expect(container.querySelector('[data-history-boundary]')).not.toBeNull()
  })

  it('shows neither divider nor "code not recorded" when no dated boundary is known (including on a retained store)', async () => {
    withDeliveries()
    workloadHistory = {}
    apps = [gitopsApp([deployment('web'), deployment('worker')])]
    await renderAt('/applications?app=shop%2Fweb&view=deploys')
    expect(notes()).toEqual([])
    expect(container.querySelector('[data-history-boundary]')).toBeNull()

    historyReads.length = 0
    timelineMode = 'retained'
    history = { ...history, data: { ...history.data!, anchors: [sync(2, 'a'), sync(24 * 8, 'b')] } }
    await renderAt('/applications?app=shop%2Fweb&view=deploys')
    expect(historyReads).toHaveLength(0)
    expect(notes()).toEqual([])
    expect(container.querySelector('[data-history-boundary]')).toBeNull()
  })

  it('suppresses the code-change divider and delivery code labels when runningCodeHistory is absent or false, while still rendering code rows', async () => {
    const argoCode = {
      id: 'code-1',
      timestamp: new Date(now - 2 * 3600_000 + 30_000).toISOString(),
      source: 'informer',
      kind: 'Deployment',
      apiVersion: 'apps/v1',
      namespace: 'shop',
      name: 'web',
      eventType: 'update',
      reason: 'RunningCodeChanged',
      diff: {
        summary: '',
        fields: [{
          path: 'running.app',
          oldValue: [{ digest: 'r@sha256:1', image: 'r/web:v1' }],
          newValue: { digest: 'r@sha256:2', image: 'r/web:v2', setBy: { manager: 'argocd-controller' } },
        }],
      },
    }
    withDeliveries()
    workloadHistory = dated(5)
    timelineEvents = [argoCode]
    apps = [gitopsApp([deployment('web'), deployment('worker')])]

    // Flag true: divider, "shipped code", and "code not recorded" all render.
    capabilities = { features: { runningCodeHistory: true } }
    await renderAt('/applications?app=shop%2Fweb&view=deploys')
    expect(container.querySelector('[data-history-boundary]')).not.toBeNull()
    expect(notes()).toEqual(['shipped', 'not_recorded'])
    expect(container.querySelector('[data-code-change-badge]')).not.toBeNull()

    // Flag absent, false, or capabilities still loading: no divider, no delivery
    // code labels, no boundary-only workload history fetch, and any code rows still render.
    for (const caps of [{ features: {} }, { features: { runningCodeHistory: false } }, undefined]) {
      historyReads.length = 0
      capabilities = caps
      await renderAt('/applications?app=shop%2Fweb&view=deploys')
      expect(container.querySelector('[data-history-boundary]')).toBeNull()
      expect(notes()).toEqual([])
      expect(container.textContent).not.toContain('code not recorded')
      expect(container.textContent).not.toContain('shipped code')
      expect(historyReads).toHaveLength(0)
      expect(container.querySelector('[data-code-change-badge]')).not.toBeNull()
    }
  })
})

describe('over-24 targets across environments fallback', () => {
  it('still reads the viewed environment when it has 24 or fewer workloads while keeping the cross-env note', async () => {
    const sha = 'a'.repeat(40)
    const makeEnvApp = (envName: string, count: number): AppRow => ({
      key: `${envName}/shop`,
      name: 'shop',
      namespace: envName,
      health: 'healthy',
      identity: { key: 'shop', env: envName, confidence: 'high', evidence: 'namespace' },
      workloads: Array.from({ length: count }, (_, i) => ({
        kind: 'Deployment', group: 'apps', namespace: envName, name: `svc-${i}`, health: 'healthy', ready: 1, desired: 1, restarts: 0,
      })),
    })
    let seenTargets: Array<{ namespace: string; name: string }> = []
    workloadSourceHandler = (targets) => {
      seenTargets = targets
      if (targets.length === 0 || targets.length > 24) return null
      const out = new Map<string, unknown>()
      for (const t of targets) {
        out.set(`apps/deployment/${t.namespace}/${t.name}`, {
          status: 'ready',
          source: {
            workload: { group: 'apps', kind: 'Deployment', namespace: t.namespace, name: t.name },
            observedAt: '2026-11-29T00:00:00Z',
            images: [{
              container: 'app', kind: 'container', image: 'ghcr.io/acme/shop:1', digest: `sha256:${sha}`, pods: 1, provenance: 'read',
              source: { revision: { value: sha, from: 'oci-label' }, repository: { value: 'https://github.com/acme/shop', from: 'oci-label' } },
            }],
          },
        })
      }
      return out
    }
    apps = [makeEnvApp('staging', 15), makeEnvApp('prod', 15)]
    await renderAt('/applications?app=staging%2Fshop')
    expect(seenTargets).toHaveLength(15)
    expect(seenTargets.every((t) => t.namespace === 'staging')).toBe(true)
    const text = container.textContent ?? ''
    // Header Code fact works for the viewed environment.
    expect(text).toContain('aaaaaaa')
    // Cross-environment comparison note stays.
    expect(text).toContain("Code isn't compared for apps with more than 24 workloads across environments")

    // When the viewed environment itself exceeds 24 targets, no source targets are read.
    seenTargets = [{ namespace: 'sentinel', name: 'sentinel' }]
    apps = [makeEnvApp('staging', 25), makeEnvApp('prod', 5)]
    await renderAt('/applications?app=staging%2Fshop')
    expect(seenTargets).toHaveLength(0)
  })
})
