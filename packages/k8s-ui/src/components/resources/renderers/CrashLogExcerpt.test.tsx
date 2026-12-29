// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { PodRenderer } from './PodRenderer'
import { podCrashEvidenceFingerprint } from './CrashLogExcerpt'
import { IssuesView } from '../../issues/IssuesView'
import { LogsViewer } from '../../logs/LogsViewer'
import { ToastProvider } from '../../ui/Toast'
import type { Issue, IssueExpansion } from '../../issues'
import type { PodCrashEvidenceResponse } from '../../../types'

const roots: ReturnType<typeof createRoot>[] = []

beforeEach(() => {
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
})

afterEach(() => {
  roots.splice(0).forEach((root) => act(() => root.unmount()))
  vi.unstubAllGlobals()
})

function mount(node: React.ReactNode) {
  const host = document.createElement('div')
  document.body.appendChild(host)
  const root = createRoot(host)
  roots.push(root)
  act(() => {
    root.render(node)
  })
  return { host, root }
}

describe('podCrashEvidenceFingerprint', () => {
  it('returns empty string for healthy, deleting, Succeeded, and OOMKilled-only pods', () => {
    const healthy = {
      metadata: { uid: 'u1' },
      status: {
        phase: 'Running',
        containerStatuses: [{ name: 'app', ready: true, restartCount: 0, state: { running: {} } }],
      },
    }
    expect(podCrashEvidenceFingerprint(healthy)).toBe('')

    const deleting = {
      metadata: { uid: 'u2', deletionTimestamp: '2026-12-29T10:00:00Z' },
      status: {
        phase: 'Running',
        containerStatuses: [{ name: 'app', restartCount: 3, state: { waiting: { reason: 'CrashLoopBackOff' } } }],
      },
    }
    expect(podCrashEvidenceFingerprint(deleting)).toBe('')

    const succeeded = {
      metadata: { uid: 'u3' },
      status: {
        phase: 'Succeeded',
        containerStatuses: [{ name: 'app', restartCount: 1, state: { terminated: { exitCode: 0 } } }],
      },
    }
    expect(podCrashEvidenceFingerprint(succeeded)).toBe('')

    const oom = {
      metadata: { uid: 'u4' },
      status: {
        phase: 'Running',
        containerStatuses: [{
          name: 'app',
          restartCount: 3,
          state: { waiting: { reason: 'CrashLoopBackOff' } },
          lastState: { terminated: { exitCode: 137, reason: 'OOMKilled' } },
        }],
      },
    }
    expect(podCrashEvidenceFingerprint(oom)).toBe('')
  })

  it('produces distinct fingerprints across restarts and covers failed Jobs + post-OOM crashes', () => {
    const jobFail = {
      metadata: { uid: 'u5' },
      status: {
        phase: 'Failed',
        containerStatuses: [{
          name: 'worker',
          restartCount: 0,
          state: { terminated: { exitCode: 2, reason: 'Error', containerID: 'c1', finishedAt: '2026-12-29T10:00:00Z' } },
          lastState: { terminated: { exitCode: 137, reason: 'OOMKilled' } },
        }],
      },
    }
    expect(podCrashEvidenceFingerprint(jobFail)).not.toBe('')

    const crashA = {
      metadata: { uid: 'u6' },
      status: {
        phase: 'Running',
        containerStatuses: [{
          name: 'vllm',
          restartCount: 4,
          state: { waiting: { reason: 'CrashLoopBackOff' } },
          lastState: { terminated: { exitCode: 1, reason: 'Error', containerID: 'c4', finishedAt: '2026-12-29T10:00:00Z' } },
        }],
      },
    }
    const crashB = {
      ...crashA,
      status: {
        ...crashA.status,
        containerStatuses: [{
          ...crashA.status.containerStatuses[0],
          restartCount: 5,
          lastState: { terminated: { exitCode: 1, reason: 'Error', containerID: 'c5', finishedAt: '2026-12-29T10:01:00Z' } },
        }],
      },
    }
    expect(podCrashEvidenceFingerprint(crashA)).not.toBe(podCrashEvidenceFingerprint(crashB))
  })
})

