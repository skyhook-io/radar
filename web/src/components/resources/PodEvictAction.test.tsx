// @vitest-environment jsdom
import { act, type ReactNode } from 'react'
import { MemoryRouter } from 'react-router-dom'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import {
  DockProvider,
  RESOURCE_ACTION_IDS,
  ResourceActionsBar,
  ToastProvider,
  readResourceActionError,
  resourceActionLockKey,
  type ResourceActionPreviewResponse,
} from '@skyhook-io/k8s-ui'
import { getApiBase, setApiBase } from '../../api/config'
import { observeConnectionStatus, resetConnectionBindingForTest } from '../../api/connectionBinding'
import { ResourceActionError, useResourceActionAdapter } from '../../api/resourceActions'
import { getReviewedActionOutcomeStore } from '../../api/reviewedActionMutation'
import { ConnectionProvider } from '../../context/ConnectionContext'
import { showApiSuccess } from '../ui/Toast'
import { WorkloadView } from '../workload/WorkloadView'
import { isPodEvictEligible, PodEvictAction, type PodEvictTarget } from './PodEvictAction'

vi.mock('../ui/Toast', async (importOriginal) => {
  const actual = await importOriginal<typeof import('../ui/Toast')>()
  return { ...actual, showApiSuccess: vi.fn(), showApiError: vi.fn(), showApiNotice: vi.fn() }
})

