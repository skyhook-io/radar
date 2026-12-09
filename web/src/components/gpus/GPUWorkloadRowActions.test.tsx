// @vitest-environment jsdom
import { act } from 'react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { RESOURCE_ACTION_IDS } from '@skyhook-io/k8s-ui'
import { getApiBase, setApiBase } from '../../api/config'
import { observeConnectionStatus, resetConnectionBindingForTest } from '../../api/connectionBinding'
import type { GPUWorkloadRow } from '../../api/gpus'
import { GPUWorkloadRowActions } from './GPUWorkloadRowActions'

vi.mock('../ui/Toast', async (importOriginal) => {
  const actual = await importOriginal<typeof import('../ui/Toast')>()
  return { ...actual, showApiSuccess: vi.fn(), showApiError: vi.fn(), showApiNotice: vi.fn() }
})

;(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true

const ALL_ACTIONS = [
  RESOURCE_ACTION_IDS.deploymentScale,
  RESOURCE_ACTION_IDS.statefulSetScale,
  RESOURCE_ACTION_IDS.kueueWorkloadStop,
  RESOURCE_ACTION_IDS.kueueWorkloadResume,
]

function row(ref: GPUWorkloadRow['ref'], kueueWorkload?: string): GPUWorkloadRow {
  return {
    id: `${ref.kind}/${ref.name}`, ref, kueueWorkload,
    podCount: 1, runningPods: 1, pendingPods: 0, unknownPods: 0, status: 'running',
    requests: [], nodes: [], nodeCount: 0, issues: [],
  }
}

const deployment = row({ kind: 'Deployment', group: 'apps', namespace: 'ml', name: 'infer' })
const kueueJob = row({ kind: 'Job', group: 'batch', namespace: 'ml', name: 'train' }, 'job-train-abc')

const objects: Record<string, unknown> = {
  '/api/resources/deployments/ml/infer?group=apps': {
    resource: { apiVersion: 'apps/v1', kind: 'Deployment', metadata: { namespace: 'ml', name: 'infer', uid: 'dep-uid' }, spec: { replicas: 2 } },
  },
  '/api/resources/workloads/ml/job-train-abc?group=kueue.x-k8s.io': {
    resource: { apiVersion: 'kueue.x-k8s.io/v1beta1', kind: 'Workload', metadata: { namespace: 'ml', name: 'job-train-abc', uid: 'wl-uid' }, spec: { active: false } },
  },
}

describe('GPUWorkloadRowActions', () => {
  let host: HTMLDivElement
  let root: Root
  let client: QueryClient
  let calls: Array<{ url: string; body?: Record<string, unknown> }>
  let originalApiBase: string
  let access: string

  beforeEach(() => {
    originalApiBase = getApiBase()
    setApiBase('/api')
    calls = []
    access = 'allowed'
    resetConnectionBindingForTest()
    observeConnectionStatus({ connectionId: 'conn-1' })
    host = document.createElement('div')
    document.body.appendChild(host)
    root = createRoot(host)
    client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })
    client.setQueryData(['connection-status'], { context: 'kind-gpu' })
    client.setQueryData(['version-check', getApiBase()], {})
    client.setQueryData(['capabilities'], { features: { resourceActions: true }, reviewedActions: { contractVersion: 1, actions: ALL_ACTIONS } })
    vi.stubGlobal('fetch', vi.fn<typeof fetch>(async (input, init) => {
      const url = String(input)
      calls.push({ url, body: typeof init?.body === 'string' ? JSON.parse(init.body) : undefined })
      if (url.endsWith('/access')) return Response.json({ access })
      if (url.endsWith('/preview')) return Response.json({ error: 'not in this test' }, { status: 500 })
      const obj = objects[url]
      return obj ? Response.json(obj) : Response.json({ error: 'not found' }, { status: 404 })
    }))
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

  const render = (r: GPUWorkloadRow) =>
    act(async () => root.render(<QueryClientProvider client={client}><GPUWorkloadRowActions row={r} /></QueryClientProvider>))
  const trigger = () => document.querySelector<HTMLButtonElement>('button[aria-haspopup="menu"]')
  const openMenu = () => act(async () => trigger()!.click())
  const item = (label: string) =>
    [...document.querySelectorAll<HTMLButtonElement>('[role="menuitem"]')].find((b) => b.textContent?.trim() === label)
  const enabled = (label: string) => {
    const b = item(label)
    return !!b && !b.disabled && b.getAttribute('aria-disabled') !== 'true'
  }

  it('offers Scale on a Deployment and Resume on a stopped Kueue Workload once access is allowed', async () => {
    await render(deployment)
    expect(calls).toHaveLength(0)
    await openMenu()
    await vi.waitFor(() => expect(enabled('Scale')).toBe(true))
    expect(calls.find((c) => c.url.endsWith('/scale/access'))?.body).toMatchObject({ target: { namespace: 'ml', name: 'infer' } })
    expect(item('Resume in Kueue')).toBeUndefined()

    await render(kueueJob)
    await openMenu()
    await vi.waitFor(() => expect(enabled('Resume in Kueue')).toBe(true))
    expect(item('Scale')).toBeUndefined()
  })

  it('disables an entry with a reason when the caller may not run it', async () => {
    access = 'denied'
    await render(deployment)
    await openMenu()
    await vi.waitFor(() => expect(document.body.textContent).toContain("You don't have permission to scale this."))
    expect(enabled('Scale')).toBe(false)
  })

  it('shows no menu on rows without actions or on a Radar that lacks them', async () => {
    await render(row({ kind: 'Job', group: 'batch', namespace: 'ml', name: 'plain' }))
    expect(trigger()).toBeNull()

    client.setQueryData(['capabilities'], { features: { resourceActions: true }, reviewedActions: { contractVersion: 1, actions: [RESOURCE_ACTION_IDS.podEvict] } })
    await render(kueueJob)
    expect(trigger()).toBeNull()
    await render(deployment)
    expect(trigger()).toBeNull()
    expect(calls).toHaveLength(0)
  })

  it('opens the reviewed scale dialog from the menu', async () => {
    await render(deployment)
    await openMenu()
    await vi.waitFor(() => expect(enabled('Scale')).toBe(true))
    await act(async () => item('Scale')!.click())
    await vi.waitFor(() => expect(document.querySelector('input[aria-label="Replicas"]')).not.toBeNull())
    expect(document.body.textContent).toContain('Current: 2 replicas')
    expect(calls.filter((c) => c.url.endsWith('/execute'))).toHaveLength(0)
  })
})
