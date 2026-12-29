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

  it('reactively hides a second mounted surface with a different fingerprint when 403 arrives', async () => {
    let deny = false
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
            logLine: 'RuntimeError: shared pod secret-checked log',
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

    // Trigger 403 on surface A only — surface B (different fingerprint) must reactively clear.
    deny = true
    await act(async () => { void refetchA() })
    await act(async () => { await vi.advanceTimersByTimeAsync(100) })
    expect(surfaceAData).toBeUndefined()
    expect(surfaceBData).toBeUndefined()
  })
})