describe('PodRenderer crash-log evidence', () => {
  const crashingPod = {
    apiVersion: 'v1',
    kind: 'Pod',
    metadata: { name: 'vllm-0', namespace: 'ml', uid: 'uid-1' },
    spec: {
      initContainers: [{ name: 'init-cfg', image: 'busybox:1.36' }],
      containers: [{ name: 'vllm', image: 'vllm/vllm-openai:latest' }],
    },
    status: {
      phase: 'Running',
      initContainerStatuses: [{
        name: 'init-cfg',
        restartCount: 1,
        state: { waiting: { reason: 'CrashLoopBackOff' } },
        lastState: { terminated: { exitCode: 1, reason: 'Error' } },
      }],
      containerStatuses: [{
        name: 'vllm',
        ready: false,
        restartCount: 5,
        state: { waiting: { reason: 'CrashLoopBackOff', message: 'back-off 40s restarting failed container=vllm' } },
        lastState: { terminated: { exitCode: 1, reason: 'Error', finishedAt: '2026-12-29T10:00:00Z' } },
      }],
    },
  }

  it('renders inline excerpts for main and init containers and opens previous logs on click', () => {
    const onOpenLogsPanel = vi.fn()
    const evidence: PodCrashEvidenceResponse = {
      podName: 'vllm-0',
      namespace: 'ml',
      containers: ['init-cfg', 'vllm'],
      initContainers: ['init-cfg'],
      evidence: [
        {
          container: 'init-cfg',
          logSource: 'previous',
          exitCode: 1,
          reason: 'Error',
          status: 'ok',
          logLine: 'WARN config file missing, retrying',
          logLineSelection: 'last_matched_line',
        },
        {
          container: 'vllm',
          logSource: 'previous',
          exitCode: 1,
          reason: 'Error',
          status: 'ok',
          logLine: 'RuntimeError: NCCL error: unhandled system error',
          logLineSelection: 'fatal_pattern',
        },
      ],
    }

    const { host } = mount(
      <PodRenderer
        data={crashingPod}
        onCopy={() => {}}
        copied={null}
        canViewLogs={true}
        onOpenLogsPanel={onOpenLogsPanel}
        crashEvidence={evidence}
      />,
    )

    expect(host.textContent).toContain('Matched log line')
    expect(host.textContent).toContain('WARN config file missing, retrying')
    expect(host.textContent).toContain('Crash log')
    expect(host.textContent).toContain('RuntimeError: NCCL error: unhandled system error')

    const buttons = host.querySelectorAll<HTMLButtonElement>('[data-crash-open-logs="previous"]')
    expect(buttons).toHaveLength(2)
    act(() => {
      buttons[1].click()
    })
    expect(onOpenLogsPanel).toHaveBeenCalledWith(expect.objectContaining({
      namespace: 'ml',
      podName: 'vllm-0',
      containerName: 'vllm',
      previous: true,
    }))
  })

  it('forwards previous option to fullscreen onOpenLogs override and supports Retry on error', () => {
    const onOpenLogs = vi.fn()
    const onRetry = vi.fn()
    const evidence: PodCrashEvidenceResponse = {
      podName: 'vllm-0',
      namespace: 'ml',
      containers: ['init-cfg', 'vllm'],
      initContainers: ['init-cfg'],
      evidence: [
        { container: 'init-cfg', logSource: 'previous', status: 'error' },
        {
          container: 'vllm',
          logSource: 'current',
          exitCode: 2,
          reason: 'Error',
          status: 'ok',
          logLine: 'last stdout line',
          logLineSelection: 'log_tail',
        },
      ],
    }

    const { host } = mount(
      <PodRenderer
        data={crashingPod}
        onCopy={() => {}}
        copied={null}
        canViewLogs={true}
        onOpenLogs={onOpenLogs}
        crashEvidence={evidence}
        onRetryCrashEvidence={onRetry}
      />,
    )

    expect(host.textContent).toContain('Log tail')
    expect(host.textContent).toContain("Couldn't read crash log.")

    const openBtn = host.querySelector<HTMLButtonElement>('[data-crash-open-logs="current"]')!
    act(() => { openBtn.click() })
    expect(onOpenLogs).toHaveBeenCalledWith('vllm-0', 'vllm', { previous: false })

    const retryBtn = Array.from(host.querySelectorAll('button')).find((b) => b.textContent?.includes('Retry'))!
    act(() => { retryBtn.click() })
    expect(onRetry).toHaveBeenCalledTimes(1)
  })
})

describe('IssuesView expanded crash-log evidence', () => {
  const baseIssue: Issue = {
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
    message: 'Container vllm is in CrashLoopBackOff',
    representative_pod: 'vllm-abc-123',
    restart_count: 8,
    last_terminated_reason: 'Error',
  }

  it('shows attributed Crash log section and uses neutral Log excerpt heading on liveness probe failure', () => {
    const onOpenLogs = vi.fn()
    const expansion: IssueExpansion = {
      recentChanges: { status: 'loaded' },
      crashEvidence: {
        status: 'ok',
        podName: 'vllm-abc-123',
        namespace: 'ml',
        containers: ['vllm'],
        entry: {
          container: 'vllm',
          logSource: 'previous',
          exitCode: 1,
          reason: 'Error',
          status: 'ok',
          logLine: 'RuntimeError: NCCL error',
          logLineSelection: 'fatal_pattern',
        },
        onOpenLogs,
      },
    }

    const { host, root } = mount(
      <IssuesView
        issues={[baseIssue]}
        anyData={true}
        linkedIssueId="crash-vllm"
        expandedIssue={() => expansion}
      />,
    )

    expect(host.textContent).toContain('Crash log')
    expect(host.textContent).toContain('from vllm-abc-123')
    expect(host.textContent).toContain('RuntimeError: NCCL error')

    const btn = host.querySelector<HTMLButtonElement>('[data-crash-open-logs="previous"]')!
    act(() => { btn.click() })
    expect(onOpenLogs).toHaveBeenCalledWith({
      namespace: 'ml',
      podName: 'vllm-abc-123',
      containerName: 'vllm',
      containers: ['vllm'],
      initContainers: undefined,
      previous: true,
    })

    // Re-render with liveness probe failure: heading must become neutral "Log excerpt".
    const probeIssue: Issue = {
      ...baseIssue,
      restart_loop: {
        container: 'vllm',
        restart_count: 8,
        last_exit_code: 143,
        liveness_probe_failure: { last_seen: '2026-12-29T10:00:00Z' },
      },
    }
    act(() => {
      root.render(
        <IssuesView
          issues={[probeIssue]}
          anyData={true}
          linkedIssueId="crash-vllm"
          expandedIssue={() => expansion}
        />,
      )
    })
    expect(host.textContent).toContain('Log excerpt')
    expect(host.textContent).not.toContain('Crash log')
  })
})

