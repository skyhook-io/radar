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

const defaultEvidenceBody = {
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
}

async function flush(ms = 50) {
  await act(async () => {
    await vi.advanceTimersByTimeAsync(ms)
  })
}

describe('resolveIssueCrashTarget', () => {
  it('picks representative_pod over alphabetical members[0]', () => {
    expect(resolveIssueCrashTarget(workloadCrashIssue)).toMatchObject({
      namespace: 'ml',
      podName: 'vllm-zz-rep',
      preferredContainer: 'vllm',
    })
  })

  it('refuses ambiguous multi-pod workload without representative_pod', () => {
    expect(resolveIssueCrashTarget({
      ...workloadCrashIssue,
      representative_pod: undefined,
      members_truncated: false,
    })).toBeNull()
  })

  it('accepts direct Pod issues and single non-truncated Pod member fallback', () => {
    expect(resolveIssueCrashTarget({
      ...workloadCrashIssue,
      kind: 'Pod',
      group: '',
      name: 'solo-pod',
      representative_pod: undefined,
      members: undefined,
    })?.podName).toBe('solo-pod')

    expect(resolveIssueCrashTarget({
      ...workloadCrashIssue,
      representative_pod: undefined,
      members_truncated: false,
      members: [{ kind: 'Pod', namespace: 'ml', name: 'only-pod' }],
    })?.podName).toBe('only-pod')
  })

  it('skips OOMKilled and non-crashloop categories', () => {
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
    evidenceBody = defaultEvidenceBody,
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

    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    clients.push(client)
    const host = document.createElement('div')
    const root = createRoot(host)
    roots.push(root)
    const captured: Captured = {}

    act(() => {
      root.render(
        <QueryClientProvider client={client}>
          <CapabilitiesProvider>
            <DockProvider>
              <Probe
                issue={issue}
                disableCrashEvidence={disableCrashEvidence}
                onRender={(c) => Object.assign(captured, c)}
              />
            </DockProvider>
          </CapabilitiesProvider>
        </QueryClientProvider>,
      )
    })
    await flush()
    return { captured, requests }
  }

  it('fetches representative pod crash evidence lazily on expand and opens previous logs tab', async () => {
    const { captured, requests } = await setup()
    expect(requests.some((u) => u.pathname.endsWith('/crash-evidence'))).toBe(false)

    act(() => { captured.open?.(workloadCrashIssue) })
    await flush()

    expect(requests.map((u) => u.pathname)).toContain('/api/pods/ml/vllm-zz-rep/crash-evidence')
    expect(captured.expansion?.crashEvidence?.status).toBe('ok')
    if (captured.expansion?.crashEvidence?.status !== 'ok') return

    const ce = captured.expansion.crashEvidence
    expect(ce.entry.logLine).toBe('RuntimeError: NCCL error')
    act(() => {
      ce.onOpenLogs?.({
        namespace: 'ml',
        podName: 'vllm-zz-rep',
        containerName: 'vllm',
        containers: ['init-cfg', 'vllm'],
        initContainers: ['init-cfg'],
        previous: true,
      })
    })
    await flush()

    expect(captured.dockTabs).toHaveLength(1)
    expect(captured.dockTabs?.[0]).toMatchObject({
      type: 'logs',
      namespace: 'ml',
      podName: 'vllm-zz-rep',
      containerName: 'vllm',
      initialPrevious: true,
    })
  })

  it('skips fetching when disableCrashEvidence is true, logs are denied, or feature flag is absent', async () => {
    for (const opts of [
      { disableCrashEvidence: true },
      { canViewLogs: false },
      { flag: false },
    ]) {
      const { captured, requests } = await setup(opts)
      act(() => { captured.open?.(workloadCrashIssue) })
      await flush()
      expect(requests.some((u) => u.pathname.endsWith('/crash-evidence'))).toBe(false)
      expect(captured.expansion?.crashEvidence).toBeUndefined()
    }
  })

  it('suppresses restart-count/timestamp mismatches and low-confidence log_tail entries', async () => {
    const mismatch = await setup({
      evidenceBody: {
        ...defaultEvidenceBody,
        evidence: [{ ...defaultEvidenceBody.evidence[0], finishedAt: '2026-12-29T10:05:00Z' }],
      },
    })
    act(() => { mismatch.captured.open?.(workloadCrashIssue) })
    await flush()
    expect(mismatch.captured.expansion?.crashEvidence).toBeUndefined()

    const tailOnly = await setup({
      evidenceBody: {
        ...defaultEvidenceBody,
        evidence: [{ ...defaultEvidenceBody.evidence[0], logLineSelection: 'log_tail' }],
      },
    })
    act(() => { tailOnly.captured.open?.(workloadCrashIssue) })
    await flush()
    expect(tailOnly.captured.expansion?.crashEvidence).toBeUndefined()
  })

  it('clears cached crash evidence across sibling surfaces on 403 without refetch loops and recovers on 200', async () => {
    let status = 200
    let crashRequests = 0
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
        crashRequests++
        if (status === 403) return new Response(JSON.stringify({ error: 'forbidden' }), { status: 403 })
        if (status === 503) return new Response(JSON.stringify({ error: 'unavailable' }), { status: 503 })
        return new Response(JSON.stringify(defaultEvidenceBody), { status: 200, headers: { 'Content-Type': 'application/json' } })
      }
      return new Response(JSON.stringify({}), { status: 200, headers: { 'Content-Type': 'application/json' } })
    }))

    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    clients.push(client)
    const host = document.createElement('div')
    const root = createRoot(host)
    roots.push(root)

    let drawerData: string | undefined
    let issueData: string | undefined
    let refetchIssue: (() => Promise<unknown>) | undefined

    function DualMount() {
      const drawer = usePodCrashEvidence('ml', 'vllm-zz-rep', 'fp-drawer', true)
      const issue = usePodCrashEvidence('ml', 'vllm-zz-rep', 'fp-issue', true)
      drawerData = drawer.data?.evidence[0]?.logLine
      issueData = issue.data?.evidence[0]?.logLine
      refetchIssue = issue.refetch
      return null
    }

    act(() => {
      root.render(
        <QueryClientProvider client={client}>
          <CapabilitiesProvider>
            <DualMount />
          </CapabilitiesProvider>
        </QueryClientProvider>,
      )
    })
    await flush()
    expect(drawerData).toBe('RuntimeError: NCCL error')
    expect(issueData).toBe('RuntimeError: NCCL error')

    // Revoking logs on one surface clears cached data on BOTH surfaces immediately without refetching the sibling.
    const before403 = crashRequests
    status = 403
    await act(async () => { await refetchIssue?.() })
    await flush()
    expect(crashRequests).toBe(before403 + 1)
    expect(issueData).toBeUndefined()
    expect(drawerData).toBeUndefined()

    // A subsequent 503 cannot resurface the cleared pre-denial data (advance
    // fake timers past shouldRetryRadarQuery backoff so the refetch settles).
    status = 503
    const pending503 = refetchIssue?.()
    await flush(15_000)
    await pending503
    expect(issueData).toBeUndefined()
    expect(drawerData).toBeUndefined()

    // Restoring 200 cleanly surfaces fresh evidence again.
    status = 200
    await act(async () => { await refetchIssue?.() })
    await flush()
    expect(issueData).toBe('RuntimeError: NCCL error')
  })
})
