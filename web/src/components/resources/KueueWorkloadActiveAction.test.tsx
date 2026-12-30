// @vitest-environment jsdom
import { act } from 'react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { RESOURCE_ACTION_IDS, ResourceActionsBar, type ResourceActionPreviewResponse } from '@skyhook-io/k8s-ui'
import { getApiBase, setApiBase } from '../../api/config'
import { observeConnectionStatus, resetConnectionBindingForTest } from '../../api/connectionBinding'
import { useResourceActionAdapter } from '../../api/resourceActions'
import { showApiSuccess } from '../ui/Toast'
import { KueueWorkloadActiveAction, isKueueWorkloadActionEligible, type KueueWorkloadTarget } from './KueueWorkloadActiveAction'

vi.mock('../ui/Toast', async (importOriginal) => {
  const actual = await importOriginal<typeof import('../ui/Toast')>()
  return { ...actual, showApiSuccess: vi.fn(), showApiError: vi.fn(), showApiNotice: vi.fn() }
})

;(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true

const STOP = RESOURCE_ACTION_IDS.kueueWorkloadStop
const RESUME = RESOURCE_ACTION_IDS.kueueWorkloadResume

const active: KueueWorkloadTarget = {
  apiVersion: 'kueue.x-k8s.io/v1beta2',
  kind: 'Workload',
  metadata: { namespace: 'kueue-demo', name: 'job-train', uid: 'wl-uid-1' },
  spec: {},
  status: { conditions: [{ type: 'Admitted', status: 'True' }] },
}
const stopped: KueueWorkloadTarget = { ...active, spec: { active: false } }

function preview(actionId: string): ResourceActionPreviewResponse {
  return {
    actionId,
    actionVersion: 1,
    target: { namespace: 'kueue-demo', name: 'job-train', uid: 'wl-uid-1', apiVersion: 'kueue.x-k8s.io/v1beta2' },
    previewedAs: { user: 'alice@example.com' },
    summary: 'Stop Workload kueue-demo/job-train by setting spec.active=false; Kueue evicts it if admitted and holds it until resumed',
    changes: [{
      object: { apiVersion: 'kueue.x-k8s.io/v1beta2', kind: 'Workload', namespace: 'kueue-demo', name: 'job-train', uid: 'wl-uid-1' },
      changeType: 'update',
      deltas: [{ path: '/spec/active', before: true, after: false }],
    }],
    facts: {},
    warnings: [],
    fromPreview: { digest: `v1:sha256:${'a'.repeat(64)}`, actionVersion: 1, apiVersion: 'kueue.x-k8s.io/v1beta2', preconditions: [{ strategy: 'resource_version', uid: 'wl-uid-1', resourceVersion: '10' }] },
  }
}

function Harness({ workload }: { workload: KueueWorkloadTarget }) {
  const adapter = useResourceActionAdapter()
  return (
    <ResourceActionsBar
      resource={{ kind: 'workloads', group: 'kueue.x-k8s.io', namespace: 'kueue-demo', name: 'job-train' }}
      data={workload}
      resourceActionAdapter={adapter}
      kueueWorkloadAction={<KueueWorkloadActiveAction workload={workload} adapter={adapter} />}
    />
  )
}

describe('KueueWorkloadActiveAction', () => {
  let host: HTMLDivElement
  let root: Root
  let client: QueryClient
  let calls: Array<{ url: string; body?: Record<string, unknown> }>
  let originalApiBase: string

  beforeEach(() => {
    originalApiBase = getApiBase()
    setApiBase('/api')
    calls = []
    resetConnectionBindingForTest()
    observeConnectionStatus({ connectionId: 'conn-1' })
    host = document.createElement('div')
    document.body.appendChild(host)
    root = createRoot(host)
    client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })
    client.setQueryData(['connection-status'], { context: 'kind-radar-kueue-demo' })
    client.setQueryData(['version-check', getApiBase()], {})
    client.setQueryData(['capabilities'], { features: { resourceActions: true }, reviewedActions: { contractVersion: 1, actions: [STOP, RESUME] } })
  })

  afterEach(async () => {
    await act(async () => root.unmount())
    host.remove()
    document.body.replaceChildren()
    client.clear()
    setApiBase(originalApiBase)
    resetConnectionBindingForTest()
    vi.unstubAllGlobals()
    vi.clearAllMocks()
  })

  function stubFetch(handler: (url: string) => Response) {
    vi.stubGlobal('fetch', vi.fn<typeof fetch>(async (input, init) => {
      const url = String(input)
      calls.push({ url, body: typeof init?.body === 'string' ? JSON.parse(init.body) : undefined })
      return handler(url)
    }))
  }

  const render = (workload: KueueWorkloadTarget) =>
    act(async () => root.render(<QueryClientProvider client={client}><Harness workload={workload} /></QueryClientProvider>))
  const buttons = (label: string) =>
    [...document.querySelectorAll('button')].filter((b) => b.textContent?.trim() === label)

  it('decides eligibility from the Workload itself', () => {
    expect(isKueueWorkloadActionEligible(active)).toBe(true)
    expect(isKueueWorkloadActionEligible({ ...active, apiVersion: 'batch/v1' })).toBe(false)
    expect(isKueueWorkloadActionEligible({ ...active, metadata: { ...active.metadata, deletionTimestamp: '2026-12-01T00:00:00Z' } })).toBe(false)
    expect(isKueueWorkloadActionEligible({ ...active, status: { conditions: [{ type: 'Finished', status: 'True' }] } })).toBe(false)
  })

  it('offers Stop for an active Workload only when the caller may patch it', async () => {
    stubFetch(() => Response.json({ access: 'denied' }))
    await render(active)
    await vi.waitFor(() => expect(calls.some((c) => c.url === '/api/resource-actions/kueue.x-k8s.io/Workload/stop/access')).toBe(true))
    expect(buttons('Stop')).toHaveLength(0)

    client.removeQueries({ queryKey: ['resource-action-access'] })
    stubFetch(() => Response.json({ access: 'allowed' }))
    await render({ ...active, metadata: { ...active.metadata, uid: 'wl-uid-2' } })
    await vi.waitFor(() => expect(buttons('Stop')).toHaveLength(1))
    expect(buttons('Resume')).toHaveLength(0)
  })

  it('hides Stop when the person\'s own permissions deny it', async () => {
    stubFetch(() => Response.json({ access: 'denied', reasonCode: 'user_denied' }))
    await render(active)
    await vi.waitFor(() => expect(calls.some((c) => c.url.endsWith('/stop/access'))).toBe(true))
    await act(async () => {})
    expect(buttons('Stop')).toHaveLength(0)
  })

  it('shows Stop disabled with the reason when the Radar ceiling refuses it', async () => {
    stubFetch(() => Response.json({ access: 'denied', reasonCode: 'radar_ceiling' }))
    await render(active)
    await vi.waitFor(() => expect(buttons('Stop')).toHaveLength(1))
    const stop = buttons('Stop')[0]
    expect(stop.disabled).toBe(true)
    expect(stop.getAttribute('aria-label')).toBe("Can't stop: Not enabled for Radar on this cluster")
    await act(async () => stop.click())
    expect(calls.filter((c) => c.url.endsWith('/preview'))).toHaveLength(0)
  })

  it('offers Resume for a stopped Workload and hides both when the server lacks the action', async () => {
    stubFetch(() => Response.json({ access: 'allowed' }))
    await render(stopped)
    await vi.waitFor(() => expect(buttons('Resume')).toHaveLength(1))
    expect(calls.at(-1)?.url).toBe('/api/resource-actions/kueue.x-k8s.io/Workload/resume/access')

    calls.length = 0
    client.setQueryData(['capabilities'], { features: { resourceActions: true }, reviewedActions: { contractVersion: 1, actions: ['core/Pod/evict'] } })
    await render({ ...stopped, metadata: { ...stopped.metadata, uid: 'wl-uid-3' } })
    expect(buttons('Resume')).toHaveLength(0)
    expect(calls.filter((c) => c.url.includes('/resource-actions/'))).toHaveLength(0)
  })

  it('previews Stop and executes only after confirmation', async () => {
    stubFetch((url) => {
      if (url.endsWith('/access')) return Response.json({ access: 'allowed' })
      if (url.endsWith('/stop/preview')) return Response.json(preview(STOP))
      return Response.json({ executionId: calls.at(-1)?.body?.executionId, outcome: 'applied', executedAs: { user: 'alice@example.com' }, effects: [] })
    })
    await render(active)
    await vi.waitFor(() => expect(buttons('Stop')).toHaveLength(1))
    await act(async () => buttons('Stop')[0].click())
    await vi.waitFor(() => expect(document.body.textContent).toContain('Kueue evicts it if admitted'))
    expect(calls.filter((c) => c.url.endsWith('/execute'))).toHaveLength(0)
    expect(calls.find((c) => c.url.endsWith('/stop/preview'))?.body).toMatchObject({ target: { namespace: 'kueue-demo', name: 'job-train' } })
    await vi.waitFor(() => expect(buttons('Stop').at(-1)!.disabled).toBe(false))
    await act(async () => buttons('Stop').at(-1)!.click())
    await vi.waitFor(() => expect(showApiSuccess).toHaveBeenCalledWith('Workload stopping'))
    expect(calls.filter((c) => c.url.endsWith('/execute'))).toHaveLength(1)
  })

  it('asks before resuming, even with a clean preview', async () => {
    stubFetch((url) => {
      if (url.endsWith('/access')) return Response.json({ access: 'allowed' })
      if (url.endsWith('/resume/preview')) return Response.json({ ...preview(RESUME), summary: 'Resume Workload kueue-demo/job-train; admission can evict other Workloads' })
      return Response.json({ executionId: calls.at(-1)?.body?.executionId, outcome: 'applied', executedAs: { user: 'alice@example.com' }, effects: [] })
    })
    await render(stopped)
    await vi.waitFor(() => expect(buttons('Resume')).toHaveLength(1))
    await act(async () => buttons('Resume')[0].click())
    await vi.waitFor(() => expect(document.body.textContent).toContain('admission can evict other Workloads'))
    await vi.waitFor(() => expect(buttons('Resume').at(-1)!.disabled).toBe(false))
    expect(calls.filter((c) => c.url.endsWith('/execute'))).toHaveLength(0)
    await act(async () => buttons('Resume').at(-1)!.click())
    await vi.waitFor(() => expect(calls.filter((c) => c.url.endsWith('/execute'))).toHaveLength(1))
  })
})
