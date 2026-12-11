// @vitest-environment jsdom
import { act } from 'react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { RESOURCE_ACTION_IDS, type ResourceActionPreviewResponse } from '@skyhook-io/k8s-ui'
import { getApiBase, setApiBase } from '../../api/config'
import { observeConnectionStatus, resetConnectionBindingForTest } from '../../api/connectionBinding'
import type { GPUWorkloadRow } from '../../api/gpus'
import { showApiSuccess } from '../ui/Toast'
import { GPUWorkloadRowActions, useGPUWorkloadActionDialog } from './GPUWorkloadRowActions'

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

const activeKueueJob = row({ kind: 'Job', group: 'batch', namespace: 'ml', name: 'serve' }, 'job-serve-abc')

function preview(actionId: string, uid: string, name: string, apiVersion: string, path: string, before: unknown, after: unknown): ResourceActionPreviewResponse {
  return {
    actionId,
    actionVersion: 1,
    target: { namespace: 'ml', name, uid, apiVersion },
    previewedAs: { user: 'alice@example.com' },
    summary: `Change ${name}`,
    changes: [{ object: { apiVersion, kind: 'X', namespace: 'ml', name, uid }, changeType: 'update', deltas: [{ path, before, after }] }],
    facts: {},
    warnings: [],
    fromPreview: { digest: `v1:sha256:${'a'.repeat(64)}`, actionVersion: 1, apiVersion, preconditions: [{ strategy: 'resource_version', uid, resourceVersion: '10' }] },
  }
}

const objects: Record<string, unknown> = {
  '/api/resources/deployments/ml/infer?group=apps': {
    resource: { apiVersion: 'apps/v1', kind: 'Deployment', metadata: { namespace: 'ml', name: 'infer', uid: 'dep-uid' }, spec: { replicas: 2 } },
  },
  '/api/resources/workloads/ml/job-train-abc?group=kueue.x-k8s.io': {
    resource: { apiVersion: 'kueue.x-k8s.io/v1beta1', kind: 'Workload', metadata: { namespace: 'ml', name: 'job-train-abc', uid: 'wl-uid' }, spec: { active: false } },
  },
  '/api/resources/workloads/ml/job-serve-abc?group=kueue.x-k8s.io': {
    resource: { apiVersion: 'kueue.x-k8s.io/v1beta1', kind: 'Workload', metadata: { namespace: 'ml', name: 'job-serve-abc', uid: 'wl-uid-2' }, spec: {} },
  },
}

// Objects recreated under the same name, served in place of `objects`.
const replacements: Record<string, unknown> = {}

function List({ rows, onRowClick }: { rows: GPUWorkloadRow[]; onRowClick?: () => void }) {
  const actions = useGPUWorkloadActionDialog()
  return (
    <>
      {rows.map((r) => <div key={r.id} onClick={onRowClick}><GPUWorkloadRowActions row={r} onStart={actions.start} /></div>)}
      {actions.dialog}
    </>
  )
}

