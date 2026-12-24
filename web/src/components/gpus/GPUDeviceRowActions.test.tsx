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

function node(overrides: { unschedulable?: boolean; uid?: string; annotations?: Record<string, string>; labels?: Record<string, string>; taints?: unknown[]; deletionTimestamp?: string } = {}) {
  return {
    metadata: { name: 'gpu-1', uid: overrides.uid ?? 'node-uid', annotations: overrides.annotations, labels: overrides.labels, deletionTimestamp: overrides.deletionTimestamp },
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

  it.each(['UnschedulablePendingReplacement', 'UnschedulablePendingReboot'])('keeps every entry on a node HyperPod labels %s, until a remover takes it', (value) => {
    const labels = { 'sagemaker.amazonaws.com/node-health-status': value }
    const reasons = (data: ReturnType<typeof node>) => summary(input({ node: { pending: false, error: false, data } })).map((e) => e.disabledReason)
    expect(reasons(node({ labels }))).toEqual([undefined, undefined])
    expect(reasons(node({ labels, taints: [{ key: 'karpenter.sh/disrupted', effect: 'NoSchedule' }] }))).toEqual([REMOVING, REMOVING])
  })

  it('disables only Drain while NVSentinel owns draining, and re-enables Drain on drain-failed or drain-stopped', () => {
    const quarantine = '{"checkName":"GpuMemWatch"}'
    const withMeta = (annotations: Record<string, string>, labels?: Record<string, string>) =>
      summary(input({ node: { pending: false, error: false, data: node({ unschedulable: true, annotations, labels }) } }))
    expect(withMeta({ quarantineHealthEvent: quarantine }).map((e) => [e.label, e.disabledReason])).toEqual([
      ['Uncordon', undefined],
      ['Drain', QUARANTINED],
    ])
    expect(withMeta({ quarantineHealthEvent: quarantine }, { 'dgxc.nvidia.com/nvsentinel-state': 'draining' })[1].disabledReason).toBe(QUARANTINED)
    expect(withMeta({ quarantineHealthEvent: quarantine }, { 'dgxc.nvidia.com/nvsentinel-state': 'drain-failed' })[1].disabledReason).toBeUndefined()
    expect(withMeta({ quarantineHealthEvent: quarantine }, { 'dgxc.nvidia.com/nvsentinel-state': 'drain-stopped' })[1].disabledReason).toBeUndefined()
    expect(withMeta({ quarantineHealthEvent: '[]' })[1].disabledReason).toBeUndefined()
    expect(withMeta({ quarantineHealthEvent: '' })[1].disabledReason).toBeUndefined()
    expect(withMeta({ quarantineHealthEvent: quarantine, quarantineHealthEventDryRun: 'True' })[1].disabledReason).toBeUndefined()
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

  it('never asks for access to an action the connected Radar does not advertise, even on a later open', async () => {
    setActions([RESOURCE_ACTION_IDS.nodeCordon, RESOURCE_ACTION_IDS.nodeUncordon])
    await render(deviceRow())
    await openMenu()
    await vi.waitFor(() => expect(enabled('Cordon')).toBe(true))
    await openMenu()
    const now = Date.now()
    vi.spyOn(Date, 'now').mockReturnValue(now + 60_000)
    await openMenu()
    await vi.waitFor(() => expect(calls.filter((u) => u.endsWith('/cordon/access'))).toHaveLength(2))
    expect(calls.filter((u) => u.endsWith('/drain/access'))).toHaveLength(0)
  })

  it('stops following the node once its menu closes', async () => {
    await render(deviceRow())
    await openMenu()
    await vi.waitFor(() => expect(enabled('Cordon')).toBe(true))
    await openMenu()
    const reads = () => calls.filter((u) => u === '/api/resources/nodes/_/gpu-1').length
    const before = reads()
    await act(async () => client.invalidateQueries({ queryKey: ['resource', 'nodes'] }))
    await act(async () => {})
    expect(reads()).toBe(before)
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

function drainPlan(options: { force: boolean; deleteEmptyDirData: boolean }) {
  const outcome = options.force ? 'evict' : 'skip'
  return {
    node: 'gpu-1', generatedAt: '2026-12-10T10:00:00Z', estimate: true,
    options: { ignoreDaemonSets: true, ...options },
    summary: { evict: options.force ? 1 : 0, skip: options.force ? 0 : 1, mayBlock: 0 },
    pods: [{ namespace: 'ml', name: 'train-0', outcome, reason: options.force ? 'Unmanaged pod, evicted with force' : 'Not managed by a controller', emptyDir: false, pdbChecked: true }],
    pdbsEvaluated: true,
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
  let drainPreviewDelay: Promise<void> | undefined
  let drainDetail: (parameters: { force: boolean; deleteEmptyDirData: boolean }) => unknown

  const onDrainPreview = async (parameters: { force: boolean; deleteEmptyDirData: boolean }) => {
    await drainPreviewDelay
    return Response.json(nodePreview(RESOURCE_ACTION_IDS.nodeDrain, 'node-uid', 'Drain Node gpu-1.', false, true, {
      detail: drainDetail(parameters) as Record<string, unknown>,
      warnings: parameters.force ? [] : [{ code: 'pods_left_on_node', severity: 'warn', message: 'The drain would leave pods on the node.' }],
    }))
  }

  beforeEach(() => {
    originalApiBase = getApiBase()
    setApiBase('/api')
    calls = []
    nodeObject = node()
    onExecute = undefined
    drainPreviewDelay = undefined
    drainDetail = (parameters) => drainPlan(parameters)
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
      if (url.endsWith('/drain/preview')) return onDrainPreview(body.parameters)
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

  const checkbox = (text: string) =>
    [...(dialog()?.querySelectorAll('label') ?? [])].find((l) => l.textContent?.startsWith(text))!.querySelector('input')!

  async function openDrain() {
    await renderRows([deviceRow()])
    await choose('Drain')
    await vi.waitFor(() => expect(dialog()?.textContent).toContain('ml/train-0'))
  }

  it('shows the plan from the preview with its options off, and drains as a disruptive action', async () => {
    await openDrain()
    expect(dialog()?.textContent).toContain('0 pods to evict')
    expect(dialog()?.textContent).toContain('The drain would leave pods on the node.')
    expect(checkbox('Force').checked).toBe(false)
    expect(checkbox('Delete emptyDir data').checked).toBe(false)
    expect(calls.find((c) => c.url.endsWith('/drain/preview'))?.body?.parameters).toEqual({ force: false, deleteEmptyDirData: false })
    await vi.waitFor(() => expect(button('Drain')?.disabled).toBe(false))
    await act(async () => button('Drain')!.click())
    await vi.waitFor(() => expect(showApiSuccess).toHaveBeenCalledWith('Node drained'))
    expect(calls.find((c) => c.url.endsWith('/drain/execute'))?.body?.parameters).toEqual({ force: false, deleteEmptyDirData: false })
  })

  it('previews again when force changes and keeps Drain disabled until the new plan arrives', async () => {
    await openDrain()
    let release!: () => void
    drainPreviewDelay = new Promise((resolve) => { release = resolve })
    await act(async () => checkbox('Force').click())
    await vi.waitFor(() => expect(calls.filter((c) => c.url.endsWith('/drain/preview')).at(-1)?.body?.parameters).toEqual({ force: true, deleteEmptyDirData: false }))
    expect(button('Drain')?.disabled).toBe(true)
    await act(async () => release())
    await vi.waitFor(() => expect(dialog()?.textContent).toContain('1 pod to evict'))
    await vi.waitFor(() => expect(button('Drain')?.disabled).toBe(false))
  })

  it('says when the evictions were accepted but their deletion is not confirmed', async () => {
    onExecute = () => Response.json({ executionId: calls.at(-1)!.body!.executionId, outcome: 'accepted' }, { status: 202 })
    await openDrain()
    await vi.waitFor(() => expect(button('Drain')?.disabled).toBe(false))
    await act(async () => button('Drain')!.click())
    await vi.waitFor(() => expect(showApiSuccess).toHaveBeenCalledWith('Drain accepted', "Pod deletion not yet confirmed. Check the node's pods."))
  })

  it('locks an uncertain drain in the dialog with the server\'s message', async () => {
    onExecute = () =>
      Response.json({ code: 'dispatch_unknown', message: 'Pods still on the node: ml/train-0. The node stays cordoned.', retry: 'none', dispatch: 'unknown' }, { status: 503 })
    await openDrain()
    await vi.waitFor(() => expect(button('Drain')?.disabled).toBe(false))
    await act(async () => button('Drain')!.click())
    await vi.waitFor(() => expect(dialog()?.textContent).toContain('Pods still on the node: ml/train-0. The node stays cordoned.'))
    expect(button('Drain')?.disabled ?? true).toBe(true)
    expect(showApiSuccess).not.toHaveBeenCalled()
  })

  it('keeps the drain dialog open with the reason when the node was replaced', async () => {
    onExecute = () => {
      nodeObject = node({ uid: 'node-uid-new' })
      return Response.json({ code: 'target_replaced', message: 'The object was replaced.', retry: 'none', dispatch: 'not_dispatched' }, { status: 409 })
    }
    await openDrain()
    await vi.waitFor(() => expect(button('Drain')?.disabled).toBe(false))
    await act(async () => button('Drain')!.click())
    await vi.waitFor(() => expect(calls.filter((c) => c.url === '/api/resources/nodes/_/gpu-1').length).toBeGreaterThan(1))
    await act(async () => {})
    await vi.waitFor(() => expect(document.body.textContent).toContain('Target changed'))
    expect(dialog()).not.toBeNull()
  })

  it('blocks an open Drain when NVSentinel quarantines the node, and an open Cordon when the node starts being removed', async () => {
    await openDrain()
    await vi.waitFor(() => expect(button('Drain')?.disabled).toBe(false))
    nodeObject = node({ annotations: { quarantineHealthEvent: '{"checkName":"GpuMemWatch"}' } })
    await act(async () => client.invalidateQueries({ queryKey: ['resource', 'nodes'] }))
    await vi.waitFor(() => expect(button('Drain')?.disabled).toBe(true))
    expect(dialog()?.textContent).toContain(QUARANTINED)
    await act(async () => button('Cancel')!.click())

    nodeObject = node()
    await act(async () => client.invalidateQueries({ queryKey: ['resource', 'nodes'] }))
    await choose('Cordon')
    await vi.waitFor(() => expect(button('Cordon')?.disabled).toBe(false))
    nodeObject = node({ taints: [{ key: 'karpenter.sh/disrupted', effect: 'NoSchedule' }] })
    await act(async () => client.invalidateQueries({ queryKey: ['resource', 'nodes'] }))
    await vi.waitFor(() => expect(button('Cordon')?.disabled).toBe(true))
    expect(dialog()?.textContent).toContain(REMOVING)
  })

  it('retries a failed drain preview in place with the same options', async () => {
    let failures = 1
    const fetchMock = vi.mocked(fetch)
    const base = fetchMock.getMockImplementation()!
    fetchMock.mockImplementation(async (input, init) => {
      if (String(input).endsWith('/drain/preview') && failures-- > 0) {
        calls.push({ url: String(input) })
        return Response.json({ code: 'unavailable', message: 'The API server timed out.', retry: 'safe', dispatch: 'not_dispatched' }, { status: 503 })
      }
      return base(input, init)
    })
    await renderRows([deviceRow()])
    await choose('Drain')
    await vi.waitFor(() => expect(button('Try again')).toBeDefined())
    expect(button('Drain')?.disabled).toBe(true)
    await act(async () => button('Try again')!.click())
    await vi.waitFor(() => expect(dialog()?.textContent).toContain('ml/train-0'))
    await vi.waitFor(() => expect(button('Drain')?.disabled).toBe(false))
    expect(calls.filter((c) => c.url.endsWith('/drain/preview')).at(-1)?.body?.parameters).toEqual({ force: false, deleteEmptyDirData: false })
  })

  it.each([
    ['missing', () => undefined],
    ['malformed', () => ({ node: 'gpu-1', pods: 'nope' })],
  ])('says it could not read a %s drain plan and keeps Drain disabled', async (_name, detail) => {
    drainDetail = detail
    await renderRows([deviceRow()])
    await choose('Drain')
    await vi.waitFor(() => expect(dialog()?.textContent).toContain('Could not read the drain plan'))
    expect(button('Drain')?.disabled).toBe(true)
  })
})
