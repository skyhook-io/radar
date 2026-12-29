// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { focusManager, QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { DockProvider, useDock, type Issue, type IssueExpansion } from '@skyhook-io/k8s-ui'
import { setApiBase } from '../../api/config'
import { usePodCrashEvidence } from '../../api/client'
import { CapabilitiesProvider } from '../../contexts/CapabilitiesContext'
import { resolveIssueCrashTarget, useIssueExpansion } from './useIssueExpansion'

const roots: ReturnType<typeof createRoot>[] = []
const clients: QueryClient[] = []

beforeEach(() => {
  vi.useFakeTimers()
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
  focusManager.setFocused(true)
  setApiBase('/api')
})

afterEach(() => {
  roots.splice(0).forEach((root) => act(() => root.unmount()))
  clients.splice(0).forEach((client) => client.clear())
  focusManager.setFocused(undefined)
  vi.unstubAllGlobals()
  vi.useRealTimers()
})

const workloadCrashIssue: Issue = {
  id: 'crash-vllm',
  severity: 'critical',
  source: 'problem',
  category: 'crashloop',
  category_group: 'runtime',
  grouping_scope: 'workload',
  kind: 'Deployment',
  group: 'apps',
  namespace: 'ml',
  name: 'vllm',
  reason: 'CrashLoopBackOff',
  representative_pod: 'vllm-zz-rep',
  members: [
    { kind: 'Pod', namespace: 'ml', name: 'vllm-aa-other' },
    { kind: 'Pod', namespace: 'ml', name: 'vllm-bb-other' },
  ],
  members_truncated: true,
  restart_count: 6,
  last_terminated_reason: 'Error',
  restart_loop: {
    container: 'vllm',
    restart_count: 6,
    last_exit_code: 1,
    last_finished_at: '2026-12-29T10:00:00Z',
  },
}

describe('resolveIssueCrashTarget', () => {
  it('picks representative_pod over alphabetical members[0]', () => {
    const target = resolveIssueCrashTarget(workloadCrashIssue)
    expect(target).toMatchObject({
      namespace: 'ml',
      podName: 'vllm-zz-rep',
      preferredContainer: 'vllm',
    })
  })

  it('refuses ambiguous multi-pod workload without representative_pod', () => {
    const ambiguous: Issue = {
      ...workloadCrashIssue,
      representative_pod: undefined,
      members_truncated: false,
    }
    expect(resolveIssueCrashTarget(ambiguous)).toBeNull()
  })

  it('accepts direct Pod issues and single non-truncated Pod member fallback', () => {
    const podIssue: Issue = {
      ...workloadCrashIssue,
      kind: 'Pod',
      group: '',
      name: 'solo-pod',
      representative_pod: undefined,
      members: undefined,
    }
    expect(resolveIssueCrashTarget(podIssue)?.podName).toBe('solo-pod')

    const singleMember: Issue = {
      ...workloadCrashIssue,
      representative_pod: undefined,
      members_truncated: false,
      members: [{ kind: 'Pod', namespace: 'ml', name: 'only-pod' }],
    }
    expect(resolveIssueCrashTarget(singleMember)?.podName).toBe('only-pod')
  })

  it('skips OOMKilled and non-crashloop categories such as init_container_failed', () => {
    expect(resolveIssueCrashTarget({ ...workloadCrashIssue, category: 'oom_killed' })).toBeNull()
    expect(resolveIssueCrashTarget({ ...workloadCrashIssue, category: 'init_container_failed' })).toBeNull()
    expect(resolveIssueCrashTarget({ ...workloadCrashIssue, last_terminated_reason: 'OOMKilled' })).toBeNull()
  })
})

