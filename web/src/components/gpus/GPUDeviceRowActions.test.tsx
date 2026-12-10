// @vitest-environment jsdom
import { act } from 'react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { MemoryRouter } from 'react-router-dom'
import { RESOURCE_ACTION_IDS, type ResourceActionPreviewResponse } from '@skyhook-io/k8s-ui'
import { getApiBase, setApiBase } from '../../api/config'
import { observeConnectionStatus, resetConnectionBindingForTest } from '../../api/connectionBinding'
import type { GPUDeviceRow } from '../../api/gpus'
import { showApiNotice, showApiSuccess } from '../ui/Toast'
import { GPUDeviceRowActions, deviceRowActionEntries, useGPUDeviceActionDialog, type DeviceActionInput } from './GPUDeviceRowActions'
import { GPUDevices } from './GPUDevices'

vi.mock('../ui/Toast', async (importOriginal) => {
  const actual = await importOriginal<typeof import('../ui/Toast')>()
  return { ...actual, showApiSuccess: vi.fn(), showApiError: vi.fn(), showApiNotice: vi.fn() }
})

;(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true

const NODE_ACTIONS = [RESOURCE_ACTION_IDS.nodeCordon, RESOURCE_ACTION_IDS.nodeUncordon, RESOURCE_ACTION_IDS.nodeDrain]

const REMOVING = 'This node is being removed; its remover keeps Pods off it and drains it.'
const QUARANTINED = 'NVSentinel quarantined this node; its node-drainer evacuates it.'
const REPLACED = 'A different node now has this name. Wait for the list to refresh.'
const NO_READ = "You don't have permission to read this node."

function node(overrides: { unschedulable?: boolean; uid?: string; annotations?: Record<string, string>; taints?: unknown[]; deletionTimestamp?: string } = {}) {
  return {
    metadata: { name: 'gpu-1', uid: overrides.uid ?? 'node-uid', annotations: overrides.annotations, deletionTimestamp: overrides.deletionTimestamp },
    spec: { unschedulable: overrides.unschedulable, taints: overrides.taints },
    status: { conditions: [{ type: 'Ready', status: 'True' }] },
  }
}

const allowed = { pending: false, value: 'allowed' }

function input(overrides: Partial<DeviceActionInput> = {}): DeviceActionInput {
  return {
    supported: { cordon: true, uncordon: true, drain: true },
    nodeReadOnly: false,
    rowUid: 'node-uid',
    rowUnschedulable: false,
    node: { pending: false, error: false, data: node() },
    toggleAccess: allowed,
    drainAccess: allowed,
    ...overrides,
  }
}

const summary = (i: DeviceActionInput) =>
  deviceRowActionEntries(i).map((e) => ({ label: e.label, disabledReason: e.disabledReason, pending: !!e.pending, danger: !!e.danger }))

describe('deviceRowActionEntries', () => {
  it('offers Cordon then Drain on a schedulable node, and Uncordon then Drain on a cordoned one', () => {
    expect(summary(input())).toEqual([
      { label: 'Cordon', disabledReason: undefined, pending: false, danger: false },
      { label: 'Drain', disabledReason: undefined, pending: false, danger: true },
    ])
    expect(summary(input({ node: { pending: false, error: false, data: node({ unschedulable: true }) } })).map((e) => e.label)).toEqual(['Uncordon', 'Drain'])
  })

  it('labels the entry from the row until the node is read, then from the node', () => {
    const pendingNode = { pending: true, error: false }
    expect(summary(input({ rowUnschedulable: true, node: pendingNode }))).toEqual([
      { label: 'Uncordon', disabledReason: undefined, pending: true, danger: false },
      { label: 'Drain', disabledReason: undefined, pending: true, danger: true },
    ])
    expect(summary(input({ rowUnschedulable: false, node: { pending: false, error: false, data: node({ unschedulable: true }) } }))[0].label).toBe('Uncordon')
  })

  it.each([
    ['deleted', node({ deletionTimestamp: '2026-12-10T10:00:00Z' })],
    ['marked by the Cluster Autoscaler', node({ taints: [{ key: 'ToBeDeletedByClusterAutoscaler', value: '1765360800', effect: 'NoSchedule' }] })],
    ['disrupted by Karpenter', node({ taints: [{ key: 'karpenter.sh/disrupted', effect: 'NoSchedule' }] })],
  ])('disables every entry on a node being removed (%s)', (_name, data) => {
    const entries = summary(input({ node: { pending: false, error: false, data } }))
    expect(entries.map((e) => e.disabledReason)).toEqual([REMOVING, REMOVING])
  })

  it('disables only Drain while NVSentinel holds an active quarantine', () => {
    const quarantine = '{"checkName":"GpuMemWatch"}'
    const withAnnotations = (annotations: Record<string, string>) =>
      summary(input({ node: { pending: false, error: false, data: node({ unschedulable: true, annotations }) } }))
    expect(withAnnotations({ quarantineHealthEvent: quarantine }).map((e) => [e.label, e.disabledReason])).toEqual([
      ['Uncordon', undefined],
      ['Drain', QUARANTINED],
    ])
    expect(withAnnotations({ quarantineHealthEvent: '[]' })[1].disabledReason).toBeUndefined()
    expect(withAnnotations({ quarantineHealthEvent: '' })[1].disabledReason).toBeUndefined()
    expect(withAnnotations({ quarantineHealthEvent: quarantine, quarantineHealthEventDryRun: 'True' })[1].disabledReason).toBeUndefined()
  })

  it('refuses a node replaced under the same name, and binds by name when the row has no UID', () => {
    expect(summary(input({ rowUid: 'old-uid' })).map((e) => e.disabledReason)).toEqual([REPLACED, REPLACED])
    expect(summary(input({ rowUid: undefined })).map((e) => e.disabledReason)).toEqual([undefined, undefined])
  })

  it('disables every entry without reading when the node cannot be opened', () => {
    expect(summary(input({ nodeReadOnly: true, node: { pending: true, error: false }, toggleAccess: { pending: true }, drainAccess: { pending: true } }))).toEqual([
      { label: 'Cordon', disabledReason: NO_READ, pending: false, danger: false },
      { label: 'Drain', disabledReason: NO_READ, pending: false, danger: true },
    ])
  })

  it('reflects each access state', () => {
    expect(summary(input({ toggleAccess: { pending: true } }))[0].pending).toBe(true)
    expect(summary(input({ toggleAccess: { pending: false, value: 'denied' } }))[0].disabledReason).toBe("You don't have permission to cordon this node.")
    expect(summary(input({ drainAccess: { pending: false } }))[1].disabledReason).toBe("Couldn't check your permission to drain this node.")
    expect(summary(input({ node: { pending: false, error: true } })).map((e) => e.disabledReason)).toEqual([
      "Couldn't read this resource to cordon it.",
      "Couldn't read this resource to drain it.",
    ])
  })

  it('leaves out what the connected Radar does not advertise', () => {
    expect(summary(input({ supported: { cordon: false, uncordon: false, drain: false } }))).toEqual([])
    expect(summary(input({ supported: { cordon: true, uncordon: true, drain: false } })).map((e) => e.label)).toEqual(['Cordon'])
    expect(summary(input({ supported: { cordon: true, uncordon: true, drain: true } })).map((e) => e.label)).toEqual(['Cordon', 'Drain'])
  })
})

function deviceRow(overrides: Partial<GPUDeviceRow> = {}): GPUDeviceRow {
  return {
    id: 'gpu-1/nvidia.com/gpu', nodeName: 'gpu-1', nodeUid: 'node-uid', nodeAccessible: true,
    classId: 'c', family: 'gpu', vendor: 'nvidia', product: 'NVIDIA-L4', sharing: 'exclusive', resourceKey: 'nvidia.com/gpu',
    unit: 'gpu', unitLabel: 'GPUs', allocatable: { value: 4, certainty: 'exact' }, requested: { value: 0, certainty: 'exact' },
    pods: { value: 0, certainty: 'exact' }, nodeReady: true, unschedulable: false, issues: [],
    ...overrides,
  } as GPUDeviceRow
}

describe('GPUDeviceRowActions', () => {
  let host: HTMLDivElement
  let root: Root
  let client: QueryClient
  let calls: string[]
  let originalApiBase: string

  const setActions = (actions: string[]) =>
    client.setQueryData(['capabilities'], { features: { resourceActions: true }, reviewedActions: { contractVersion: 1, actions } })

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
    client.setQueryData(['connection-status'], { context: 'kind-gpu' })
    client.setQueryData(['version-check', getApiBase()], {})
    setActions(NODE_ACTIONS)
    vi.stubGlobal('fetch', vi.fn<typeof fetch>(async (input) => {
      const url = String(input)
      calls.push(url)
      if (url.endsWith('/access')) return Response.json({ access: 'allowed' })
      if (url === '/api/resources/nodes/_/gpu-1') return Response.json({ resource: node() })
      return Response.json({ error: 'not found' }, { status: 404 })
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

  const render = (row: GPUDeviceRow, nodeReadOnly = false) =>
    act(async () =>
      root.render(
        <QueryClientProvider client={client}>
          <GPUDeviceRowActions row={row} nodeReadOnly={nodeReadOnly} onStart={() => {}} />
        </QueryClientProvider>,
      ))
  const trigger = () => document.querySelector<HTMLButtonElement>('button[aria-haspopup="menu"]')
  const openMenu = () => act(async () => trigger()!.click())
  const item = (label: string) =>
    [...document.querySelectorAll<HTMLButtonElement>('[role="menuitem"]')].find((b) => b.textContent?.trim() === label)
  const enabled = (label: string) => {
    const b = item(label)
    return !!b && !b.disabled && b.getAttribute('aria-disabled') !== 'true'
  }

  it('reads nothing until the menu opens, then reads the node and asks for access', async () => {
    await render(deviceRow())
    expect(calls).toHaveLength(0)
    await openMenu()
    await vi.waitFor(() => expect(enabled('Cordon')).toBe(true))
    await vi.waitFor(() => expect(enabled('Drain')).toBe(true))
    expect(calls).toContain('/api/resources/nodes/_/gpu-1')
    expect(calls.filter((u) => u.endsWith('/access')).sort()).toEqual([
      '/api/resource-actions/core/Node/cordon/access',
      '/api/resource-actions/core/Node/drain/access',
    ])
  })

  it('shows no menu on rows with no readable node', async () => {
    await render(deviceRow({ nodeName: '', poolName: 'fabric-pool', nodeUid: undefined }))
    expect(trigger()).toBeNull()
    await render(deviceRow({ nodeAccessible: false, nodeUid: undefined }))
    expect(trigger()).toBeNull()
  })

  it('leaves Drain out on a Radar that only advertises cordon and uncordon, and the menu out on one with none', async () => {
    setActions([RESOURCE_ACTION_IDS.nodeCordon, RESOURCE_ACTION_IDS.nodeUncordon])
    await render(deviceRow())
    await openMenu()
    await vi.waitFor(() => expect(enabled('Cordon')).toBe(true))
    expect(item('Drain')).toBeUndefined()

    setActions([RESOURCE_ACTION_IDS.podEvict])
    await render(deviceRow({ id: 'other' }))
    expect(trigger()).toBeNull()
  })

  it('disables the entries without any read when the node cannot be opened', async () => {
    await render(deviceRow(), true)
    await openMenu()
    expect(item('Cordon')?.disabled || item('Cordon')?.getAttribute('aria-disabled') === 'true').toBe(true)
    expect(document.body.textContent).toContain(NO_READ)
    expect(calls).toHaveLength(0)
  })
})

function nodePreview(actionId: string, uid: string, summary: string, before: unknown, after: unknown, extra: Partial<ResourceActionPreviewResponse> = {}): ResourceActionPreviewResponse {
  return {
    actionId,
    actionVersion: 1,
    target: { name: 'gpu-1', uid, apiVersion: 'v1' },
    previewedAs: { user: 'alice@example.com' },
    summary,
    changes: [{ object: { apiVersion: 'v1', kind: 'Node', name: 'gpu-1', uid }, changeType: 'update', deltas: [{ path: '/spec/unschedulable', before, after }] }],
    facts: {},
    warnings: [],
    fromPreview: { digest: `v1:sha256:${'b'.repeat(64)}`, actionVersion: 1, apiVersion: 'v1', preconditions: [{ strategy: 'resource_version', uid, resourceVersion: '7' }] },
    ...extra,
  }
}

function DeviceList({ rows }: { rows: GPUDeviceRow[] }) {
  const actions = useGPUDeviceActionDialog()
  return (
    <>
      {rows.map((r) => <div key={r.id}><GPUDeviceRowActions row={r} nodeReadOnly={false} onStart={actions.start} /></div>)}
      {actions.dialog}
    </>
  )
}

describe('GPU Devices node action dialogs', () => {
  let host: HTMLDivElement
  let root: Root
  let client: QueryClient
  let calls: Array<{ url: string; body?: Record<string, unknown> }>
  let originalApiBase: string
  let nodeObject: ReturnType<typeof node>
  let onExecute: (() => Response) | undefined
  let devicesResponse: Record<string, unknown>

  beforeEach(() => {
    originalApiBase = getApiBase()
    setApiBase('/api')
    calls = []
    nodeObject = node()
    onExecute = undefined
    devicesResponse = {
      context: 'kind-gpu', generatedAt: new Date().toISOString(), discovered: true, items: [deviceRow()], total: 1, limit: 50, offset: 0,
      hasMore: false, classes: [], coverage: { nodes: { state: 'full' } },
    }
    resetConnectionBindingForTest()
    observeConnectionStatus({ connectionId: 'conn-1' })
    host = document.createElement('div')
    document.body.appendChild(host)
    root = createRoot(host)
    client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })
    client.setQueryData(['connection-status'], { context: 'kind-gpu' })
    client.setQueryData(['version-check', getApiBase()], {})
    client.setQueryData(['capabilities'], {
      features: { resourceActions: true, gpuWorkspace: true },
      reviewedActions: { contractVersion: 1, actions: NODE_ACTIONS },
    })
    vi.stubGlobal('fetch', vi.fn<typeof fetch>(async (input, init) => {
      const url = String(input)
      const body = typeof init?.body === 'string' ? JSON.parse(init.body) : undefined
      calls.push({ url, body })
      if (url.endsWith('/access')) return Response.json({ access: 'allowed' })
      if (url.endsWith('/cordon/preview')) return Response.json(nodePreview(RESOURCE_ACTION_IDS.nodeCordon, 'node-uid', 'Cordon Node gpu-1.', false, true))
      if (url.endsWith('/uncordon/preview')) return Response.json(nodePreview(RESOURCE_ACTION_IDS.nodeUncordon, 'node-uid', 'Uncordon Node gpu-1.', true, false))
      if (url.endsWith('/execute')) return onExecute?.() ?? Response.json({ executionId: body.executionId, outcome: 'applied' })
      if (url === '/api/resources/nodes/_/gpu-1') return Response.json({ resource: nodeObject })
      if (url.startsWith('/api/gpus/devices')) return Response.json(devicesResponse)
      return Response.json({ error: 'not found' }, { status: 404 })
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

  const renderRows = (rows: GPUDeviceRow[]) =>
    act(async () => root.render(<QueryClientProvider client={client}><DeviceList rows={rows} /></QueryClientProvider>))
  const trigger = () => document.querySelector<HTMLButtonElement>('button[aria-haspopup="menu"]')
  const openMenu = () => act(async () => trigger()!.click())
  const item = (label: string) =>
    [...document.querySelectorAll<HTMLButtonElement>('[role="menuitem"]')].find((b) => b.textContent?.trim() === label)
  const enabled = (label: string) => {
    const b = item(label)
    return !!b && !b.disabled && b.getAttribute('aria-disabled') !== 'true'
  }
  const dialog = () => document.querySelector('[role="dialog"]')
  const button = (label: string) => [...(dialog()?.querySelectorAll<HTMLButtonElement>('button') ?? [])].find((b) => b.textContent?.trim() === label)

  async function choose(label: string) {
    await openMenu()
    await vi.waitFor(() => expect(enabled(label)).toBe(true))
    await act(async () => item(label)!.click())
  }

  it('previews a cordon at once and applies it bound to the node it previewed', async () => {
    await renderRows([deviceRow()])
    await choose('Cordon')
    await vi.waitFor(() => expect(button('Cordon')?.disabled).toBe(false))
    expect(dialog()?.textContent).toContain('/spec/unschedulable')
    expect(calls.find((c) => c.url.endsWith('/cordon/preview'))?.body).toEqual({ target: { name: 'gpu-1' }, parameters: {} })
    await act(async () => button('Cordon')!.click())
    await vi.waitFor(() => expect(showApiSuccess).toHaveBeenCalledWith('Node cordoned'))
    const execute = calls.find((c) => c.url.endsWith('/cordon/execute'))!.body!
    expect(execute.target).toEqual({ name: 'gpu-1' })
    expect(execute.fromPreview).toEqual(nodePreview(RESOURCE_ACTION_IDS.nodeCordon, 'node-uid', '', false, true).fromPreview)
  })

  it('shows the "already" message when the cordon changed nothing', async () => {
    onExecute = () => Response.json({ executionId: calls.at(-1)!.body!.executionId, outcome: 'noop' })
    await renderRows([deviceRow()])
    await choose('Cordon')
    await vi.waitFor(() => expect(button('Cordon')?.disabled).toBe(false))
    await act(async () => button('Cordon')!.click())
    await vi.waitFor(() => expect(showApiNotice).toHaveBeenCalledWith('Node already cordoned', undefined, 'info'))
  })

  it('notes that NVSentinel may cordon the node again when uncordoning a quarantined node', async () => {
    nodeObject = node({ unschedulable: true, annotations: { quarantineHealthEvent: '{"checkName":"GpuMemWatch"}' } })
    await renderRows([deviceRow({ unschedulable: true })])
    await choose('Uncordon')
    await vi.waitFor(() => expect(button('Uncordon')?.disabled).toBe(false))
    expect(dialog()?.textContent).toContain('NVSentinel quarantined this node and may cordon it again while the fault lasts.')
  })

  it('keeps the dialog open with the reason when the node was replaced', async () => {
    onExecute = () => {
      nodeObject = node({ uid: 'node-uid-new' })
      return Response.json({ code: 'target_replaced', message: 'The object was replaced.', retry: 'none', dispatch: 'not_dispatched' }, { status: 409 })
    }
    await renderRows([deviceRow()])
    await choose('Cordon')
    await vi.waitFor(() => expect(button('Cordon')?.disabled).toBe(false))
    await act(async () => button('Cordon')!.click())
    await vi.waitFor(() => expect(calls.filter((c) => c.url === '/api/resources/nodes/_/gpu-1').length).toBeGreaterThan(1))
    await act(async () => {})
    await vi.waitFor(() => expect(document.body.textContent).toContain('Target changed'))
    expect(dialog()).not.toBeNull()
    expect(showApiSuccess).not.toHaveBeenCalled()
  })

  it('keeps an open dialog, and can still apply it, after its row leaves the list', async () => {
    await renderRows([deviceRow()])
    await choose('Cordon')
    await vi.waitFor(() => expect(button('Cordon')?.disabled).toBe(false))
    await renderRows([])
    expect(dialog()).not.toBeNull()
    await act(async () => button('Cordon')!.click())
    await vi.waitFor(() => expect(showApiSuccess).toHaveBeenCalledWith('Node cordoned'))
    expect(dialog()).toBeNull()
  })

  it('keeps the dialog when the Devices list switches to its undiscovered screen', async () => {
    await act(async () =>
      root.render(
        <QueryClientProvider client={client}>
          <MemoryRouter initialEntries={['/gpus/devices']}>
            <GPUDevices onInspect={() => {}} inspected={null} />
          </MemoryRouter>
        </QueryClientProvider>,
      ))
    await vi.waitFor(() => expect(trigger()).not.toBeNull())
    await choose('Cordon')
    await vi.waitFor(() => expect(button('Cordon')?.disabled).toBe(false))
    devicesResponse = { ...devicesResponse, discovered: false, items: [], total: 0 }
    await act(async () => client.invalidateQueries({ queryKey: ['gpus', 'devices'] }))
    await vi.waitFor(() => expect(document.body.textContent).toContain('No GPUs detected'))
    expect(dialog()).not.toBeNull()
    expect(button('Cordon')?.disabled).toBe(false)
  })
})