describe('GPUWorkloadRowActions', () => {
  let host: HTMLDivElement
  let root: Root
  let client: QueryClient
  let calls: Array<{ url: string; body?: Record<string, unknown> }>
  let originalApiBase: string
  let access: string
  let reasonCode: string | undefined
  let onExecute: (() => Response) | undefined

  beforeEach(() => {
    originalApiBase = getApiBase()
    setApiBase('/api')
    calls = []
    access = 'allowed'
    reasonCode = undefined
    onExecute = undefined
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
      if (url.endsWith('/access')) return access === 'fail' ? Response.json({ error: 'unavailable' }, { status: 503 }) : Response.json({ access, ...(reasonCode ? { reasonCode } : {}) })
      if (url.endsWith('/scale/preview')) {
        const replicas = (calls.at(-1)!.body!.parameters as { replicas: number }).replicas
        return Response.json(preview(RESOURCE_ACTION_IDS.deploymentScale, 'dep-uid', 'infer', 'apps/v1', '/spec/replicas', 2, replicas))
      }
      if (url.endsWith('/stop/preview')) {
        return Response.json(preview(RESOURCE_ACTION_IDS.kueueWorkloadStop, 'wl-uid-2', 'job-serve-abc', 'kueue.x-k8s.io/v1beta1', '/spec/active', true, false))
      }
      if (url.endsWith('/resume/preview')) {
        return Response.json(preview(RESOURCE_ACTION_IDS.kueueWorkloadResume, 'wl-uid', 'job-train-abc', 'kueue.x-k8s.io/v1beta1', '/spec/active', false, true))
      }
      if (url.endsWith('/execute')) return onExecute?.() ?? Response.json({ executionId: calls.at(-1)!.body!.executionId, outcome: 'applied' })
      const obj = replacements[url] ?? objects[url]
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
    for (const url of Object.keys(replacements)) delete replacements[url]
    vi.unstubAllGlobals()
    vi.clearAllMocks()
    vi.restoreAllMocks()
  })

  const renderRows = (rows: GPUWorkloadRow[]) =>
    act(async () => root.render(<QueryClientProvider client={client}><List rows={rows} /></QueryClientProvider>))
  const render = (r: GPUWorkloadRow) => renderRows([r])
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

  it('keeps the permission message when the person\'s own permissions deny a Kueue action', async () => {
    access = 'denied'
    reasonCode = 'user_denied'
    await render(kueueJob)
    await openMenu()
    await vi.waitFor(() => expect(document.body.textContent).toContain("You don't have permission to resume this."))
    expect(enabled('Resume in Kueue')).toBe(false)
  })

  it('disables Scale and the Kueue action with Radar\'s reason when the Radar ceiling refuses them', async () => {
    access = 'denied'
    reasonCode = 'radar_ceiling'
    await render(deployment)
    await openMenu()
    await vi.waitFor(() => expect(document.body.textContent).toContain('Not enabled for Radar on this cluster'))
    expect(document.body.textContent).not.toContain("You don't have permission")
    expect(enabled('Scale')).toBe(false)
    await act(async () => item('Scale')!.click())
    expect(calls.filter((c) => c.url.endsWith('/preview'))).toHaveLength(0)

    await render(kueueJob)
    await openMenu()
    await vi.waitFor(() => expect(item('Resume in Kueue')).toBeDefined())
    await vi.waitFor(() => expect(document.body.textContent).toContain('Not enabled for Radar on this cluster'))
    expect(document.body.textContent).not.toContain("You don't have permission")
    expect(enabled('Resume in Kueue')).toBe(false)
  })

  it('checks access again on a later open once the earlier answer is stale', async () => {
    access = 'denied'
    const accessCalls = () => calls.filter((c) => c.url.endsWith('/scale/access')).length
    await render(deployment)
    await openMenu()
    await vi.waitFor(() => expect(document.body.textContent).toContain("You don't have permission to scale this."))
    await openMenu()
    await openMenu()
    expect(accessCalls()).toBe(1)

    access = 'allowed'
    const now = Date.now.bind(Date)
    vi.spyOn(Date, 'now').mockImplementation(() => now() + 16_000)
    await openMenu()
    await openMenu()
    await openMenu()
    await vi.waitFor(() => expect(enabled('Scale')).toBe(true))
    expect(accessCalls()).toBe(2)
  })

  it('checks Kueue access again on a later open after the check failed', async () => {
    access = 'fail'
    await render(kueueJob)
    await openMenu()
    await vi.waitFor(() => expect(document.body.textContent).toContain("Couldn't check your permission to resume this."))
    access = 'allowed'
    await openMenu()
    await openMenu()
    await vi.waitFor(() => expect(enabled('Resume in Kueue')).toBe(true))
  })

  it('refuses a same-name replacement of the row\'s object, and binds by name on an older Radar', async () => {
    await render({ ...deployment, uid: 'old-dep-uid' })
    await openMenu()
    await vi.waitFor(() => expect(document.body.textContent).toContain('A different object now has this name'))
    expect(enabled('Scale')).toBe(false)
    await act(async () => item('Scale')!.click())
    expect(document.querySelector('input[aria-label="Replicas"]')).toBeNull()

    await render({ ...activeKueueJob, kueueWorkloadUid: 'old-wl-uid' })
    await openMenu()
    await vi.waitFor(() => expect(document.body.textContent).toContain('A different object now has this name'))
    expect(enabled('Stop in Kueue')).toBe(false)
    expect(calls.filter((c) => c.url.endsWith('/access'))).toHaveLength(0)

    await render({ ...deployment, uid: 'dep-uid' })
    await openMenu()
    await vi.waitFor(() => expect(enabled('Scale')).toBe(true))
    await render({ ...activeKueueJob, kueueWorkloadUid: 'wl-uid-2' })
    await openMenu()
    await vi.waitFor(() => expect(enabled('Stop in Kueue')).toBe(true))
    // Rows from an older Radar carry no UIDs; the other cases here bind by name alone.
    expect(deployment.uid).toBeUndefined()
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

  const button = (label: string) => [...document.querySelectorAll<HTMLButtonElement>('button')].find((b) => b.textContent?.trim() === label)

  async function scaleTo(replicas: number) {
    await render(deployment)
    await openMenu()
    await vi.waitFor(() => expect(enabled('Scale')).toBe(true))
    await act(async () => item('Scale')!.click())
    await vi.waitFor(() => expect(document.querySelector('input[aria-label="Replicas"]')).not.toBeNull())
    const label = replicas < 2 ? 'Decrease replicas' : 'Increase replicas'
    for (let i = 0; i < Math.abs(replicas - 2); i++) {
      await act(async () => document.querySelector<HTMLButtonElement>(`button[aria-label="${label}"]`)!.click())
    }
    await vi.waitFor(() => expect(button('Apply')?.disabled).toBe(false))
    await act(async () => button('Apply')!.click())
    await vi.waitFor(() => expect(showApiSuccess).toHaveBeenCalledTimes(1))
    expect(calls.find((c) => c.url.endsWith('/scale/execute'))?.body?.parameters).toEqual({ replicas })
  }

  it('keeps clicks in its menu and dialog from reaching the table row', async () => {
    const onRowClick = vi.fn()
    await act(async () =>
      root.render(
        <QueryClientProvider client={client}>
          <List rows={[deployment]} onRowClick={onRowClick} />
        </QueryClientProvider>,
      ))
    await openMenu()
    await vi.waitFor(() => expect(enabled('Scale')).toBe(true))
    await act(async () => item('Scale')!.click())
    await vi.waitFor(() => expect(document.querySelector('button[aria-label="Increase replicas"]')).not.toBeNull())
    await act(async () => document.querySelector<HTMLButtonElement>('button[aria-label="Increase replicas"]')!.click())
    expect(onRowClick).not.toHaveBeenCalled()
  })

  it('says a workload scaled to zero leaves the list once its Pods stop', async () => {
    await scaleTo(0)
    expect(showApiSuccess).toHaveBeenCalledWith('Scaled to 0. It leaves this list once its Pods stop.')
  })

  it('keeps the usual message for any other scale', async () => {
    await scaleTo(3)
    expect(showApiSuccess).toHaveBeenCalledWith('Workload scaled')
  })

  it('says a workload stopped in Kueue leaves the list once its Pods stop', async () => {
    await render(activeKueueJob)
    await openMenu()
    await vi.waitFor(() => expect(enabled('Stop in Kueue')).toBe(true))
    await act(async () => item('Stop in Kueue')!.click())
    await vi.waitFor(() => expect(button('Stop')?.disabled).toBe(false))
    await act(async () => button('Stop')!.click())
    await vi.waitFor(() => expect(showApiSuccess).toHaveBeenCalledWith('Stopped in Kueue. It leaves this list once its Pods stop.'))
  })

  it('keeps an open dialog, and can still apply it, after its row leaves the list', async () => {
    await render(deployment)
    await openMenu()
    await vi.waitFor(() => expect(enabled('Scale')).toBe(true))
    await act(async () => item('Scale')!.click())
    await vi.waitFor(() => expect(document.querySelector('input[aria-label="Replicas"]')).not.toBeNull())
    await renderRows([kueueJob])
    expect(trigger()).not.toBeNull()
    expect(document.querySelector('input[aria-label="Replicas"]')).not.toBeNull()
    await act(async () => document.querySelector<HTMLButtonElement>('button[aria-label="Increase replicas"]')!.click())
    await vi.waitFor(() => expect(button('Apply')?.disabled).toBe(false))
    await act(async () => button('Apply')!.click())
    await vi.waitFor(() => expect(showApiSuccess).toHaveBeenCalledWith('Workload scaled'))
    expect(document.querySelector('input[aria-label="Replicas"]')).toBeNull()
  })

  it('returns focus to the row trigger when the dialog closes', async () => {
    await render(deployment)
    await openMenu()
    await vi.waitFor(() => expect(enabled('Scale')).toBe(true))
    item('Scale')!.focus()
    await act(async () => item('Scale')!.click())
    await vi.waitFor(() => expect(document.querySelector('input[aria-label="Replicas"]')).not.toBeNull())
    await vi.waitFor(() => expect(document.querySelector('[role="dialog"]')?.contains(document.activeElement)).toBe(true))
    await act(async () => {
      document.activeElement!.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true }))
    })
    await vi.waitFor(() => expect(document.activeElement).toBe(trigger()))
  })

  it('asks before resuming in Kueue, even with a clean preview', async () => {
    await render(kueueJob)
    await openMenu()
    await vi.waitFor(() => expect(enabled('Resume in Kueue')).toBe(true))
    await act(async () => item('Resume in Kueue')!.click())
    await vi.waitFor(() => expect(button('Resume')?.disabled).toBe(false))
    expect(calls.filter((c) => c.url.endsWith('/execute'))).toHaveLength(0)
    await act(async () => button('Resume')!.click())
    await vi.waitFor(() => expect(calls.filter((c) => c.url.endsWith('/resume/execute'))).toHaveLength(1))
  })

  // The server refuses the run because the object was recreated; the refetch
  // that follows loads the replacement, and the dialog must keep showing why.
  const replaceOnExecute = (url: string, uid: string) => {
    onExecute = () => {
      const current = objects[url] as { resource: { metadata: Record<string, unknown> } }
      replacements[url] = { resource: { ...current.resource, metadata: { ...current.resource.metadata, uid } } }
      return Response.json({ code: 'target_replaced', message: 'The object was replaced.', retry: 'none', dispatch: 'not_dispatched' }, { status: 409 })
    }
  }

  it('keeps the scale dialog open with the reason when the target was replaced', async () => {
    replaceOnExecute('/api/resources/deployments/ml/infer?group=apps', 'dep-uid-new')
    await render({ ...deployment, uid: 'dep-uid' })
    await openMenu()
    await vi.waitFor(() => expect(enabled('Scale')).toBe(true))
    await act(async () => item('Scale')!.click())
    await vi.waitFor(() => expect(document.querySelector('button[aria-label="Increase replicas"]')).not.toBeNull())
    await act(async () => document.querySelector<HTMLButtonElement>('button[aria-label="Increase replicas"]')!.click())
    await vi.waitFor(() => expect(button('Apply')?.disabled).toBe(false))
    await act(async () => button('Apply')!.click())
    await vi.waitFor(() => expect(calls.filter((c) => c.url.endsWith('/deployments/ml/infer?group=apps')).length).toBeGreaterThan(1))
    await act(async () => {})
    await vi.waitFor(() => expect(document.body.textContent).toContain('Target changed'))
    expect(document.querySelector('[role="dialog"]')).not.toBeNull()
    expect(calls.filter((c) => c.url.endsWith('/execute')).map((c) => JSON.stringify(c.body))).toEqual([expect.not.stringContaining('dep-uid-new')])
    expect(showApiSuccess).not.toHaveBeenCalled()
  })

  it('keeps the Kueue stop dialog open with the reason when the Workload was replaced', async () => {
    replaceOnExecute('/api/resources/workloads/ml/job-serve-abc?group=kueue.x-k8s.io', 'wl-uid-new')
    await render({ ...activeKueueJob, kueueWorkloadUid: 'wl-uid-2' })
    await openMenu()
    await vi.waitFor(() => expect(enabled('Stop in Kueue')).toBe(true))
    await act(async () => item('Stop in Kueue')!.click())
    await vi.waitFor(() => expect(button('Stop')?.disabled).toBe(false))
    await act(async () => button('Stop')!.click())
    await vi.waitFor(() => expect(calls.filter((c) => c.url.endsWith('/workloads/ml/job-serve-abc?group=kueue.x-k8s.io')).length).toBeGreaterThan(1))
    await act(async () => {})
    await vi.waitFor(() => expect(document.body.textContent).toContain('Target changed'))
    expect(document.querySelector('[role="dialog"]')).not.toBeNull()
    expect(calls.filter((c) => c.url.endsWith('/execute')).map((c) => JSON.stringify(c.body))).toEqual([expect.not.stringContaining('wl-uid-new')])
    expect(showApiSuccess).not.toHaveBeenCalled()
  })

  it('disables Scale with the reason when an HPA or KEDA ScaledObject controls the replicas', async () => {
    const url = '/api/resources/deployments/ml/infer?group=apps'
    const withScalers = (scalers: unknown[]) => {
      replacements[url] = { ...(objects[url] as object), relationships: { scalers } }
    }
    withScalers([{ kind: 'HorizontalPodAutoscaler', namespace: 'ml', name: 'infer-hpa' }])
    await render(deployment)
    await openMenu()
    await vi.waitFor(() => expect(document.body.textContent).toContain(
      'Manual scaling is disabled because replicas are controlled by HorizontalPodAutoscaler ml/infer-hpa. Manage scaling there instead.',
    ))
    expect(enabled('Scale')).toBe(false)
    await act(async () => item('Scale')!.click())
    expect(document.querySelector('input[aria-label="Replicas"]')).toBeNull()

    client.clear()
    client.setQueryData(['connection-status'], { context: 'kind-gpu' })
    client.setQueryData(['version-check', getApiBase()], {})
    client.setQueryData(['capabilities'], { features: { resourceActions: true }, reviewedActions: { contractVersion: 1, actions: ALL_ACTIONS } })
    withScalers([{ kind: 'ScaledObject', group: 'keda.sh', namespace: 'ml', name: 'infer-keda' }])
    await renderRows([])
    await render(deployment)
    await openMenu()
    await vi.waitFor(() => expect(document.body.textContent).toContain('controlled by ScaledObject ml/infer-keda.'))
    expect(enabled('Scale')).toBe(false)

    client.clear()
    client.setQueryData(['connection-status'], { context: 'kind-gpu' })
    client.setQueryData(['version-check', getApiBase()], {})
    client.setQueryData(['capabilities'], { features: { resourceActions: true }, reviewedActions: { contractVersion: 1, actions: ALL_ACTIONS } })
    withScalers([{ kind: 'VerticalPodAutoscaler', namespace: 'ml', name: 'infer-vpa' }])
    await renderRows([])
    await render(deployment)
    await openMenu()
    await vi.waitFor(() => expect(enabled('Scale')).toBe(true))
  })

  it('disables Apply in an open scale dialog once an autoscaler controls the replicas', async () => {
    await render(deployment)
    await openMenu()
    await vi.waitFor(() => expect(enabled('Scale')).toBe(true))
    await act(async () => item('Scale')!.click())
    await vi.waitFor(() => expect(document.querySelector('button[aria-label="Increase replicas"]')).not.toBeNull())
    await act(async () => document.querySelector<HTMLButtonElement>('button[aria-label="Increase replicas"]')!.click())
    await vi.waitFor(() => expect(button('Apply')?.disabled).toBe(false))

    const url = '/api/resources/deployments/ml/infer?group=apps'
    replacements[url] = { ...(objects[url] as object), relationships: { scalers: [{ kind: 'HorizontalPodAutoscaler', namespace: 'ml', name: 'infer-hpa' }] } }
    await act(async () => client.invalidateQueries())
    await vi.waitFor(() => expect(document.querySelector('[role="dialog"]')?.textContent).toContain('controlled by HorizontalPodAutoscaler ml/infer-hpa.'))
    expect(button('Apply')?.disabled).toBe(true)
    await act(async () => button('Apply')!.click())
    expect(calls.filter((c) => c.url.endsWith('/execute'))).toHaveLength(0)
  })
})