describe('useIssueExpansion crash evidence', () => {
  interface Captured {
    open?: (issue: Issue | null) => void
    expansion?: IssueExpansion
    dockTabs?: ReturnType<typeof useDock>['tabs']
  }

  function Probe({
    issue,
    disableCrashEvidence,
    onRender,
  }: {
    issue: Issue
    disableCrashEvidence?: boolean
    onRender: (captured: Captured) => void
  }) {
    const { onOpenIssueChange, expandedIssue } = useIssueExpansion(undefined, { disableCrashEvidence })
    const dock = useDock()
    onRender({ open: onOpenIssueChange, expansion: expandedIssue(issue), dockTabs: dock.tabs })
    return null
  }

  async function setup({
    issue = workloadCrashIssue,
    flag = true,
    canViewLogs = true,
    disableCrashEvidence = false,
    evidenceBody = {
      podName: 'vllm-zz-rep',
      namespace: 'ml',
      podUID: 'uid-rep',
      containers: ['init-cfg', 'vllm'],
      initContainers: ['init-cfg'],
      evidence: [
        {
          container: 'vllm',
          logSource: 'previous',
          restartCount: 6,
          finishedAt: '2026-12-29T10:00:00Z',
          exitCode: 1,
          reason: 'Error',
          status: 'ok',
          logLine: 'RuntimeError: NCCL error',
          logLineSelection: 'fatal_pattern',
        },
      ],
    },
  }: {
    issue?: Issue
    flag?: boolean
    canViewLogs?: boolean
    disableCrashEvidence?: boolean
    evidenceBody?: object
  } = {}) {
    const requests: URL[] = []
    vi.stubGlobal('fetch', vi.fn(async (input: string) => {
      const url = new URL(input, 'http://localhost')
      requests.push(url)
      if (url.pathname.endsWith('/capabilities')) {
        return new Response(JSON.stringify({
          version: 'v1.30.0',
          logs: canViewLogs,
          features: { resourceIssues: true, issueCorrelation: true, podCrashEvidence: flag },
        }), { status: 200, headers: { 'Content-Type': 'application/json' } })
      }
      if (url.pathname.includes('/issues/resource/')) {
        return new Response(JSON.stringify({
          issues: [{ ...issue, correlated_changes: [], no_recent_changes: { window_seconds: 3600 } }],
          coverage: 'ok',
        }), { status: 200, headers: { 'Content-Type': 'application/json' } })
      }
      if (url.pathname.endsWith('/crash-evidence')) {
        return new Response(JSON.stringify(evidenceBody), { status: 200, headers: { 'Content-Type': 'application/json' } })
      }
      return new Response(JSON.stringify({}), { status: 200, headers: { 'Content-Type': 'application/json' } })
    }))

    const client = new QueryClient({ defaultOptions: { queries: { retry: false, refetchOnWindowFocus: false } } })
    clients.push(client)
    const root = createRoot(document.createElement('div'))
    roots.push(root)
    const captured: Captured = {}
    await act(async () => {
      root.render(
        <QueryClientProvider client={client}>
          <CapabilitiesProvider>
            <DockProvider>
              <Probe issue={issue} disableCrashEvidence={disableCrashEvidence} onRender={(next) => Object.assign(captured, next)} />
            </DockProvider>
          </CapabilitiesProvider>
        </QueryClientProvider>,
      )
    })
    const settle = async (ms = 50) => { await act(async () => { await vi.advanceTimersByTimeAsync(ms) }) }
    await settle()
    const crashRequests = () => requests.filter((u) => u.pathname.endsWith('/crash-evidence'))
    return { captured, settle, crashRequests }
  }

  it('fetches representative pod crash evidence lazily on expand and opens previous logs tab', async () => {
    const h = await setup()
    expect(h.crashRequests()).toHaveLength(0)

    await act(async () => { h.captured.open!(workloadCrashIssue) })
    await h.settle()

    expect(h.crashRequests()).toHaveLength(1)
    expect(h.crashRequests()[0].pathname).toBe('/api/pods/ml/vllm-zz-rep/crash-evidence')
    expect(h.captured.expansion?.crashEvidence).toMatchObject({
      status: 'ok',
      podName: 'vllm-zz-rep',
      entry: { container: 'vllm', logLine: 'RuntimeError: NCCL error', logLineSelection: 'fatal_pattern' },
    })

    const okEvidence = h.captured.expansion?.crashEvidence
    if (okEvidence?.status === 'ok') {
      await act(async () => {
        okEvidence.onOpenLogs?.({
          namespace: 'ml',
          podName: 'vllm-zz-rep',
          containerName: 'vllm',
          containers: ['init-cfg', 'vllm'],
          initContainers: ['init-cfg'],
          previous: true,
        })
      })
    }
    expect(h.captured.dockTabs).toHaveLength(1)
    expect(h.captured.dockTabs![0]).toMatchObject({
      type: 'logs',
      podName: 'vllm-zz-rep',
      containerName: 'vllm',
      initialPrevious: true,
      logRequest: expect.objectContaining({ container: 'vllm', previous: true }),
    })
  })

  it('skips fetching when disableCrashEvidence is true, when logs access is denied, or when flag is absent', async () => {
    const disabled = await setup({ disableCrashEvidence: true })
    await act(async () => { disabled.captured.open!(workloadCrashIssue) })
    await disabled.settle()
    expect(disabled.crashRequests()).toHaveLength(0)

    const denied = await setup({ canViewLogs: false })
    await act(async () => { denied.captured.open!(workloadCrashIssue) })
    await denied.settle()
    expect(denied.crashRequests()).toHaveLength(0)

    const unsupported = await setup({ flag: false })
    await act(async () => { unsupported.captured.open!(workloadCrashIssue) })
    await unsupported.settle()
    expect(unsupported.crashRequests()).toHaveLength(0)
  })

  it('rejects restart-count mismatches and suppresses log_tail or missing restart_loop container', async () => {
    const staleRun = await setup({
      evidenceBody: {
        podName: 'vllm-zz-rep',
        namespace: 'ml',
        podUID: 'uid-rep',
        containers: ['vllm'],
        evidence: [{
          container: 'vllm',
          logSource: 'previous',
          restartCount: 7,
          status: 'ok',
          logLine: 'RuntimeError: from restart 7',
          logLineSelection: 'fatal_pattern',
        }],
      },
    })
    await act(async () => { staleRun.captured.open!(workloadCrashIssue) })
    await staleRun.settle()
    expect(staleRun.captured.expansion?.crashEvidence).toBeUndefined()

    const noisy = await setup({
      evidenceBody: {
        podName: 'vllm-zz-rep',
        namespace: 'ml',
        podUID: 'uid-rep',
        containers: ['vllm'],
        evidence: [{
          container: 'vllm',
          logSource: 'previous',
          restartCount: 6,
          status: 'ok',
          logLine: 'INFO server exiting',
          logLineSelection: 'log_tail',
        }],
      },
    })
    await act(async () => { noisy.captured.open!(workloadCrashIssue) })
    await noisy.settle()
    expect(noisy.captured.expansion?.crashEvidence).toBeUndefined()

    const wrongContainer = await setup({
      evidenceBody: {
        podName: 'vllm-zz-rep',
        namespace: 'ml',
        podUID: 'uid-rep',
        containers: ['vllm', 'sidecar'],
        evidence: [{
          container: 'sidecar',
          logSource: 'previous',
          restartCount: 6,
          finishedAt: '2026-12-29T10:00:00Z',
          status: 'ok',
          logLine: 'FATAL: sidecar died',
          logLineSelection: 'fatal_pattern',
        }],
      },
    })
    await act(async () => { wrongContainer.captured.open!(workloadCrashIssue) })
    await wrongContainer.settle()
    expect(wrongContainer.captured.expansion?.crashEvidence).toBeUndefined()

    // Exact-second finishedAt mismatch (even 1s off) must be rejected.
    const skewedFinish = await setup({
      evidenceBody: {
        podName: 'vllm-zz-rep',
        namespace: 'ml',
        podUID: 'uid-rep',
        containers: ['vllm'],
        evidence: [{
          container: 'vllm',
          logSource: 'previous',
          restartCount: 6,
          finishedAt: '2026-12-29T10:00:01Z',
          status: 'ok',
          logLine: 'RuntimeError: different second',
          logLineSelection: 'fatal_pattern',
        }],
      },
    })
    await act(async () => { skewedFinish.captured.open!(workloadCrashIssue) })
    await skewedFinish.settle()
    expect(skewedFinish.captured.expansion?.crashEvidence).toBeUndefined()

    // Waiting(6) -> Running(7) with identical last_finished_at stays accepted.
    const tickedRestartSameCrash = await setup({
      evidenceBody: {
        podName: 'vllm-zz-rep',
        namespace: 'ml',
        podUID: 'uid-rep',
        containers: ['vllm'],
        evidence: [{
          container: 'vllm',
          logSource: 'previous',
          restartCount: 7,
          finishedAt: '2026-12-29T10:00:00Z',
          status: 'ok',
          logLine: 'RuntimeError: same crash while attempt 7 runs',
          logLineSelection: 'fatal_pattern',
        }],
      },
    })
    await act(async () => { tickedRestartSameCrash.captured.open!(workloadCrashIssue) })
    await tickedRestartSameCrash.settle()
    expect(tickedRestartSameCrash.captured.expansion?.crashEvidence).toMatchObject({
      status: 'ok',
      entry: { logLine: 'RuntimeError: same crash while attempt 7 runs' },
    })

    // Without restart_loop, pod-wide issue.restart_count (e.g. init=1 + app=2 = 3)
    // must NOT reject valid single-container evidence whose container restartCount is 2.
    const noRestartLoopIssue: Issue = {
      ...workloadCrashIssue,
      restart_loop: undefined,
      restart_count: 3,
    }
    const multiContainerSum = await setup({
      issue: noRestartLoopIssue,
      evidenceBody: {
        podName: 'vllm-zz-rep',
        namespace: 'ml',
        podUID: 'uid-rep',
        containers: ['init-cfg', 'vllm'],
        initContainers: ['init-cfg'],
        evidence: [{
          container: 'vllm',
          logSource: 'previous',
          restartCount: 2,
          finishedAt: '2026-12-29T10:00:00Z',
          status: 'ok',
          logLine: 'RuntimeError: container restarted twice',
          logLineSelection: 'fatal_pattern',
        }],
      },
    })
    await act(async () => { multiContainerSum.captured.open!(noRestartLoopIssue) })
    await multiContainerSum.settle()
    expect(multiContainerSum.captured.expansion?.crashEvidence).toMatchObject({
      status: 'ok',
      entry: { logLine: 'RuntimeError: container restarted twice' },
    })
  })

  it('evicts cached crash evidence on 403 so a subsequent 503 cannot resurface denied logs', async () => {
    let crashAttempt = 0
    vi.stubGlobal('fetch', vi.fn(async (input: string) => {
      const url = new URL(input, 'http://localhost')
      if (url.pathname.endsWith('/capabilities')) {
        return new Response(JSON.stringify({
          version: 'v1.30.0',
          logs: true,
          features: { resourceIssues: true, issueCorrelation: true, podCrashEvidence: true },
        }), { status: 200, headers: { 'Content-Type': 'application/json' } })
      }
      if (url.pathname.includes('/issues/resource/')) {
        return new Response(JSON.stringify({
          issues: [{ ...workloadCrashIssue, correlated_changes: [], no_recent_changes: { window_seconds: 3600 } }],
          coverage: 'ok',
        }), { status: 200, headers: { 'Content-Type': 'application/json' } })
      }
      if (url.pathname.endsWith('/crash-evidence')) {
        crashAttempt++
        if (crashAttempt === 1) {
          return new Response(JSON.stringify({
            podName: 'vllm-zz-rep',
            namespace: 'ml',
            podUID: 'uid-rep',
            containers: ['vllm'],
            evidence: [{
              container: 'vllm',
              logSource: 'previous',
              restartCount: 6,
              finishedAt: '2026-12-29T10:00:00Z',
              status: 'ok',
              logLine: 'RuntimeError: authorized log',
              logLineSelection: 'fatal_pattern',
            }],
          }), { status: 200, headers: { 'Content-Type': 'application/json' } })
        }
        if (crashAttempt === 2) {
          return new Response(JSON.stringify({ error: 'forbidden' }), { status: 403, headers: { 'Content-Type': 'application/json' } })
        }
        return new Response(JSON.stringify({ error: 'upstream unavailable' }), { status: 503, headers: { 'Content-Type': 'application/json' } })
      }
      return new Response(JSON.stringify({}), { status: 200, headers: { 'Content-Type': 'application/json' } })
    }))

    const client = new QueryClient({ defaultOptions: { queries: { retry: false, refetchOnWindowFocus: false } } })
    clients.push(client)
    const root = createRoot(document.createElement('div'))
    roots.push(root)
    const captured: Captured = {}
    await act(async () => {
      root.render(
        <QueryClientProvider client={client}>
          <CapabilitiesProvider>
            <DockProvider>
              <Probe issue={workloadCrashIssue} onRender={(next) => Object.assign(captured, next)} />
            </DockProvider>
          </CapabilitiesProvider>
        </QueryClientProvider>,
      )
    })
    const settle = async (ms = 50) => { await act(async () => { await vi.advanceTimersByTimeAsync(ms) }) }
    await settle()

    await act(async () => { captured.open!(workloadCrashIssue) })
    await settle()
    expect(captured.expansion?.crashEvidence).toMatchObject({ status: 'ok', entry: { logLine: 'RuntimeError: authorized log' } })

    // 200 -> 403 evicts cached data and suppresses excerpt.
    await act(async () => { void client.refetchQueries({ queryKey: ['pod-crash-evidence'] }) })
    await settle(200)
    expect(captured.expansion?.crashEvidence).toBeUndefined()

    // 403 -> 503 must NOT resurrect the previously evicted 200 excerpt.
    await act(async () => { void client.refetchQueries({ queryKey: ['pod-crash-evidence'] }) })
    await settle(15_000)
    expect(captured.expansion?.crashEvidence?.status).toBe('error')
  })

  it('reactively hides a second mounted surface on 403 without a refetch storm and recovers cleanly on 200', async () => {
    let deny = false
    let crashFetches = 0
    let version = 1
    vi.stubGlobal('fetch', vi.fn(async (input: string) => {
      const url = new URL(input, 'http://localhost')
      if (url.pathname.endsWith('/capabilities')) {
        return new Response(JSON.stringify({
          version: 'v1.30.0',
          logs: true,
          features: { resourceIssues: true, issueCorrelation: true, podCrashEvidence: true },
        }), { status: 200, headers: { 'Content-Type': 'application/json' } })
      }
      if (url.pathname.endsWith('/crash-evidence')) {
        crashFetches++
        if (deny) {
          return new Response(JSON.stringify({ error: 'forbidden' }), { status: 403, headers: { 'Content-Type': 'application/json' } })
        }
        return new Response(JSON.stringify({
          podName: 'vllm-zz-rep',
          namespace: 'ml',
          podUID: 'uid-rep',
          containers: ['vllm'],
          evidence: [{
            container: 'vllm',
            logSource: 'previous',
            restartCount: 6,
            finishedAt: '2026-12-29T10:00:00Z',
            status: 'ok',
            logLine: `RuntimeError: shared pod log v${version}`,
            logLineSelection: 'fatal_pattern',
          }],
        }), { status: 200, headers: { 'Content-Type': 'application/json' } })
      }
      return new Response(JSON.stringify({}), { status: 200, headers: { 'Content-Type': 'application/json' } })
    }))

    let surfaceAData: unknown
    let surfaceBData: unknown
    let refetchA!: () => Promise<unknown>
    function DualSurfaceProbe() {
      const a = usePodCrashEvidence('ml', 'vllm-zz-rep', 'issues-fp-1', true)
      const b = usePodCrashEvidence('ml', 'vllm-zz-rep', 'drawer-fp-2', true)
      surfaceAData = a.data
      surfaceBData = b.data
      refetchA = a.refetch
      return null
    }

    const client = new QueryClient({ defaultOptions: { queries: { retry: false, refetchOnWindowFocus: false } } })
    clients.push(client)
    const root = createRoot(document.createElement('div'))
    roots.push(root)
    await act(async () => {
      root.render(
        <QueryClientProvider client={client}>
          <CapabilitiesProvider>
            <DualSurfaceProbe />
          </CapabilitiesProvider>
        </QueryClientProvider>,
      )
    })
    await act(async () => { await vi.advanceTimersByTimeAsync(100) })
    expect(surfaceAData).toBeDefined()
    expect(surfaceBData).toBeDefined()
    expect(crashFetches).toBe(2)

    // Trigger 403 on surface A only — surface B (different fingerprint) must
    // reactively clear without triggering any ping-pong refetch on B or A.
    deny = true
    await act(async () => { void refetchA() })
    await act(async () => { await vi.advanceTimersByTimeAsync(2000) })
    expect(surfaceAData).toBeUndefined()
    expect(surfaceBData).toBeUndefined()
    expect(crashFetches).toBe(3)

    // When access is restored and surface A succeeds with 200, surface B
    // invalidates and fetches fresh v2 data without flashing pre-denial v1.
    deny = false
    version = 2
    await act(async () => { void refetchA() })
    await act(async () => { await vi.advanceTimersByTimeAsync(200) })
    expect(surfaceAData).toMatchObject({ evidence: [{ logLine: 'RuntimeError: shared pod log v2' }] })
    expect(surfaceBData).toMatchObject({ evidence: [{ logLine: 'RuntimeError: shared pod log v2' }] })
    expect(crashFetches).toBe(5)
  })

  it('scopes denial versions per Pod so an unrelated Pod 403 does not block recovery', async () => {
    let podXDenied = true
    let resolvePodXRecovery: ((res: Response) => void) | null = null
    let holdPodX = false

    vi.stubGlobal('fetch', vi.fn(async (input: string) => {
      const url = new URL(input, 'http://localhost')
      if (url.pathname.endsWith('/capabilities')) {
        return new Response(JSON.stringify({
          version: 'v1.30.0',
          logs: true,
          features: { resourceIssues: true, issueCorrelation: true, podCrashEvidence: true },
        }), { status: 200, headers: { 'Content-Type': 'application/json' } })
      }
      if (url.pathname === '/api/pods/ml/pod-x/crash-evidence') {
        if (podXDenied) {
          return new Response(JSON.stringify({ error: 'forbidden' }), { status: 403, headers: { 'Content-Type': 'application/json' } })
        }
        if (holdPodX) {
          return await new Promise<Response>((resolve) => { resolvePodXRecovery = resolve })
        }
      }
      if (url.pathname === '/api/pods/ml/pod-y/crash-evidence') {
        return new Response(JSON.stringify({ error: 'forbidden' }), { status: 403, headers: { 'Content-Type': 'application/json' } })
      }
      return new Response(JSON.stringify({}), { status: 200, headers: { 'Content-Type': 'application/json' } })
    }))

    let podXData: unknown
    let refetchX!: () => Promise<unknown>
    let refetchY!: () => Promise<unknown>
    function TwoPodProbe() {
      const x = usePodCrashEvidence('ml', 'pod-x', 'fp-x', true)
      const y = usePodCrashEvidence('ml', 'pod-y', 'fp-y', true)
      podXData = x.data
      refetchX = x.refetch
      refetchY = y.refetch
      return null
    }

    const client = new QueryClient({ defaultOptions: { queries: { retry: false, refetchOnWindowFocus: false } } })
    clients.push(client)
    const root = createRoot(document.createElement('div'))
    roots.push(root)
    await act(async () => {
      root.render(
        <QueryClientProvider client={client}>
          <CapabilitiesProvider>
            <TwoPodProbe />
          </CapabilitiesProvider>
        </QueryClientProvider>,
      )
    })
    await act(async () => { await vi.advanceTimersByTimeAsync(100) })
    expect(podXData).toBeUndefined()

    // Start Pod X recovery fetch, let unrelated Pod Y fail 403 while X is in flight.
    podXDenied = false
    holdPodX = true
    await act(async () => { void refetchX() })
    await act(async () => { void refetchY() })
    await act(async () => { await vi.advanceTimersByTimeAsync(50) })

    // Complete Pod X authorized 200 — must clear Pod X's denial despite Pod Y's 403.
    await act(async () => {
      resolvePodXRecovery?.(new Response(JSON.stringify({
        podName: 'pod-x',
        namespace: 'ml',
        podUID: 'uid-x',
        containers: ['app'],
        evidence: [{
          container: 'app',
          logSource: 'previous',
          restartCount: 2,
          status: 'ok',
          logLine: 'RuntimeError: pod-x recovered',
          logLineSelection: 'fatal_pattern',
        }],
      }), { status: 200, headers: { 'Content-Type': 'application/json' } }))
      await vi.advanceTimersByTimeAsync(50)
    })
    expect(podXData).toMatchObject({ evidence: [{ logLine: 'RuntimeError: pod-x recovered' }] })
  })

  it('adopts a newer live correlation snapshot without hiding Recent Changes or crash evidence', async () => {
    const newerIssue: Issue = {
      ...workloadCrashIssue,
      restart_count: 7,
      last_seen: '2026-12-29T10:00:20Z',
      restart_loop: {
        ...workloadCrashIssue.restart_loop!,
        restart_count: 7,
        last_finished_at: '2026-12-29T10:00:15Z',
      },
      correlated_changes: [],
      no_recent_changes: { window_seconds: 3600 },
    }
    let correlationCalls = 0
    vi.stubGlobal('fetch', vi.fn(async (input: string) => {
      const url = new URL(input, 'http://localhost')
      if (url.pathname.endsWith('/capabilities')) {
        return new Response(JSON.stringify({
          version: 'v1.30.0',
          logs: true,
          features: { resourceIssues: true, issueCorrelation: true, podCrashEvidence: true },
        }), { status: 200, headers: { 'Content-Type': 'application/json' } })
      }
      if (url.pathname.includes('/issues/resource/')) {
        correlationCalls++
        return new Response(JSON.stringify({ issues: [newerIssue], coverage: 'ok' }), {
          status: 200,
          headers: { 'Content-Type': 'application/json' },
        })
      }
      if (url.pathname.endsWith('/crash-evidence')) {
        return new Response(JSON.stringify({
          podName: 'vllm-zz-rep',
          namespace: 'ml',
          podUID: 'uid-rep',
          containers: ['vllm'],
          evidence: [{
            container: 'vllm',
            logSource: 'previous',
            restartCount: 7,
            finishedAt: '2026-12-29T10:00:15Z',
            status: 'ok',
            logLine: 'RuntimeError: live restart 7 error',
            logLineSelection: 'fatal_pattern',
          }],
        }), { status: 200, headers: { 'Content-Type': 'application/json' } })
      }
      return new Response(JSON.stringify({}), { status: 200, headers: { 'Content-Type': 'application/json' } })
    }))

    const client = new QueryClient({ defaultOptions: { queries: { retry: false, refetchOnWindowFocus: false } } })
    clients.push(client)
    const root = createRoot(document.createElement('div'))
    roots.push(root)
    const captured: Captured = {}
    await act(async () => {
      root.render(
        <QueryClientProvider client={client}>
          <CapabilitiesProvider>
            <DockProvider>
              <Probe issue={workloadCrashIssue} onRender={(next) => Object.assign(captured, next)} />
            </DockProvider>
          </CapabilitiesProvider>
        </QueryClientProvider>,
      )
    })
    await act(async () => { await vi.advanceTimersByTimeAsync(50) })
    await act(async () => { captured.open!(workloadCrashIssue) })
    await act(async () => { await vi.advanceTimersByTimeAsync(100) })

    // Live correlation (restart 7) is newer than the 30s-cached list row (restart 6):
    // must keep Recent Changes, match live restart 7 evidence, and NOT double-fetch correlation.
    expect(correlationCalls).toBe(1)
    expect(captured.expansion?.issue?.no_recent_changes).toEqual({ window_seconds: 3600 })
    expect(captured.expansion?.issue?.restart_loop?.restart_count).toBe(7)
    expect(captured.expansion?.crashEvidence).toMatchObject({
      status: 'ok',
      entry: { restartCount: 7, logLine: 'RuntimeError: live restart 7 error' },
    })
  })

  it('preserves Recent Changes when live openIssue advances ahead of cached correlation', async () => {
    const advancedOpenIssue: Issue = {
      ...workloadCrashIssue,
      restart_count: 7,
      last_seen: '2026-12-29T10:00:35Z',
      restart_loop: {
        ...workloadCrashIssue.restart_loop!,
        restart_count: 7,
        last_finished_at: '2026-12-29T10:00:30Z',
      },
    }
    let correlationCalls = 0
    let failCorrelationRefresh = false
    vi.stubGlobal('fetch', vi.fn(async (input: string) => {
      const url = new URL(input, 'http://localhost')
      if (url.pathname.endsWith('/capabilities')) {
        return new Response(JSON.stringify({
          version: 'v1.30.0',
          logs: true,
          features: { resourceIssues: true, issueCorrelation: true, podCrashEvidence: true },
        }), { status: 200, headers: { 'Content-Type': 'application/json' } })
      }
      if (url.pathname.includes('/issues/resource/')) {
        correlationCalls++
        if (failCorrelationRefresh) {
          return new Response(JSON.stringify({ error: 'temporary' }), { status: 503, headers: { 'Content-Type': 'application/json' } })
        }
        return new Response(JSON.stringify({
          issues: [{
            ...workloadCrashIssue,
            correlated_changes: [],
            no_recent_changes: { window_seconds: 3600 },
          }],
          coverage: 'ok',
        }), { status: 200, headers: { 'Content-Type': 'application/json' } })
      }
      if (url.pathname.endsWith('/crash-evidence')) {
        return new Response(JSON.stringify({
          podName: 'vllm-zz-rep',
          namespace: 'ml',
          podUID: 'uid-rep',
          containers: ['vllm'],
          evidence: [{
            container: 'vllm',
            logSource: 'previous',
            restartCount: 7,
            finishedAt: '2026-12-29T10:00:30Z',
            status: 'ok',
            logLine: 'RuntimeError: live restart 7 after list poll',
            logLineSelection: 'fatal_pattern',
          }],
        }), { status: 200, headers: { 'Content-Type': 'application/json' } })
      }
      return new Response(JSON.stringify({}), { status: 200, headers: { 'Content-Type': 'application/json' } })
    }))

    const client = new QueryClient({ defaultOptions: { queries: { retry: false, refetchOnWindowFocus: false } } })
    clients.push(client)
    const root = createRoot(document.createElement('div'))
    roots.push(root)
    const captured: Captured = {}
    const renderWith = (issue: Issue) =>
      root.render(
        <QueryClientProvider client={client}>
          <CapabilitiesProvider>
            <DockProvider>
              <Probe issue={issue} onRender={(next) => Object.assign(captured, next)} />
            </DockProvider>
          </CapabilitiesProvider>
        </QueryClientProvider>,
      )

    await act(async () => { renderWith(workloadCrashIssue) })
    await act(async () => { await vi.advanceTimersByTimeAsync(50) })
    await act(async () => { captured.open!(workloadCrashIssue) })
    await act(async () => { await vi.advanceTimersByTimeAsync(100) })
    expect(correlationCalls).toBe(1)

    // List poll advances openIssue to restart 7 while correlation refresh fails
    // with 503 (1 triggered refetch + 1 automatic shouldRetryRadarQuery retry):
    // Recent Changes (no_recent_changes + refreshFailed) must remain visible
    // alongside live restart 7 diagnosis and crash evidence, with no retry loop.
    failCorrelationRefresh = true
    await act(async () => {
      renderWith(advancedOpenIssue)
      captured.open!(advancedOpenIssue)
    })
    await act(async () => { await vi.advanceTimersByTimeAsync(15_000) })

    expect(correlationCalls).toBe(3)
    await act(async () => { await vi.advanceTimersByTimeAsync(10_000) })
    expect(correlationCalls).toBe(3)
    expect(captured.expansion?.issue?.no_recent_changes).toEqual({ window_seconds: 3600 })
    expect(captured.expansion?.issue?.restart_loop?.restart_count).toBe(7)
    expect(captured.expansion?.refreshFailed).toBeDefined()
    expect(captured.expansion?.crashEvidence).toMatchObject({
      status: 'ok',
      entry: { restartCount: 7, logLine: 'RuntimeError: live restart 7 after list poll' },
    })
  })

  it('recovers with identical JSON body, keeps pre-denial data hidden when sibling hits 503, and cancels an in-flight first fetch on recovery', async () => {
    let mode: 'ok' | 'deny' | 'sibling503' = 'ok'
    let callIndex = 0
    vi.stubGlobal('fetch', vi.fn(async (input: string) => {
      const url = new URL(input, 'http://localhost')
      if (url.pathname.endsWith('/capabilities')) {
        return new Response(JSON.stringify({
          version: 'v1.30.0',
          logs: true,
          features: { resourceIssues: true, issueCorrelation: true, podCrashEvidence: true },
        }), { status: 200, headers: { 'Content-Type': 'application/json' } })
      }
      if (url.pathname.endsWith('/crash-evidence')) {
        callIndex++
        if (mode === 'deny') {
          return new Response(JSON.stringify({ error: 'forbidden' }), { status: 403, headers: { 'Content-Type': 'application/json' } })
        }
        // Call 4 is Surface A's identical-body recovery 200; calls 5+ are Surface B's invalidated refetch hitting 503.
        if (mode === 'sibling503' && callIndex >= 5) {
          return new Response(JSON.stringify({ error: 'upstream' }), { status: 503, headers: { 'Content-Type': 'application/json' } })
        }
        // Identical JSON body across pre-denial and post-recovery responses.
        return new Response(JSON.stringify({
          podName: 'vllm-zz-rep',
          namespace: 'ml',
          podUID: 'uid-rep',
          containers: ['vllm'],
          evidence: [{
            container: 'vllm',
            logSource: 'previous',
            restartCount: 6,
            finishedAt: '2026-12-29T10:00:00Z',
            status: 'ok',
            logLine: 'RuntimeError: identical body across recovery',
            logLineSelection: 'fatal_pattern',
          }],
        }), { status: 200, headers: { 'Content-Type': 'application/json' } })
      }
      return new Response(JSON.stringify({}), { status: 200, headers: { 'Content-Type': 'application/json' } })
    }))

    let dataA: unknown
    let dataB: unknown
    let errorB: unknown
    let refetchA!: () => Promise<unknown>
    function DualIdenticalProbe() {
      const a = usePodCrashEvidence('ml', 'vllm-zz-rep', 'fp-a', true)
      const b = usePodCrashEvidence('ml', 'vllm-zz-rep', 'fp-b', true)
      dataA = a.data
      dataB = b.data
      errorB = b.error
      refetchA = a.refetch
      return null
    }

    const client = new QueryClient({ defaultOptions: { queries: { retry: false, refetchOnWindowFocus: false } } })
    clients.push(client)
    const root = createRoot(document.createElement('div'))
    roots.push(root)
    await act(async () => {
      root.render(
        <QueryClientProvider client={client}>
          <CapabilitiesProvider>
            <DualIdenticalProbe />
          </CapabilitiesProvider>
        </QueryClientProvider>,
      )
    })
    await act(async () => { await vi.advanceTimersByTimeAsync(100) })
    expect(dataA).toBeDefined()
    expect(dataB).toBeDefined()

    mode = 'deny'
    await act(async () => { void refetchA() })
    await act(async () => { await vi.advanceTimersByTimeAsync(100) })
    expect(dataA).toBeUndefined()
    expect(dataB).toBeUndefined()

    // Surface A recovers with byte-identical JSON body while Surface B's invalidated refetch hits 503:
    // Surface A must surface its identical-body 200, while Surface B stays hidden and surfaces the 503 error.
    mode = 'sibling503'
    await act(async () => { void refetchA() })
    await act(async () => { await vi.advanceTimersByTimeAsync(15_000) })
    expect(dataA).toMatchObject({ evidence: [{ logLine: 'RuntimeError: identical body across recovery' }] })
    expect(dataB).toBeUndefined()
    expect(errorB).toBeTruthy()
  })

  it('cancels a sibling initial in-flight fetch on recovery and ignores an aborted 403', async () => {
    let fetchNum = 0
    let firstBStarted = false
    let aborted403Observed = false

    vi.stubGlobal('fetch', vi.fn(async (input: string, init?: RequestInit) => {
      const url = new URL(input, 'http://localhost')
      if (url.pathname.endsWith('/capabilities')) {
        return new Response(JSON.stringify({
          version: 'v1.30.0',
          logs: true,
          features: { resourceIssues: true, issueCorrelation: true, podCrashEvidence: true },
        }), { status: 200, headers: { 'Content-Type': 'application/json' } })
      }
      if (url.pathname.endsWith('/crash-evidence')) {
        fetchNum++
        // 1: Surface A initial 403
        if (fetchNum === 1) {
          return new Response(JSON.stringify({ error: 'forbidden' }), { status: 403, headers: { 'Content-Type': 'application/json' } })
        }
        // 2: Surface B initial fetch (no cached data) held in flight across A's recovery.
        // When cancelled on A's recovery, simulate a late 403 body read finishing with signal.aborted === true.
        if (fetchNum === 2) {
          firstBStarted = true
          return await new Promise<Response>((resolve) => {
            init?.signal?.addEventListener('abort', () => {
              aborted403Observed = true
              resolve(new Response(JSON.stringify({ error: 'late-aborted-403' }), { status: 403, headers: { 'Content-Type': 'application/json' } }))
            })
          })
        }
        // 3 (A recovery) and 4 (B fresh post-cancel refetch) succeed with 200.
        return new Response(JSON.stringify({
          podName: 'vllm-race',
          namespace: 'ml',
          podUID: 'uid-race',
          containers: ['vllm'],
          evidence: [{
            container: 'vllm',
            logSource: 'previous',
            restartCount: 2,
            status: 'ok',
            logLine: `RuntimeError: fresh post-recovery #${fetchNum}`,
            logLineSelection: 'fatal_pattern',
          }],
        }), { status: 200, headers: { 'Content-Type': 'application/json' } })
      }
      return new Response(JSON.stringify({}), { status: 200, headers: { 'Content-Type': 'application/json' } })
    }))

    let dataA: unknown
    let dataB: unknown
    let refetchA!: () => Promise<unknown>
    function RaceProbe() {
      const a = usePodCrashEvidence('ml', 'vllm-race', 'fp-a', true)
      const b = usePodCrashEvidence('ml', 'vllm-race', 'fp-b', true)
      dataA = a.data
      dataB = b.data
      refetchA = a.refetch
      return null
    }

    const client = new QueryClient({ defaultOptions: { queries: { retry: false, refetchOnWindowFocus: false } } })
    clients.push(client)
    const root = createRoot(document.createElement('div'))
    roots.push(root)
    await act(async () => {
      root.render(
        <QueryClientProvider client={client}>
          <CapabilitiesProvider>
            <RaceProbe />
          </CapabilitiesProvider>
        </QueryClientProvider>,
      )
    })
    await act(async () => { await vi.advanceTimersByTimeAsync(100) })
    expect(firstBStarted).toBe(true)
    expect(dataA).toBeUndefined()
    expect(dataB).toBeUndefined()

    // Surface A recovers with 200 while B's initial epoch-0 fetch is still pending:
    // B's stale fetch must be aborted (its late 403 ignored) and restarted so both surfaces show 200 data.
    await act(async () => { void refetchA() })
    await act(async () => { await vi.advanceTimersByTimeAsync(200) })
    expect(aborted403Observed).toBe(true)
    expect(dataA).toMatchObject({ evidence: [{ logLine: 'RuntimeError: fresh post-recovery #3' }] })
    expect(dataB).toMatchObject({ evidence: [{ logLine: 'RuntimeError: fresh post-recovery #4' }] })
  })

  it('prefers last_seen over correlation.window_to on diverged representative_pod and preserves withdrawn live timing', async () => {
    const oldRepCorrelation: Issue = {
      ...workloadCrashIssue,
      representative_pod: 'vllm-old-pod',
      last_seen: '2026-12-29T10:00:00Z',
      restart_count: 2,
      restart_loop: {
        ...workloadCrashIssue.restart_loop!,
        restart_count: 2,
        last_finished_at: '2026-12-29T09:59:55Z',
      },
      issue_timing: 'started_after_resource_was_healthy',
      issue_timing_basis: 'owner_condition',
      timing_summary: 'stale health-regressed timing',
      correlated_changes: [],
      no_recent_changes: { window_seconds: 3600 },
      correlation: {
        window_from: '2026-12-29T09:00:00Z',
        // window_to stamped AFTER live openIssue's last_seen even though composition was earlier.
        window_to: '2026-12-29T10:00:25Z',
      },
    }
    const liveNewRepOpen: Issue = {
      ...workloadCrashIssue,
      representative_pod: 'vllm-new-pod',
      last_seen: '2026-12-29T10:00:10Z',
      restart_count: 3,
      restart_loop: {
        ...workloadCrashIssue.restart_loop!,
        restart_count: 3,
        last_finished_at: '2026-12-29T09:59:55Z',
      },
      // Live detector deliberately withdrew timing once restarts reached establishedRestartLoop.
      issue_timing: undefined,
      issue_timing_basis: undefined,
      timing_summary: undefined,
    }

    let corrAttempt = 0
    vi.stubGlobal('fetch', vi.fn(async (input: string) => {
      const url = new URL(input, 'http://localhost')
      if (url.pathname.endsWith('/capabilities')) {
        return new Response(JSON.stringify({
          version: 'v1.30.0',
          logs: true,
          features: { resourceIssues: true, issueCorrelation: true, podCrashEvidence: true },
        }), { status: 200, headers: { 'Content-Type': 'application/json' } })
      }
      if (url.pathname.includes('/issues/resource/')) {
        corrAttempt++
        if (corrAttempt > 1) {
          return new Response(JSON.stringify({ error: 'temporary' }), { status: 503, headers: { 'Content-Type': 'application/json' } })
        }
        return new Response(JSON.stringify({ issues: [oldRepCorrelation], coverage: 'ok' }), {
          status: 200,
          headers: { 'Content-Type': 'application/json' },
        })
      }
      if (url.pathname === '/api/pods/ml/vllm-new-pod/crash-evidence') {
        return new Response(JSON.stringify({
          podName: 'vllm-new-pod',
          namespace: 'ml',
          podUID: 'uid-new',
          containers: ['vllm'],
          evidence: [{
            container: 'vllm',
            logSource: 'previous',
            restartCount: 3,
            finishedAt: '2026-12-29T09:59:55Z',
            status: 'ok',
            logLine: 'RuntimeError: new pod crash evidence',
            logLineSelection: 'fatal_pattern',
          }],
        }), { status: 200, headers: { 'Content-Type': 'application/json' } })
      }
      return new Response(JSON.stringify({}), { status: 200, headers: { 'Content-Type': 'application/json' } })
    }))

    const client = new QueryClient({ defaultOptions: { queries: { retry: false, refetchOnWindowFocus: false } } })
    clients.push(client)
    const root = createRoot(document.createElement('div'))
    roots.push(root)
    const captured: Captured = {}
    await act(async () => {
      root.render(
        <QueryClientProvider client={client}>
          <CapabilitiesProvider>
            <DockProvider>
              <Probe issue={liveNewRepOpen} onRender={(next) => Object.assign(captured, next)} />
            </DockProvider>
          </CapabilitiesProvider>
        </QueryClientProvider>,
      )
    })
    await act(async () => { await vi.advanceTimersByTimeAsync(50) })
    await act(async () => { captured.open!(liveNewRepOpen) })
    await act(async () => { await vi.advanceTimersByTimeAsync(15_000) })

    // Live openIssue's last_seen (10:00:10) beats oldRepCorrelation's last_seen (10:00:00)
    // despite window_to (10:00:25): vllm-new-pod wins, withdrawn issue_timing is NOT resurrected,
    // and Recent Changes stays visible with refreshFailed.
    expect(captured.expansion?.issue?.representative_pod).toBe('vllm-new-pod')
    expect(captured.expansion?.issue?.issue_timing).toBeUndefined()
    expect(captured.expansion?.issue?.timing_summary).toBeUndefined()
    expect(captured.expansion?.issue?.no_recent_changes).toEqual({ window_seconds: 3600 })
    expect(captured.expansion?.refreshFailed).toBeDefined()
    expect(captured.expansion?.crashEvidence).toMatchObject({
      status: 'ok',
      podName: 'vllm-new-pod',
      entry: { logLine: 'RuntimeError: new pod crash evidence' },
    })
  })
})