;(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true

const POD_EVICT_ID = RESOURCE_ACTION_IDS.podEvict
const DIGEST_1 = `v1:sha256:${'a'.repeat(64)}`
const DIGEST_2 = `v1:sha256:${'b'.repeat(64)}`

interface RecordedCall {
  url: string
  method: string
  body?: Record<string, unknown>
  connectionId: string | null
}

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

function makePreview(overrides?: Partial<ResourceActionPreviewResponse>): ResourceActionPreviewResponse {
  return {
    actionId: POD_EVICT_ID,
    actionVersion: 1,
    target: { namespace: 'shop', name: 'checkout-0', uid: 'pod-uid-3', apiVersion: 'v1' },
    previewedAs: { user: 'alice@example.com' },
    summary: 'Evict Pod shop/checkout-0 managed by ReplicaSet checkout-6f8b9c7d5.',
    changes: [{ object: { apiVersion: 'v1', kind: 'Pod', namespace: 'shop', name: 'checkout-0', uid: 'pod-uid-3' }, changeType: 'evict' }],
    warnings: [{ code: 'pod_disruption_budget', severity: 'warn', message: 'PodDisruptionBudget checkout-pdb applies to this Pod.' }],
    fromPreview: { digest: DIGEST_1, actionVersion: 1, apiVersion: 'v1', preconditions: [{ strategy: 'uid_only', uid: 'pod-uid-3' }] },
    ...overrides,
  }
}

const EXECUTED_AS = { user: 'alice@example.com', groups: ['devs'] }

function makeAcceptedExecuteResponse(executionId: unknown) {
  return Response.json(
    { executionId, outcome: 'accepted', executedAs: EXECUTED_AS },
    { status: 202 },
  )
}

function PodEvictHarness({ pod, inActionsBar = false, enabled = true }: { pod: PodEvictTarget; inActionsBar?: boolean; enabled?: boolean }) {
  const adapter = useResourceActionAdapter()
  const evict = <PodEvictAction pod={pod} adapter={adapter} enabled={enabled} />
  if (!inActionsBar) return evict
  return (
    <ResourceActionsBar
      resource={{ kind: 'pods', namespace: pod.metadata?.namespace ?? 'shop', name: pod.metadata?.name ?? 'checkout-0' }}
      data={{ ...pod, spec: { ...pod.spec, containers: [{ name: 'app' }] } }}
      canExec
      canViewLogs
      onOpenTerminal={vi.fn()}
      onOpenLogs={vi.fn()}
      resourceActionAdapter={adapter}
      podEvictAction={evict}
    />
  )
}

describe('PodEvictAction integration on shared D4 dialog and adapter', () => {
  let host: HTMLDivElement
  let root: Root
  let client: QueryClient
  let calls: RecordedCall[]
  let originalApiBase: string

  beforeEach(() => {
    originalApiBase = getApiBase()
    setApiBase('/api')
    calls = []
    if (typeof globalThis.ResizeObserver === 'undefined') {
      vi.stubGlobal('ResizeObserver', class { observe() {} unobserve() {} disconnect() {} })
    }
    resetConnectionBindingForTest()
    observeConnectionStatus({ connectionId: 'conn-1' })
    host = document.createElement('div')
    document.body.appendChild(host)
    root = createRoot(host)
    client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })
    client.setQueryData(['connection-status'], { context: 'prod-cluster' })
    client.setQueryData(['version-check', getApiBase()], {})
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
    vi.restoreAllMocks()
    ;(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true
  })

  function seedCapabilities(options?: { resourceActions?: boolean; actions?: string[] }) {
    const enabled = options?.resourceActions ?? true
    client.setQueryData(['capabilities'], {
      features: { resourceActions: enabled },
      ...(enabled ? { reviewedActions: { contractVersion: 1, actions: options?.actions ?? [POD_EVICT_ID] } } : {}),
    })
  }

  function stubFetch(handler: (call: RecordedCall, signal?: AbortSignal | null) => Response | Promise<Response>) {
    vi.stubGlobal(
      'fetch',
      vi.fn<typeof fetch>(async (input, init) => {
        const call: RecordedCall = {
          url: String(input),
          method: init?.method ?? 'GET',
          body: typeof init?.body === 'string' ? JSON.parse(init.body) : undefined,
          connectionId: new Headers(init?.headers).get('X-Radar-Connection'),
        }
        calls.push(call)
        return handler(call, init?.signal)
      }),
    )
  }

  const renderNode = (node: ReactNode) =>
    act(async () => {
      root.render(<QueryClientProvider client={client}>{node}</QueryClientProvider>)
    })

  const buttonsByText = (label: string) =>
    [...document.querySelectorAll('button')].filter((b): b is HTMLButtonElement => b.textContent?.trim() === label)

  it('checks exact /access with target-only request and {access} response, enforces eligibility, and fails closed without legacy fallback', async () => {
    expect(isPodEvictEligible(basePod)).toBe(true)
    expect(isPodEvictEligible(undefined)).toBe(false)
    expect(isPodEvictEligible({ ...basePod, metadata: { ...basePod.metadata, uid: '' } })).toBe(false)
    expect(isPodEvictEligible({ ...basePod, metadata: { ...basePod.metadata, ownerReferences: [] } })).toBe(false)
    expect(isPodEvictEligible({ ...basePod, metadata: { ...basePod.metadata, deletionTimestamp: '2026-11-29T00:00:00Z' } })).toBe(false)
    expect(isPodEvictEligible({ ...basePod, status: { phase: 'Succeeded' } })).toBe(false)
    expect(isPodEvictEligible({ ...basePod, metadata: { ...basePod.metadata, annotations: { 'kubernetes.io/config.mirror': 'abc' } } })).toBe(false)
    expect(isPodEvictEligible({ ...basePod, spec: { volumes: [{ emptyDir: {} }] } })).toBe(false)

    // Unknown capabilities (loading) never calls /access or renders button.
    stubFetch(({ url }) => (url.includes('/capabilities') ? new Promise<Response>(() => {}) : Response.json({ access: 'allowed' })))
    await renderNode(<PodEvictHarness pod={basePod} />)
    expect(buttonsByText('Evict Pod')).toHaveLength(0)
    expect(calls.filter((c) => c.url.includes('/resource-actions/'))).toHaveLength(0)

    calls.length = 0
    stubFetch(() => Response.json({ access: 'allowed' }))
    seedCapabilities({ resourceActions: false })
    await renderNode(<PodEvictHarness pod={basePod} />)
    expect(buttonsByText('Evict Pod')).toHaveLength(0)
    expect(calls.filter((c) => c.url.includes('/resource-actions/'))).toHaveLength(0)

    seedCapabilities({ resourceActions: true, actions: ['apps/Deployment/restart'] })
    await renderNode(<PodEvictHarness pod={basePod} />)
    expect(buttonsByText('Evict Pod')).toHaveLength(0)
    expect(calls.filter((c) => c.url.includes('/resource-actions/'))).toHaveLength(0)

    // Ineligible pod skips /access even when supported.
    seedCapabilities()
    await renderNode(<PodEvictHarness pod={{ ...basePod, spec: { volumes: [{ emptyDir: {} }] } }} />)
    expect(buttonsByText('Evict Pod')).toHaveLength(0)
    expect(calls.filter((c) => c.url.includes('/resource-actions/'))).toHaveLength(0)

    // Pending /access hides button until exact { access: 'allowed' } resolves.
    calls.length = 0
    let resolveAccess!: (res: Response) => void
    stubFetch(() => new Promise<Response>((resolve) => { resolveAccess = resolve }))
    await renderNode(<PodEvictHarness pod={basePod} />)
    expect(buttonsByText('Evict Pod')).toHaveLength(0)
    expect(calls).toEqual([{
      url: '/api/resource-actions/core/Pod/evict/access',
      method: 'POST',
      body: { target: { namespace: 'shop', name: 'checkout-0' } },
      connectionId: 'conn-1',
    }])

    await act(async () => { resolveAccess(Response.json({ access: 'allowed' })) })
    await vi.waitFor(() => expect(buttonsByText('Evict Pod')).toHaveLength(1))
    // No duplicate namespace can-I or second /access query.
    expect(calls).toHaveLength(1)
    expect(calls.some((c) => c.url.includes('namespace='))).toBe(false)

    // Denied, unknown, and 403/404 inaccessible pod all fail closed.
    for (const [uid, res] of [
      ['pod-denied', Response.json({ access: 'denied' })],
      ['pod-unknown', Response.json({ access: 'unknown' })],
      ['pod-inaccessible', Response.json({ code: 'forbidden', message: 'denied', retry: 'none', dispatch: 'not_dispatched' }, { status: 403 })],
      ['pod-gone', Response.json({ code: 'target_not_found', message: 'not found', retry: 'none', dispatch: 'not_dispatched' }, { status: 404 })],
    ] as const) {
      stubFetch(() => res)
      await renderNode(<PodEvictHarness pod={{ ...basePod, metadata: { ...basePod.metadata, uid } }} />)
      await vi.waitFor(() => expect(calls.some((c) => c.url.endsWith('/access'))).toBe(true))
      expect(buttonsByText('Evict Pod')).toHaveLength(0)
    }
  })

  it('wires into ResourceActionsBar, previews once, never executes on reopen, accepts only 202 accepted, and shows Eviction accepted', async () => {
    seedCapabilities()
    const invalidateSpy = vi.spyOn(client, 'invalidateQueries')
    let resolveExecute!: (res: Response) => void

    stubFetch(({ url }) => {
      if (url.endsWith('/core/Pod/evict/access')) return Response.json({ access: 'allowed' })
      if (url.endsWith('/core/Pod/evict/preview')) return Response.json(makePreview())
      if (url.endsWith('/core/Pod/evict/execute')) {
        return new Promise<Response>((resolve) => { resolveExecute = resolve })
      }
      return Response.json({})
    })

    await renderNode(<PodEvictHarness pod={basePod} inActionsBar />)
    await vi.waitFor(() => expect(buttonsByText('Evict Pod')).toHaveLength(1))
    // Existing Pod controls layout preserved alongside Evict Pod.
    expect(buttonsByText('Terminal')).toHaveLength(1)
    expect(buttonsByText('Logs')).toHaveLength(1)

    // Open -> previews once and waits for explicit confirm.
    await act(async () => buttonsByText('Evict Pod')[0].click())
    await vi.waitFor(() => {
      expect(document.querySelectorAll('[role="dialog"]')).toHaveLength(1)
      expect(document.body.textContent).toContain('PodDisruptionBudget checkout-pdb applies to this Pod.')
      expect(document.body.textContent).toContain('Previewed as alice@example.com')
      expect(document.body.textContent).toContain('API acceptance only confirms Kubernetes accepted the eviction request')
      expect(document.body.textContent).toContain('prod-cluster')
    })
    expect(document.body.innerHTML).not.toContain(DIGEST_1)
    expect(calls.filter((c) => c.url.endsWith('/preview'))).toHaveLength(1)
    expect(calls.filter((c) => c.url.endsWith('/execute'))).toHaveLength(0)

    // Cancel + reopen must NOT execute automatically.
    await act(async () => buttonsByText('Cancel')[0].click())
    expect(document.querySelectorAll('[role="dialog"]')).toHaveLength(0)
    await act(async () => buttonsByText('Evict Pod')[0].click())
    await vi.waitFor(() => expect(buttonsByText('Evict Pod').at(-1)!.disabled).toBe(false))
    expect(calls.filter((c) => c.url.endsWith('/preview'))).toHaveLength(2)
    expect(calls.filter((c) => c.url.endsWith('/execute'))).toHaveLength(0)

    // Synchronous double-click on Confirm executes exactly once with pinned UID + connection.
    const confirmBtn = buttonsByText('Evict Pod').at(-1)!
    act(() => {
      confirmBtn.click()
      confirmBtn.click()
    })
    await vi.waitFor(() => expect(calls.filter((c) => c.url.endsWith('/execute'))).toHaveLength(1))
    const execCall = calls.find((c) => c.url.endsWith('/execute'))!
    expect(execCall.connectionId).toBe('conn-1')
    expect(execCall.body).toMatchObject({
      target: { namespace: 'shop', name: 'checkout-0' },
      parameters: {},
      fromPreview: makePreview().fromPreview,
    })

    // Resolve with expected 202 accepted receipt echoing exact outgoing executionId and executedAs.
    await act(async () => {
      resolveExecute(makeAcceptedExecuteResponse(execCall.body?.executionId))
    })
    await vi.waitFor(() => expect(document.querySelectorAll('[role="dialog"]')).toHaveLength(0))
    expect(showApiSuccess).toHaveBeenCalledWith(
      'Eviction accepted',
      expect.stringContaining('Termination and controller follow-up happen separately'),
    )
    expect(String(vi.mocked(showApiSuccess).mock.calls[0]?.[1] ?? '')).not.toMatch(/terminated|replaced|completed/i)
    expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: ['resources', 'pods'] })
    expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: ['resource', 'pods', 'shop', 'checkout-0'] })
  })

  it('locks ambiguous/non-202/non-accepted/mismatched-ID/malformed-2xx/post-dispatch outcomes against the same Pod across reopen and remount without retry', async () => {
    const ambiguousCases: Array<{
      label: string
      uid: string
      respond: (body?: Record<string, unknown>) => Response | Promise<Response>
      expectRetainedExecutionId?: boolean
    }> = [
      { label: '200 accepted', uid: 'pod-200', respond: (body) => Response.json({ executionId: body?.executionId, outcome: 'accepted' }, { status: 200 }) },
      { label: '200 applied', uid: 'pod-200-applied', respond: (body) => Response.json({ executionId: body?.executionId, outcome: 'applied' }, { status: 200 }), expectRetainedExecutionId: true },
      { label: '200 noop', uid: 'pod-200-noop', respond: (body) => Response.json({ executionId: body?.executionId, outcome: 'noop' }, { status: 200 }), expectRetainedExecutionId: true },
      { label: '202 applied', uid: 'pod-applied', respond: (body) => Response.json({ executionId: body?.executionId, outcome: 'applied' }, { status: 202 }) },
      { label: '202 wrong executionId', uid: 'pod-wrong-id', respond: () => Response.json({ executionId: 'wrong-exec-id', outcome: 'accepted' }, { status: 202 }) },
      { label: '202 malformed body', uid: 'pod-badjson', respond: () => new Response('<html>gateway</html>', { status: 202, headers: { 'Content-Type': 'text/html' } }) },
      { label: '202 empty object', uid: 'pod-emptyobj', respond: () => Response.json({}, { status: 202 }) },
      {
        label: '503 post-dispatch unknown',
        uid: 'pod-dispatch-unknown',
        respond: (body) =>
          Response.json(
            {
              code: 'dispatch_unknown',
              message: 'eviction request for Pod shop/checkout-0 did not return an accepted confirmation; inspect the Pod and PDB before retrying',
              retry: 'none',
              dispatch: 'unknown',
              executionId: body?.executionId,
            },
            { status: 503 },
          ),
        expectRetainedExecutionId: true,
      },
      { label: 'network drop after dispatch', uid: 'pod-net', respond: () => Promise.reject(new TypeError('Failed to fetch')) },
    ]

    seedCapabilities()

    for (const tc of ambiguousCases) {
      calls.length = 0
      vi.mocked(showApiSuccess).mockClear()
      const pod: PodEvictTarget = { ...basePod, metadata: { ...basePod.metadata, uid: tc.uid } }

      stubFetch(({ url, body }) => {
        if (url.endsWith('/access')) return Response.json({ access: 'allowed' })
        if (url.endsWith('/preview')) return Response.json(makePreview({ target: { namespace: 'shop', name: 'checkout-0', uid: tc.uid, apiVersion: 'v1' } }))
        if (url.endsWith('/execute')) return tc.respond(body)
        return Response.json({})
      })

      await renderNode(<PodEvictHarness pod={pod} />)
      await vi.waitFor(() => expect(buttonsByText('Evict Pod')).toHaveLength(1))
      await act(async () => buttonsByText('Evict Pod')[0].click())
      await vi.waitFor(() => expect(buttonsByText('Evict Pod').at(-1)!.disabled).toBe(false))

      await act(async () => buttonsByText('Evict Pod').at(-1)!.click())
      await vi.waitFor(() => {
        expect(document.body.textContent, tc.label).toContain('Radar could not tell whether this took effect')
        expect(document.body.textContent, tc.label).toContain('Inspect the current state in Kubernetes first, then reload this page and review the action again.')
        expect(buttonsByText('Evict Pod').at(-1)!.disabled, tc.label).toBe(true)
      })
      expect(showApiSuccess, tc.label).not.toHaveBeenCalled()
      const executeCalls = calls.filter((c) => c.url.endsWith('/execute'))
      expect(executeCalls, tc.label).toHaveLength(1)
      if (tc.expectRetainedExecutionId) {
        const sentExecutionId = executeCalls[0]?.body?.executionId
        expect(typeof sentExecutionId, tc.label).toBe('string')
        const lockKey = resourceActionLockKey({
          actionId: POD_EVICT_ID,
          namespace: 'shop',
          name: 'checkout-0',
          uid: tc.uid,
          connectionId: 'conn-1',
        })
        const retainedError = getReviewedActionOutcomeStore(client).get(lockKey).error
        expect(retainedError, tc.label).toBeInstanceOf(ResourceActionError)
        expect((retainedError as ResourceActionError).executionId, tc.label).toBe(sentExecutionId)
        expect(readResourceActionError(retainedError)?.executionId, tc.label).toBe(sentExecutionId)
      }

      // Close and reopen -> still locked, zero new preview or execute.
      await act(async () => buttonsByText('Cancel')[0].click())
      await act(async () => buttonsByText('Evict Pod')[0].click())
      expect(document.body.textContent, tc.label).toContain('Radar could not tell whether this took effect')
      expect(buttonsByText('Evict Pod').at(-1)!.disabled, tc.label).toBe(true)
      expect(calls.filter((c) => c.url.endsWith('/preview')), tc.label).toHaveLength(1)
      expect(calls.filter((c) => c.url.endsWith('/execute')), tc.label).toHaveLength(1)

      // Unmount and remount on same QueryClient -> still locked against same Pod UID.
      await act(async () => root.unmount())
      root = createRoot(host)
      await renderNode(<PodEvictHarness pod={pod} />)
      await vi.waitFor(() => expect(buttonsByText('Evict Pod')).toHaveLength(1))
      await act(async () => buttonsByText('Evict Pod')[0].click())
      expect(document.body.textContent, tc.label).toContain('Radar could not tell whether this took effect')
      expect(buttonsByText('Evict Pod').at(-1)!.disabled, tc.label).toBe(true)
      expect(calls.filter((c) => c.url.endsWith('/preview')), tc.label).toHaveLength(1)
      expect(calls.filter((c) => c.url.endsWith('/execute')), tc.label).toHaveLength(1)
    }
  })

  it('keeps PDB-marked 429 refusal unlocked and sends no new execute until a second explicit user click', async () => {
    seedCapabilities()
    let execAttempt = 0

    stubFetch(({ url, body }) => {
      if (url.endsWith('/access')) return Response.json({ access: 'allowed' })
      if (url.endsWith('/preview')) return Response.json(makePreview())
      if (url.endsWith('/execute')) {
        execAttempt += 1
        if (execAttempt === 1) {
          return Response.json(
            {
              code: 'temporarily_unavailable',
              message: 'Kubernetes reported a PodDisruptionBudget refusal for Pod shop/checkout-0; try again later.',
              retry: 'later',
              dispatch: 'not_dispatched',
              executionId: body?.executionId,
            },
            { status: 429 },
          )
        }
        return makeAcceptedExecuteResponse(body?.executionId)
      }
      return Response.json({})
    })

    await renderNode(<PodEvictHarness pod={basePod} />)
    await vi.waitFor(() => expect(buttonsByText('Evict Pod')).toHaveLength(1))
    await act(async () => buttonsByText('Evict Pod')[0].click())
    await vi.waitFor(() => expect(buttonsByText('Evict Pod').at(-1)!.disabled).toBe(false))

    await act(async () => buttonsByText('Evict Pod').at(-1)!.click())
    await vi.waitFor(() => {
      expect(document.querySelectorAll('[role="dialog"]')).toHaveLength(1)
      expect(document.body.textContent).toContain('Kubernetes reported a PodDisruptionBudget refusal for Pod shop/checkout-0; try again later.')
      expect(buttonsByText('Evict Pod').at(-1)!.disabled).toBe(false)
    })
    expect(document.body.textContent).not.toContain('Radar could not tell whether this took effect')
    expect(showApiSuccess).not.toHaveBeenCalled()

    const lockKey = resourceActionLockKey({
      actionId: POD_EVICT_ID,
      namespace: 'shop',
      name: 'checkout-0',
      uid: 'pod-uid-3',
      connectionId: 'conn-1',
    })
    expect(getReviewedActionOutcomeStore(client).get(lockKey).error).toBeNull()

    // Flush microtasks to verify no automatic retry is issued before a second explicit user click.
    await act(async () => {})
    expect(calls.filter((c) => c.url.endsWith('/execute'))).toHaveLength(1)

    await act(async () => buttonsByText('Evict Pod').at(-1)!.click())
    await vi.waitFor(() => expect(document.querySelectorAll('[role="dialog"]')).toHaveLength(0))

    const execCalls = calls.filter((c) => c.url.endsWith('/execute'))
    expect(execCalls).toHaveLength(2)
    expect(execCalls[1].connectionId).toBe('conn-1')
    expect(execCalls[1].body?.executionId).not.toBe(execCalls[0].body?.executionId)
    expect(execCalls[1].body?.fromPreview).toEqual(makePreview().fromPreview)
    expect(showApiSuccess).toHaveBeenCalledTimes(1)
    expect(showApiSuccess).toHaveBeenCalledWith(
      'Eviction accepted',
      expect.stringContaining('Termination and controller follow-up happen separately'),
    )
  })

  it('re-queries /access and closes open dialog without executing when connection rebounds or Pod UID/target changes', async () => {
    seedCapabilities()
    let accessOnConn2: 'pending' | 'denied' | 'allowed' = 'denied'
    let resolveConn2Access: ((res: Response) => void) | undefined

    stubFetch(({ url, body, connectionId }) => {
      if (url.endsWith('/access')) {
        if (connectionId === 'conn-2') {
          if (accessOnConn2 === 'pending') {
            return new Promise<Response>((resolve) => { resolveConn2Access = resolve })
          }
          return Response.json({ access: accessOnConn2 })
        }
        return Response.json({ access: 'allowed' })
      }
      if (url.endsWith('/preview')) return Response.json(makePreview())
      if (url.endsWith('/execute')) return makeAcceptedExecuteResponse(body?.executionId)
      return Response.json({})
    })

    await renderNode(<PodEvictHarness pod={basePod} />)
    await vi.waitFor(() => expect(buttonsByText('Evict Pod')).toHaveLength(1))
    await act(async () => buttonsByText('Evict Pod')[0].click())
    await vi.waitFor(() => expect(buttonsByText('Evict Pod').at(-1)!.disabled).toBe(false))

    // Connection rebounds from conn-1 -> conn-2 while dialog is open: dialog closes, no execute, /access re-runs on conn-2.
    accessOnConn2 = 'pending'
    await act(async () => { observeConnectionStatus({ connectionId: 'conn-2' }) })
    expect(document.querySelectorAll('[role="dialog"]')).toHaveLength(0)
    expect(buttonsByText('Evict Pod')).toHaveLength(0)
    expect(calls.filter((c) => c.url.endsWith('/execute'))).toHaveLength(0)
    await vi.waitFor(() => expect(calls.some((c) => c.url.endsWith('/access') && c.connectionId === 'conn-2')).toBe(true))

    await act(async () => { resolveConn2Access?.(Response.json({ access: 'denied' })) })
    expect(buttonsByText('Evict Pod')).toHaveLength(0)

    // Switch to conn-3 where allowed, open dialog, then replace Pod UID -> dialog closes without executing and new UID checks /access.
    accessOnConn2 = 'allowed'
    await act(async () => { observeConnectionStatus({ connectionId: 'conn-3' }) })
    await vi.waitFor(() => expect(buttonsByText('Evict Pod')).toHaveLength(1))
    await act(async () => buttonsByText('Evict Pod')[0].click())
    await vi.waitFor(() => expect(document.querySelectorAll('[role="dialog"]')).toHaveLength(1))

    const replacedPod: PodEvictTarget = { ...basePod, metadata: { ...basePod.metadata, uid: 'pod-uid-4' } }
    await renderNode(<PodEvictHarness pod={replacedPod} />)
    expect(document.querySelectorAll('[role="dialog"]')).toHaveLength(0)
    expect(calls.filter((c) => c.url.endsWith('/execute'))).toHaveLength(0)
    await vi.waitFor(() => expect(calls.filter((c) => c.url.endsWith('/access') && c.connectionId === 'conn-3')).toHaveLength(2))
  })

  it('refuses replaced UID in live preview or reapprove, enforces 422 action_not_applicable, confirms unknown warning severities explicitly, and keeps pre-dispatch errors unlocked', async () => {
    seedCapabilities()

    // 1. Live preview returns replaced UID -> blocks confirm, zero execute.
    stubFetch(({ url }) => {
      if (url.endsWith('/access')) return Response.json({ access: 'allowed' })
      if (url.endsWith('/preview')) return Response.json(makePreview({ target: { namespace: 'shop', name: 'checkout-0', uid: 'pod-uid-999', apiVersion: 'v1' } }))
      return Response.json({})
    })
    await renderNode(<PodEvictHarness pod={basePod} />)
    await vi.waitFor(() => expect(buttonsByText('Evict Pod')).toHaveLength(1))
    await act(async () => buttonsByText('Evict Pod')[0].click())
    await vi.waitFor(() => {
      expect(document.body.textContent).toContain('Target changed')
      expect(document.body.textContent).toContain('Close and reselect')
    })
    expect(buttonsByText('Evict Pod').at(-1)!.disabled).toBe(true)
    expect(calls.filter((c) => c.url.endsWith('/execute'))).toHaveLength(0)
    await act(async () => buttonsByText('Cancel')[0].click())

    // 2a. Server-ineligible 422 action_not_applicable on /preview disables confirm and never executes.
    calls.length = 0
    stubFetch(({ url }) => {
      if (url.endsWith('/access')) return Response.json({ access: 'allowed' })
      if (url.endsWith('/preview')) {
        return Response.json(
          {
            code: 'action_not_applicable',
            message: 'Pod uses emptyDir storage and cannot be evicted.',
            retry: 'none',
            dispatch: 'not_dispatched',
          },
          { status: 422 },
        )
      }
      return Response.json({})
    })
    await act(async () => buttonsByText('Evict Pod')[0].click())
    await vi.waitFor(() => {
      expect(document.body.textContent).toContain('Pod uses emptyDir storage and cannot be evicted.')
      expect(document.body.textContent).toContain('Preview failed')
    })
    expect(document.body.textContent).not.toContain('Radar could not tell whether this took effect')
    expect(buttonsByText('Evict Pod').at(-1)!.disabled).toBe(true)
    expect(calls.map((c) => c.url)).toEqual(['/api/resource-actions/core/Pod/evict/preview'])
    await act(async () => buttonsByText('Cancel')[0].click())

    // 2b. Unknown warning severity on /preview is displayed without auto-executing, and remains explicitly confirmable.
    calls.length = 0
    vi.mocked(showApiSuccess).mockClear()
    stubFetch(({ url, body }) => {
      if (url.endsWith('/access')) return Response.json({ access: 'allowed' })
      if (url.endsWith('/preview')) {
        return Response.json(
          makePreview({
            warnings: [{ code: 'future_pod_policy', severity: 'critical', message: 'Future policy requires operator review.' }],
          }),
        )
      }
      if (url.endsWith('/execute')) return makeAcceptedExecuteResponse(body?.executionId)
      return Response.json({})
    })
    await act(async () => buttonsByText('Evict Pod')[0].click())
    await vi.waitFor(() => {
      expect(document.body.textContent).toContain('Future policy requires operator review.')
      expect(buttonsByText('Evict Pod').at(-1)!.disabled).toBe(false)
    })
    expect(calls.map((c) => c.url)).toEqual(['/api/resource-actions/core/Pod/evict/preview'])
    await act(async () => buttonsByText('Evict Pod').at(-1)!.click())
    await vi.waitFor(() => expect(document.querySelectorAll('[role="dialog"]')).toHaveLength(0))
    expect(calls.map((c) => c.url)).toEqual([
      '/api/resource-actions/core/Pod/evict/preview',
      '/api/resource-actions/core/Pod/evict/execute',
    ])
    expect(showApiSuccess).toHaveBeenCalledWith('Eviction accepted', expect.any(String))

    // 3. Transient preview error does NOT falsely claim uncertain dispatch or lock reopen.
    let previewCalls = 0
    stubFetch(({ url }) => {
      if (url.endsWith('/access')) return Response.json({ access: 'allowed' })
      if (url.endsWith('/preview')) {
        previewCalls += 1
        if (previewCalls === 1) return Promise.reject(new TypeError('Failed to fetch'))
        return Response.json(makePreview())
      }
      if (url.endsWith('/execute')) {
        return Response.json({ code: 'identity_required', message: 'Human identity required.', retry: 'none', dispatch: 'not_dispatched' }, { status: 401 })
      }
      return Response.json({})
    })
    await act(async () => buttonsByText('Evict Pod')[0].click())
    await vi.waitFor(() => expect(document.body.textContent).toContain('Failed to fetch'))
    expect(document.body.textContent).not.toContain('Radar could not tell whether this took effect')
    await act(async () => buttonsByText('Cancel')[0].click())

    // Reopen after transient preview failure succeeds; pre-dispatch identity_required does NOT lock.
    await act(async () => buttonsByText('Evict Pod')[0].click())
    await vi.waitFor(() => expect(buttonsByText('Evict Pod').at(-1)!.disabled).toBe(false))
    await act(async () => buttonsByText('Evict Pod').at(-1)!.click())
    await vi.waitFor(() => expect(document.body.textContent).toContain('User identity required'))
    expect(document.body.textContent).not.toContain('Radar could not tell whether this took effect')

    // 4. Pre-dispatch reapprove with same UID requires one fresh confirm; replaced UID on reapprove blocks confirm.
    let execCalls = 0
    let reapproveUid = 'pod-uid-3'
    stubFetch(({ url, body }) => {
      if (url.endsWith('/access')) return Response.json({ access: 'allowed' })
      if (url.endsWith('/preview')) {
        return Response.json(makePreview({
          target: { namespace: 'shop', name: 'checkout-0', uid: reapproveUid, apiVersion: 'v1' },
          summary: 'Refreshed eviction preview for shop/checkout-0.',
          fromPreview: { digest: DIGEST_2, actionVersion: 1, apiVersion: 'v1', preconditions: [{ strategy: 'uid_only', uid: reapproveUid }] },
        }))
      }
      if (url.endsWith('/execute')) {
        execCalls += 1
        if (execCalls === 1) {
          return Response.json({ code: 'preview_mismatch', message: 'Pod changed before send.', retry: 'reapprove', dispatch: 'not_dispatched' }, { status: 409 })
        }
        return makeAcceptedExecuteResponse(body?.executionId)
      }
      return Response.json({})
    })
    await act(async () => buttonsByText('Cancel')[0].click())
    await act(async () => buttonsByText('Evict Pod')[0].click())
    await vi.waitFor(() => expect(buttonsByText('Evict Pod').at(-1)!.disabled).toBe(false))
    await act(async () => buttonsByText('Evict Pod').at(-1)!.click())
    await vi.waitFor(() => expect(document.body.textContent).toContain('Pod changed before send.'))
    expect(execCalls).toBe(1)

    await act(async () => buttonsByText('Evict Pod').at(-1)!.click())
    await vi.waitFor(() => expect(document.querySelectorAll('[role="dialog"]')).toHaveLength(0))
    expect(execCalls).toBe(2)

    // Replaced UID returned during reapprove refresh refuses instead of letting user confirm replacement pod.
    execCalls = 0
    let previewNum = 0
    reapproveUid = 'pod-uid-replaced'
    stubFetch(({ url }) => {
      if (url.endsWith('/access')) return Response.json({ access: 'allowed' })
      if (url.endsWith('/preview')) {
        previewNum += 1
        const uid = previewNum === 1 ? 'pod-uid-3' : reapproveUid
        return Response.json(makePreview({ target: { namespace: 'shop', name: 'checkout-0', uid, apiVersion: 'v1' } }))
      }
      if (url.endsWith('/execute')) {
        return Response.json({ code: 'preview_mismatch', message: 'Pod replaced.', retry: 'reapprove', dispatch: 'not_dispatched' }, { status: 409 })
      }
      return Response.json({})
    })
    await act(async () => buttonsByText('Evict Pod')[0].click())
    await vi.waitFor(() => expect(buttonsByText('Evict Pod').at(-1)!.disabled).toBe(false))
    await act(async () => buttonsByText('Evict Pod').at(-1)!.click())
    await vi.waitFor(() => {
      expect(document.body.textContent).toContain('Target changed')
      expect(document.body.textContent).toContain('Close and reselect')
    })
    expect(buttonsByText('Evict Pod').at(-1)!.disabled).toBe(true)
  })

  it('handles typed connection_changed and target_replaced/none without automatic repeats or replacement preview', async () => {
    seedCapabilities()
    const connChangedResponse = () =>
      Response.json(
        {
          code: 'connection_changed',
          message: 'The active cluster connection changed.',
          retry: 'none',
          dispatch: 'not_dispatched',
        },
        { status: 409 },
      )

    // 1. /access 409 connection_changed fails closed with zero automatic repeat.
    stubFetch(() => connChangedResponse())
    await renderNode(<PodEvictHarness pod={{ ...basePod, metadata: { ...basePod.metadata, uid: 'pod-uid-conn-access' } }} />)
    await vi.waitFor(() => expect(calls).toHaveLength(1))
    await act(async () => {})
    expect(buttonsByText('Evict Pod')).toHaveLength(0)
    expect(calls.map((c) => c.url)).toEqual(['/api/resource-actions/core/Pod/evict/access'])

    // 2. /preview 409 connection_changed shows reload/reconnect guidance with zero automatic repeat.
    calls.length = 0
    stubFetch(({ url }) => {
      if (url.endsWith('/access')) return Response.json({ access: 'allowed' })
      if (url.endsWith('/preview')) return connChangedResponse()
      return Response.json({})
    })
    await renderNode(<PodEvictHarness pod={basePod} />)
    await vi.waitFor(() => expect(buttonsByText('Evict Pod')).toHaveLength(1))
    calls.length = 0
    await act(async () => buttonsByText('Evict Pod')[0].click())
    await vi.waitFor(() => {
      expect(document.body.textContent).toContain('Cluster connection changed')
      expect(document.body.textContent).toContain('Reload or reconnect this view before trying again.')
      expect(document.body.textContent).toContain('Reload required')
      expect(buttonsByText('Evict Pod').at(-1)!.disabled).toBe(true)
    })
    expect(document.body.textContent).not.toContain('Radar could not tell whether this took effect')
    await act(async () => {})
    expect(calls.map((c) => c.url)).toEqual(['/api/resource-actions/core/Pod/evict/preview'])
    await act(async () => buttonsByText('Cancel')[0].click())

    // 3. /execute 409 connection_changed shows reload/reconnect guidance with zero automatic re-preview or execute repeat.
    calls.length = 0
    vi.mocked(showApiSuccess).mockClear()
    stubFetch(({ url }) => {
      if (url.endsWith('/access')) return Response.json({ access: 'allowed' })
      if (url.endsWith('/preview')) return Response.json(makePreview())
      if (url.endsWith('/execute')) return connChangedResponse()
      return Response.json({})
    })
    await act(async () => buttonsByText('Evict Pod')[0].click())
    await vi.waitFor(() => expect(buttonsByText('Evict Pod').at(-1)!.disabled).toBe(false))
    await act(async () => buttonsByText('Evict Pod').at(-1)!.click())
    await vi.waitFor(() => {
      expect(document.body.textContent).toContain('Cluster connection changed')
      expect(document.body.textContent).toContain('Reload or reconnect this view before trying again.')
      expect(document.body.textContent).toContain('Reload required')
      expect(buttonsByText('Evict Pod').at(-1)!.disabled).toBe(true)
    })
    expect(document.body.textContent).not.toContain('Radar could not tell whether this took effect')
    expect(showApiSuccess).not.toHaveBeenCalled()
    await act(async () => {})
    expect(calls.map((c) => c.url)).toEqual([
      '/api/resource-actions/core/Pod/evict/preview',
      '/api/resource-actions/core/Pod/evict/execute',
    ])
    await act(async () => buttonsByText('Cancel')[0].click())

    // 4. Direct /execute 409 target_replaced/none shows reselect guidance with zero automatic replacement preview.
    const invalidateSpy = vi.spyOn(client, 'invalidateQueries')
    calls.length = 0
    vi.mocked(showApiSuccess).mockClear()
    stubFetch(({ url }) => {
      if (url.endsWith('/access')) return Response.json({ access: 'allowed' })
      if (url.endsWith('/preview')) return Response.json(makePreview())
      if (url.endsWith('/execute')) {
        return Response.json(
          {
            code: 'target_replaced',
            message: 'Pod shop/checkout-0 was replaced.',
            retry: 'none',
            dispatch: 'not_dispatched',
          },
          { status: 409 },
        )
      }
      return Response.json({})
    })
    await act(async () => buttonsByText('Evict Pod')[0].click())
    await vi.waitFor(() => expect(buttonsByText('Evict Pod').at(-1)!.disabled).toBe(false))
    await act(async () => buttonsByText('Evict Pod').at(-1)!.click())
    await vi.waitFor(() => {
      expect(document.body.textContent).toContain('Target changed')
      expect(document.body.textContent).toContain('Pod shop/checkout-0 was replaced. Close and reselect it before trying again.')
      expect(document.body.textContent).toContain('Reselection required')
      expect(buttonsByText('Evict Pod').at(-1)!.disabled).toBe(true)
    })
    expect(document.body.textContent).not.toContain('Radar could not tell whether this took effect')
    expect(showApiSuccess).not.toHaveBeenCalled()
    await act(async () => {})
    expect(calls.map((c) => c.url)).toEqual([
      '/api/resource-actions/core/Pod/evict/preview',
      '/api/resource-actions/core/Pod/evict/execute',
    ])
    expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: ['resources', 'pods'] })
    expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: ['resource', 'pods', 'shop', 'checkout-0'] })
  })

  it('retains target_replaced notice across early and late same-locator Pod UID changes without extra preview/execute, and dismisses on target/connection switch or other errors', async () => {
    seedCapabilities()
    let resolveExecute!: (res: Response) => void
    const targetReplacedResponse = () =>
      Response.json(
        {
          code: 'target_replaced',
          message: 'Pod shop/checkout-0 was replaced.',
          retry: 'none',
          dispatch: 'not_dispatched',
        },
        { status: 409 },
      )

    stubFetch(({ url }) => {
      if (url.endsWith('/access')) return Response.json({ access: 'allowed' })
      if (url.endsWith('/preview')) return Response.json(makePreview())
      if (url.endsWith('/execute')) return new Promise<Response>((resolve) => { resolveExecute = resolve })
      return Response.json({})
    })

    const podWith = (overrides: { name?: string; uid: string }): PodEvictTarget => ({
      ...basePod,
      metadata: { ...basePod.metadata, ...overrides },
    })

    const startDeferredExecute = async () => {
      calls.length = 0
      await renderNode(<PodEvictHarness pod={basePod} />)
      await vi.waitFor(() => expect(buttonsByText('Evict Pod')).toHaveLength(1))
      await act(async () => buttonsByText('Evict Pod')[0].click())
      await vi.waitFor(() => expect(buttonsByText('Evict Pod').at(-1)!.disabled).toBe(false))
      await act(async () => buttonsByText('Evict Pod').at(-1)!.click())
      await vi.waitFor(() => expect(calls.filter((c) => c.url.endsWith('/execute'))).toHaveLength(1))
    }

    const expectRetainedNotice = async () => {
      await vi.waitFor(() => {
        expect(document.querySelectorAll('[role="dialog"]')).toHaveLength(1)
        expect(document.body.textContent).toContain('Target changed')
        expect(document.body.textContent).toContain('Pod shop/checkout-0 was replaced. Close and reselect it before trying again.')
        expect(document.body.textContent).toContain('Reselection required')
        expect(buttonsByText('Evict Pod').at(-1)!.disabled).toBe(true)
      })
      expect(showApiSuccess).not.toHaveBeenCalled()
      expect(calls.filter((c) => c.url.endsWith('/preview'))).toHaveLength(1)
      expect(calls.filter((c) => c.url.endsWith('/execute'))).toHaveLength(1)
    }

    // Early order: replacement UID renders before deferred 409 target_replaced settles.
    await startDeferredExecute()
    await renderNode(<PodEvictHarness pod={podWith({ uid: 'pod-uid-4' })} />)
    await act(async () => { resolveExecute(targetReplacedResponse()) })
    await expectRetainedNotice()

    // Another same-locator UID refetch keeps the retained notice visible with zero extra preview/execute.
    await renderNode(<PodEvictHarness pod={podWith({ uid: 'pod-uid-5' })} />)
    await expectRetainedNotice()

    // Different Pod locator closes the retained notice immediately without extra preview/execute.
    await renderNode(<PodEvictHarness pod={podWith({ name: 'checkout-1', uid: 'pod-uid-other' })} />)
    await vi.waitFor(() => expect(document.querySelectorAll('[role="dialog"]')).toHaveLength(0))
    expect(calls.filter((c) => c.url.endsWith('/preview'))).toHaveLength(1)
    expect(calls.filter((c) => c.url.endsWith('/execute'))).toHaveLength(1)

    // Late order through shared #2999 retention: 409 target_replaced settles first, then replacement UID renders.
    await startDeferredExecute()
    await act(async () => { resolveExecute(targetReplacedResponse()) })
    await expectRetainedNotice()
    await renderNode(<PodEvictHarness pod={podWith({ uid: 'pod-uid-4' })} />)
    await expectRetainedNotice()

    // Switching cluster connection closes the retained notice even at the same locator.
    await act(async () => { observeConnectionStatus({ connectionId: 'conn-2' }) })
    await vi.waitFor(() => expect(document.querySelectorAll('[role="dialog"]')).toHaveLength(0))

    // Connection switch while deferred target_replaced is in flight dismisses it instead of retaining.
    await act(async () => { observeConnectionStatus({ connectionId: 'conn-1' }) })
    await startDeferredExecute()
    await act(async () => { observeConnectionStatus({ connectionId: 'conn-2' }) })
    await act(async () => { resolveExecute(targetReplacedResponse()) })
    await vi.waitFor(() => expect(document.querySelectorAll('[role="dialog"]')).toHaveLength(0))
    expect(calls.filter((c) => c.url.endsWith('/preview'))).toHaveLength(1)
    expect(calls.filter((c) => c.url.endsWith('/execute'))).toHaveLength(1)

    // Non-target_replaced deferred error after UID change is still dismissed.
    await act(async () => { observeConnectionStatus({ connectionId: 'conn-1' }) })
    await startDeferredExecute()
    await renderNode(<PodEvictHarness pod={podWith({ uid: 'pod-uid-6' })} />)
    await act(async () => {
      resolveExecute(
        Response.json(
          { code: 'temporarily_unavailable', message: 'PDB refusal', retry: 'later', dispatch: 'not_dispatched' },
          { status: 429 },
        ),
      )
    })
    await vi.waitFor(() => expect(document.querySelectorAll('[role="dialog"]')).toHaveLength(0))
  })

  it('wires WorkloadView Pod detail to exact /access, skips inactive drawer layers, and runs confirmed eviction', async () => {
    seedCapabilities()
    const fullPod = {
      ...basePod,
      spec: { ...basePod.spec, containers: [{ name: 'app', image: 'nginx:1.27' }] },
      status: { phase: 'Running', containerStatuses: [{ name: 'app', ready: true, state: { running: {} } }] },
    }
    client.setQueryData(['api-resources'], [])

    stubFetch(({ url, body }) => {
      if (url.endsWith('/resources/pods/shop/checkout-0')) return Response.json({ resource: fullPod, relationships: {} })
      if (url.endsWith('/capabilities')) {
        return Response.json({
          features: { resourceActions: true },
          reviewedActions: { contractVersion: 1, actions: [POD_EVICT_ID] },
        })
      }
      if (url.endsWith('/connection-status')) return Response.json({ state: 'connected', context: 'prod-cluster', connectionId: 'conn-1' })
      if (url.endsWith('/core/Pod/evict/access')) return Response.json({ access: 'allowed' })
      if (url.endsWith('/core/Pod/evict/preview')) return Response.json(makePreview())
      if (url.endsWith('/core/Pod/evict/execute')) return makeAcceptedExecuteResponse(body?.executionId)
      if (url.includes('/audit/') || url.includes('/api-resources') || url.includes('/events') || url.includes('/changes') || url.includes('/issues')) return Response.json([])
      return Response.json({ error: 'not mocked' }, { status: 404 })
    })

    const renderWorkload = (active: boolean) =>
      renderNode(
        <ConnectionProvider>
          <ToastProvider>
            <DockProvider>
              <MemoryRouter initialEntries={['/workload/pods/shop/checkout-0']}>
                <WorkloadView kind="pods" namespace="shop" name="checkout-0" group="" onBack={() => {}} expanded={false} active={active} />
              </MemoryRouter>
            </DockProvider>
          </ToastProvider>
        </ConnectionProvider>,
      )

    // Inactive drawer layer must not query /access or render Evict Pod.
    await renderWorkload(false)
    expect(calls.filter((c) => c.url.endsWith('/core/Pod/evict/access'))).toHaveLength(0)
    expect(buttonsByText('Evict Pod')).toHaveLength(0)

    // Active Pod detail queries exact /access once, previews once, and accepts only after confirm.
    await renderWorkload(true)
    await vi.waitFor(() => expect(buttonsByText('Evict Pod')).toHaveLength(1))
    expect(calls.filter((c) => c.url.endsWith('/core/Pod/evict/access'))).toEqual([{
      url: '/api/resource-actions/core/Pod/evict/access',
      method: 'POST',
      body: { target: { namespace: 'shop', name: 'checkout-0' } },
      connectionId: 'conn-1',
    }])

    await act(async () => buttonsByText('Evict Pod')[0].click())
    await vi.waitFor(() => expect(buttonsByText('Evict Pod').at(-1)!.disabled).toBe(false))
    expect(calls.filter((c) => c.url.endsWith('/core/Pod/evict/preview'))).toHaveLength(1)
    expect(calls.filter((c) => c.url.endsWith('/core/Pod/evict/execute'))).toHaveLength(0)

    await act(async () => buttonsByText('Evict Pod').at(-1)!.click())
    await vi.waitFor(() => expect(showApiSuccess).toHaveBeenCalledWith('Eviction accepted', expect.any(String)))
    expect(calls.filter((c) => c.url.endsWith('/core/Pod/evict/execute'))).toHaveLength(1)
  })
})
