// @vitest-environment jsdom
import { act } from 'react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { ResourceActionsBar, type Capabilities, type PodEvictPreview } from '@skyhook-io/k8s-ui'
import { observeConnectionStatus, resetConnectionBindingForTest } from '../../api/connectionBinding'
import { supportsPodEvictAction } from '../../api/podEvict'
import { isPodEvictEligible, PodEvictAction, type PodEvictTarget } from './PodEvictAction'

let mockCapabilities: Partial<Capabilities> = {
  reviewedActions: {
    contractVersion: 1,
    actions: ['apps/Deployment/scale', 'core/Pod/evict'],
  },
}

vi.mock('../../contexts/CapabilitiesContext', () => ({
  useCapabilitiesContext: () => mockCapabilities,
}))
vi.mock('../../context/ConnectionContext', () => ({
  useConnection: () => ({ connection: { context: 'prod-cluster' } }),
}))
vi.mock('../ui/Toast', () => ({
  showApiSuccess: vi.fn(),
  showApiError: vi.fn(),
  showApiNotice: vi.fn(),
}))

;(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true

const PREVIEW_TOKEN = '3'.repeat(64)
const REFRESHED_TOKEN = '4'.repeat(64)

const basePod: PodEvictTarget = {
  apiVersion: 'v1',
  kind: 'Pod',
  metadata: {
    namespace: 'shop',
    name: 'checkout-0',
    uid: 'pod-uid-3',
    ownerReferences: [{ kind: 'ReplicaSet', name: 'checkout-6f8b9c7d5', controller: true }],
  },
  spec: { nodeName: 'node-a', volumes: [] },
  status: { phase: 'Running' },
}

function makePreview(overrides?: Partial<PodEvictPreview>): PodEvictPreview {
  return {
    actionId: 'core/Pod/evict',
    target: {
      group: '',
      kind: 'Pod',
      namespace: 'shop',
      name: 'checkout-0',
      uid: 'pod-uid-3',
      resourceVersion: '1205',
    },
    previewToken: PREVIEW_TOKEN,
    change: {
      controller: { kind: 'ReplicaSet', name: 'checkout-6f8b9c7d5' },
      nodeName: 'node-a',
      disruption: {
        podDisruptionBudgets: ['checkout-pdb'],
      },
    },
    ...overrides,
  }
}

let root: Root | undefined
let client: QueryClient

function renderEvict(pod: PodEvictTarget = basePod, canEvict = true, existingClient = new QueryClient()) {
  client = existingClient
  const host = document.createElement('div')
  document.body.append(host)
  root = createRoot(host)
  act(() => {
    root!.render(
      <QueryClientProvider client={client}>
        <ResourceActionsBar
          resource={{ kind: 'pods', namespace: pod.metadata?.namespace ?? '', name: pod.metadata?.name ?? '' }}
          data={pod}
          onDelete={vi.fn()}
          podEvictAction={<PodEvictAction pod={pod} canEvict={canEvict} />}
        />
      </QueryClientProvider>,
    )
  })
}

afterEach(() => {
  if (root) {
    act(() => root!.unmount())
    root = undefined
  }
  document.body.replaceChildren()
  resetConnectionBindingForTest()
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
  mockCapabilities = {
    reviewedActions: {
      contractVersion: 1,
      actions: ['apps/Deployment/scale', 'core/Pod/evict'],
    },
  }
})

function buttonsByText(label: string) {
  return [...document.querySelectorAll('button')].filter(b => b.textContent?.trim() === label)
}

function deleteButtons() {
  return [...document.querySelectorAll('button[aria-label="Delete resource"]')]
}

async function flush() {
  await act(async () => {
    await Promise.resolve()
    await Promise.resolve()
  })
}

describe('PodEvictAction', () => {
  it('gates visibility on reviewedActions contract, podEvict permission, and supported Pod states while preserving Delete', () => {
    expect(supportsPodEvictAction(undefined)).toBe(false)
    expect(supportsPodEvictAction({ contractVersion: 2, actions: ['core/Pod/evict'] })).toBe(false)
    expect(supportsPodEvictAction({ contractVersion: 1, actions: ['apps/Deployment/scale'] })).toBe(false)
    expect(supportsPodEvictAction({ contractVersion: 1, actions: ['core/Pod/evict'] })).toBe(true)

    expect(isPodEvictEligible(basePod)).toBe(true)
    expect(isPodEvictEligible({ ...basePod, metadata: { ...basePod.metadata, ownerReferences: [] } })).toBe(false)
    expect(isPodEvictEligible({ ...basePod, metadata: { ...basePod.metadata, deletionTimestamp: '2026-11-28T00:00:00Z' } })).toBe(false)
    expect(isPodEvictEligible({ ...basePod, status: { phase: 'Succeeded' } })).toBe(false)
    expect(isPodEvictEligible({ ...basePod, metadata: { ...basePod.metadata, annotations: { 'kubernetes.io/config.mirror': 'abc' } } })).toBe(false)
    expect(isPodEvictEligible({ ...basePod, spec: { volumes: [{ emptyDir: {} }] } })).toBe(false)

    // Older agent lacking reviewedActions hides Evict Pod while preserving Delete.
    mockCapabilities = {}
    renderEvict(basePod, true)
    expect(buttonsByText('Evict Pod')).toHaveLength(0)
    expect(deleteButtons()).toHaveLength(1)

    // Missing pods/eviction permission hides Evict Pod while preserving Delete.
    act(() => root!.unmount())
    mockCapabilities = { reviewedActions: { contractVersion: 1, actions: ['core/Pod/evict'] } }
    renderEvict(basePod, false)
    expect(buttonsByText('Evict Pod')).toHaveLength(0)
    expect(deleteButtons()).toHaveLength(1)
  })

  it('previews, confirms with live UID/token only (no requireUserIdentity), reports Eviction accepted, invalidates queries, and never leaks previewToken', async () => {
    const fetchMock = vi.fn()
      .mockResolvedValueOnce(new Response(JSON.stringify(makePreview()), { status: 200 }))
      .mockResolvedValueOnce(new Response(JSON.stringify({
        actionId: 'core/Pod/evict',
        target: makePreview().target,
        outcome: 'accepted',
        result: { accepted: true },
      }), { status: 200 }))
    vi.stubGlobal('fetch', fetchMock)
    const logSpy = vi.spyOn(console, 'log').mockImplementation(() => {})
    const warnSpy = vi.spyOn(console, 'warn').mockImplementation(() => {})
    const errSpy = vi.spyOn(console, 'error').mockImplementation(() => {})
    observeConnectionStatus({ connectionId: 'conn-1' })

    const qc = new QueryClient()
    const invalidateSpy = vi.spyOn(qc, 'invalidateQueries')
    renderEvict(basePod, true, qc)

    // Launcher appears alongside Delete.
    expect(deleteButtons()).toHaveLength(1)
    const launcher = buttonsByText('Evict Pod')[0]
    expect(launcher).toBeDefined()
    act(() => launcher.click())
    await flush()

    expect(fetchMock).toHaveBeenCalledTimes(1)
    const [prevUrl, prevInit] = fetchMock.mock.calls[0] as [string, RequestInit]
    expect(prevUrl).toBe('/api/resource-actions/preview')
    expect(new Headers(prevInit.headers).get('X-Radar-Connection')).toBe('conn-1')
    expect(JSON.parse(String(prevInit.body))).toEqual({
      actionId: 'core/Pod/evict',
      target: { namespace: 'shop', name: 'checkout-0' },
    })

    // Dialog shows specific Pod, namespace, controller, disruption note, and NEVER leaks previewToken.
    const bodyText = document.body.textContent ?? ''
    expect(bodyText).toContain('shop/checkout-0')
    expect(bodyText).toContain('ReplicaSet')
    expect(bodyText).toContain('checkout-6f8b9c7d5')
    expect(bodyText).toContain('checkout-pdb')
    expect(bodyText).toContain('interrupt the workload')
    expect(bodyText).toContain('controller determines what happens next')
    expect(bodyText).not.toContain('Job to fail')
    expect(document.body.innerHTML).not.toContain(PREVIEW_TOKEN)

    // Confirm button in dialog is the second "Evict Pod" button (after launcher).
    const confirmBtn = buttonsByText('Evict Pod').at(-1)!
    expect(confirmBtn.disabled).toBe(false)
    act(() => confirmBtn.click())
    await flush()

    expect(fetchMock).toHaveBeenCalledTimes(2)
    const [execUrl, execInit] = fetchMock.mock.calls[1] as [string, RequestInit]
    expect(execUrl).toBe('/api/resource-actions/execute')
    const execBody = JSON.parse(String(execInit.body)) as Record<string, unknown>
    expect(execBody).toEqual({
      actionId: 'core/Pod/evict',
      target: { namespace: 'shop', name: 'checkout-0' },
      review: {
        uid: 'pod-uid-3',
        token: PREVIEW_TOKEN,
      },
    })
    expect(execBody).not.toHaveProperty('requireUserIdentity')

    expect(document.body.textContent).toContain('Eviction accepted')
    expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: ['resources', 'pods'] })
    expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: ['resource', 'pods', 'shop', 'checkout-0'] })
    expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: ['topology'] })

    for (const spy of [logSpy, warnSpy, errSpy]) {
      for (const call of spy.mock.calls) {
        expect(JSON.stringify(call)).not.toContain(PREVIEW_TOKEN)
      }
    }
    expect(localStorage.length).toBe(0)
    expect(sessionStorage.length).toBe(0)
  })

  it('explains temporary PDB refusal, stale refresh on the same UID, already gone, and unknown outcome lock in place', async () => {
    // 1. PDB temporary refusal (429) vs stale refresh on the SAME UID (409 -> refresh -> new RV/token).
    const refreshedPreview = makePreview({
      target: {
        group: '',
        kind: 'Pod',
        namespace: 'shop',
        name: 'checkout-0',
        uid: 'pod-uid-3',
        resourceVersion: '1220',
      },
      previewToken: REFRESHED_TOKEN,
    })
    const fetchMock = vi.fn()
      .mockResolvedValueOnce(new Response(JSON.stringify(makePreview()), { status: 200 }))
      .mockResolvedValueOnce(new Response(JSON.stringify({
        error: 'Cannot evict pod due to checkout-pdb',
        error_code: 'pod_eviction_pdb_blocked',
      }), { status: 429 }))
      .mockResolvedValueOnce(new Response(JSON.stringify({
        error: 'the pod changed before eviction could apply',
        error_code: 'workload_changed',
      }), { status: 409 }))
      .mockResolvedValueOnce(new Response(JSON.stringify(refreshedPreview), { status: 200 }))
      .mockResolvedValueOnce(new Response(JSON.stringify({
        error: 'Kubernetes did not confirm whether the eviction was accepted',
        error_code: 'workload_action_unconfirmed',
      }), { status: 502 }))
    vi.stubGlobal('fetch', fetchMock)

    const qc = new QueryClient()
    renderEvict(basePod, true, qc)
    act(() => buttonsByText('Evict Pod')[0].click())
    await flush()

    // Submit -> PDB 429 explained in place.
    act(() => buttonsByText('Evict Pod').at(-1)!.click())
    await flush()
    expect(document.body.textContent).toContain('Eviction temporarily refused by PodDisruptionBudget')

    // Retry -> Stale 409 shows Refresh preview button.
    act(() => buttonsByText('Evict Pod').at(-1)!.click())
    await flush()
    expect(document.body.textContent).toContain('Pod changed during review')
    const refreshBtn = buttonsByText('Refresh preview')[0]
    expect(refreshBtn).toBeDefined()
    act(() => refreshBtn.click())
    await flush()

    // Submit refreshed preview -> 502 unknown locks confirm across unmount/remount!
    act(() => buttonsByText('Evict Pod').at(-1)!.click())
    await flush()
    expect(document.body.textContent).toContain('Eviction outcome is unknown')
    expect(buttonsByText('Evict Pod').at(-1)!.disabled).toBe(true)

    // Unmount and remount with same QueryClient -> confirm stays locked!
    act(() => root!.unmount())
    renderEvict(basePod, true, qc)
    act(() => buttonsByText('Evict Pod')[0].click())
    await flush()
    expect(buttonsByText('Evict Pod').at(-1)!.disabled).toBe(true)
    expect(buttonsByText('I checked the live Pod')).toHaveLength(1)
  })

  it('refuses confirmation and requires reopening when live preview returns a different Pod UID, namespace, or name', async () => {
    const replacedPreview = makePreview({
      target: {
        group: '',
        kind: 'Pod',
        namespace: 'shop',
        name: 'checkout-0',
        uid: 'pod-uid-4',
        resourceVersion: '1220',
      },
      previewToken: REFRESHED_TOKEN,
    })
    const fetchMock = vi.fn()
      .mockResolvedValueOnce(new Response(JSON.stringify(makePreview()), { status: 200 }))
      .mockResolvedValueOnce(new Response(JSON.stringify({
        error: 'the pod changed or was replaced before eviction could apply',
        error_code: 'workload_changed',
      }), { status: 409 }))
      .mockResolvedValueOnce(new Response(JSON.stringify(replacedPreview), { status: 200 }))
    vi.stubGlobal('fetch', fetchMock)

    const qc = new QueryClient()
    const invalidateSpy = vi.spyOn(qc, 'invalidateQueries')
    renderEvict(basePod, true, qc)
    act(() => buttonsByText('Evict Pod')[0].click())
    await flush()

    // Execute returns 409 -> user clicks Refresh preview -> live Pod now has a different UID!
    act(() => buttonsByText('Evict Pod').at(-1)!.click())
    await flush()
    act(() => buttonsByText('Refresh preview')[0].click())
    await flush()

    expect(document.body.textContent).toContain('Pod was replaced')
    expect(document.body.textContent).toContain('reopen')
    // Confirmation is not enabled and stale refresh is not offered for a replacement.
    expect(buttonsByText('Evict Pod')).toHaveLength(1) // only launcher button outside dialog
    expect(buttonsByText('Refresh preview')).toHaveLength(0)
    expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: ['resource', 'pods', 'shop', 'checkout-0'] })
    expect(fetchMock).toHaveBeenCalledTimes(3)

    // Wrong namespace or wrong name on preview also cannot enable confirmation.
    act(() => root!.unmount())
    const wrongTargetFetch = vi.fn()
      .mockResolvedValueOnce(new Response(JSON.stringify(makePreview({
        target: { ...makePreview().target, namespace: 'other-ns' },
      })), { status: 200 }))
      .mockResolvedValueOnce(new Response(JSON.stringify(makePreview({
        target: { ...makePreview().target, name: 'other-pod' },
      })), { status: 200 }))
    vi.stubGlobal('fetch', wrongTargetFetch)

    for (let i = 0; i < 2; i++) {
      renderEvict(basePod, true, new QueryClient())
      act(() => buttonsByText('Evict Pod')[0].click())
      await flush()
      expect(buttonsByText('Evict Pod').at(-1)!.disabled).toBe(true)
      act(() => root!.unmount())
    }
  })

  it('treats a mismatched execute receipt as uncertain and never reports Eviction accepted', async () => {
    const fetchMock = vi.fn()
      .mockResolvedValueOnce(new Response(JSON.stringify(makePreview()), { status: 200 }))
      .mockResolvedValueOnce(new Response(JSON.stringify({
        actionId: 'core/Pod/evict',
        target: { ...makePreview().target, uid: 'pod-uid-different' },
        outcome: 'accepted',
        result: { accepted: true },
      }), { status: 200 }))
    vi.stubGlobal('fetch', fetchMock)

    renderEvict(basePod, true, new QueryClient())
    act(() => buttonsByText('Evict Pod')[0].click())
    await flush()

    act(() => buttonsByText('Evict Pod').at(-1)!.click())
    await flush()

    expect(document.body.textContent).not.toContain('Eviction accepted')
    expect(document.body.textContent).toContain('Eviction outcome is unknown')
    expect(buttonsByText('Evict Pod').at(-1)!.disabled).toBe(true)
    expect(buttonsByText('I checked the live Pod')).toHaveLength(1)
  })

  it('explains already gone Pod (404) and invalidates Pod queries', async () => {
    const fetchMock = vi.fn().mockResolvedValueOnce(new Response(JSON.stringify({
      error: 'the pod is already gone',
      error_code: 'workload_not_found',
    }), { status: 404 }))
    vi.stubGlobal('fetch', fetchMock)

    const qc = new QueryClient()
    const invalidateSpy = vi.spyOn(qc, 'invalidateQueries')
    renderEvict(basePod, true, qc)
    act(() => buttonsByText('Evict Pod')[0].click())
    await flush()

    expect(document.body.textContent).toContain('Pod is already gone')
    expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: ['resources', 'pods'] })
  })

  it('keeps Job-owned Pods evictable and warns that eviction can cause the Job to fail', async () => {
    const jobPod: PodEvictTarget = {
      ...basePod,
      metadata: {
        ...basePod.metadata,
        name: 'nightly-etl-xyz',
        uid: 'pod-uid-job',
        ownerReferences: [{ kind: 'Job', name: 'nightly-etl', controller: true }],
      },
    }
    const fetchMock = vi.fn().mockResolvedValueOnce(new Response(JSON.stringify(makePreview({
      target: {
        group: '',
        kind: 'Pod',
        namespace: 'shop',
        name: 'nightly-etl-xyz',
        uid: 'pod-uid-job',
        resourceVersion: '1300',
      },
      change: {
        controller: { kind: 'Job', name: 'nightly-etl' },
        nodeName: 'node-b',
      },
    })), { status: 200 }))
    vi.stubGlobal('fetch', fetchMock)

    renderEvict(jobPod, true, new QueryClient())
    act(() => buttonsByText('Evict Pod')[0].click())
    await flush()

    const bodyText = document.body.textContent ?? ''
    expect(bodyText).toContain('Eviction can cause the Job to fail')
    expect(buttonsByText('Evict Pod').at(-1)!.disabled).toBe(false)
  })
})
