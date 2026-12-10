// @vitest-environment jsdom
import { act } from 'react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { RESOURCE_ACTION_IDS } from '@skyhook-io/k8s-ui'
import { getApiBase, setApiBase } from '../../api/config'
import { observeConnectionStatus, resetConnectionBindingForTest } from '../../api/connectionBinding'
import type { GPUDeviceRow } from '../../api/gpus'
import { GPUDeviceRowActions, deviceRowActionEntries, type DeviceActionInput } from './GPUDeviceRowActions'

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