describe('LogsViewer initialPrevious and runRequest transitions', () => {
  function fakeStream() {
    return {
      addEventListener: vi.fn(),
      removeEventListener: vi.fn(),
      close: vi.fn(),
      readyState: 1,
      onerror: null,
      onmessage: null,
      onopen: null,
    } as unknown as EventSource
  }

  it('starts directly on previous snapshot without live stream when initialPrevious is true', async () => {
    const fetchLogs = vi.fn(async () => ({ app: '2026-12-29T10:00:00Z RuntimeError: boom\n' }))
    const createStream = vi.fn(() => fakeStream())

    mount(
      <ToastProvider>
        <LogsViewer
          namespace="ml"
          podName="vllm-0"
          containers={['app', 'sidecar']}
          initialContainer="app"
          initialPrevious={true}
          autoStream={true}
          fetchLogs={fetchLogs}
          createStream={createStream}
        />
      </ToastProvider>,
    )

    await act(async () => { await Promise.resolve() })
    expect(createStream).not.toHaveBeenCalled()
    expect(fetchLogs).toHaveBeenCalledWith(expect.objectContaining({ container: 'app', previous: true }))
  })

  it('handles container switch + previous, repeated identical click, and return to current stream', async () => {
    const fetchLogs = vi.fn(async ({ container, previous }: { container: string; previous?: boolean }) => ({
      [container]: `2026-12-29T10:00:00Z ${container} prev=${String(previous)}\n`,
    }))
    const streamInstances: ReturnType<typeof fakeStream>[] = []
    const createStream = vi.fn(() => {
      const s = fakeStream()
      streamInstances.push(s)
      return s
    })

    const { root } = mount(
      <ToastProvider>
        <LogsViewer
          namespace="ml"
          podName="vllm-0"
          containers={['app', 'sidecar']}
          initialContainer="sidecar"
          autoStream={true}
          fetchLogs={fetchLogs}
          createStream={createStream}
        />
      </ToastProvider>,
    )

    await act(async () => { await Promise.resolve() })
    expect(createStream).toHaveBeenCalledTimes(1)
    expect(createStream).toHaveBeenLastCalledWith(expect.objectContaining({ container: 'sidecar' }))

    // 1. Switch from live `sidecar` to previous `app`.
    await act(async () => {
      root.render(
        <ToastProvider>
          <LogsViewer
            namespace="ml"
            podName="vllm-0"
            containers={['app', 'sidecar']}
            initialContainer="sidecar"
            runRequest={{ container: 'app', previous: true, nonce: 1 }}
            autoStream={true}
            fetchLogs={fetchLogs}
            createStream={createStream}
          />
        </ToastProvider>,
      )
      await Promise.resolve()
    })
    expect(streamInstances[0].close).toHaveBeenCalled()
    expect(fetchLogs).toHaveBeenCalledTimes(1)
    expect(fetchLogs).toHaveBeenLastCalledWith(expect.objectContaining({ container: 'app', previous: true }))

    // 2. Repeated identical click (new nonce, same container & previous=true) must refetch.
    await act(async () => {
      root.render(
        <ToastProvider>
          <LogsViewer
            namespace="ml"
            podName="vllm-0"
            containers={['app', 'sidecar']}
            initialContainer="sidecar"
            runRequest={{ container: 'app', previous: true, nonce: 2 }}
            autoStream={true}
            fetchLogs={fetchLogs}
            createStream={createStream}
          />
        </ToastProvider>,
      )
      await Promise.resolve()
    })
    expect(fetchLogs).toHaveBeenCalledTimes(2)
    expect(fetchLogs).toHaveBeenLastCalledWith(expect.objectContaining({ container: 'app', previous: true }))

    // 3. Explicit transition from Previous back to Current on same container must open live stream.
    await act(async () => {
      root.render(
        <ToastProvider>
          <LogsViewer
            namespace="ml"
            podName="vllm-0"
            containers={['app', 'sidecar']}
            initialContainer="sidecar"
            runRequest={{ container: 'app', previous: false, nonce: 3 }}
            autoStream={true}
            fetchLogs={fetchLogs}
            createStream={createStream}
          />
        </ToastProvider>,
      )
      await Promise.resolve()
    })
    expect(createStream).toHaveBeenCalledTimes(2)
    expect(createStream).toHaveBeenLastCalledWith(expect.objectContaining({ container: 'app' }))
  })
})
