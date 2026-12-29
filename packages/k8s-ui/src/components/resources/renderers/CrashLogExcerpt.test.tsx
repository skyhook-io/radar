// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { PodRenderer } from './PodRenderer'
import { crashEvidenceMatchesContainerStatus, podCrashEvidenceFingerprint } from './CrashLogExcerpt'
import { IssueRow, IssuesView } from '../../issues/IssuesView'
import { LogsViewer } from '../../logs/LogsViewer'
import { DockProvider, useDock, useOpenLogs } from '../../dock/DockContext'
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
  const nowMs = Date.parse('2026-12-29T10:10:00Z')

  it('returns empty string for healthy, old-restart, deleting, Succeeded, and OOMKilled-only pods', () => {
    const healthy = {
      metadata: { uid: 'u1' },
      status: {
        phase: 'Running',
        containerStatuses: [{ name: 'app', ready: true, restartCount: 0, state: { running: {} } }],
      },
    }
    expect(podCrashEvidenceFingerprint(healthy, nowMs)).toBe('')

    const oldRestart = {
      metadata: { uid: 'u1b' },
      status: {
        phase: 'Running',
        containerStatuses: [{
          name: 'app',
          ready: true,
          restartCount: 1,
          state: { running: { startedAt: '2026-12-25T10:00:00Z' } },
          lastState: { terminated: { exitCode: 1, reason: 'Error', finishedAt: '2026-12-25T09:59:00Z' } },
        }],
      },
    }
    expect(podCrashEvidenceFingerprint(oldRestart, nowMs)).toBe('')

    const deleting = {
      metadata: { uid: 'u2', deletionTimestamp: '2026-12-29T10:00:00Z' },
      status: {
        phase: 'Running',
        containerStatuses: [{ name: 'app', restartCount: 3, state: { waiting: { reason: 'CrashLoopBackOff' } } }],
      },
    }
    expect(podCrashEvidenceFingerprint(deleting, nowMs)).toBe('')

    const succeeded = {
      metadata: { uid: 'u3' },
      status: {
        phase: 'Succeeded',
        containerStatuses: [{ name: 'app', restartCount: 1, state: { terminated: { exitCode: 0 } } }],
      },
    }
    expect(podCrashEvidenceFingerprint(succeeded, nowMs)).toBe('')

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
    expect(podCrashEvidenceFingerprint(oom, nowMs)).toBe('')

    // Healthy pod whose init container retried once at boot then succeeded
    // must NOT fire /crash-evidence for the lifetime of the pod.
    const retriedSucceededInit = {
      metadata: { uid: 'u5' },
      spec: {
        initContainers: [{ name: 'init-db' }],
        containers: [{ name: 'app' }],
      },
      status: {
        phase: 'Running',
        initContainerStatuses: [{
          name: 'init-db',
          restartCount: 1,
          state: { terminated: { exitCode: 0, reason: 'Completed', finishedAt: '2026-12-29T10:09:00Z' } },
        }],
        containerStatuses: [{
          name: 'app',
          ready: true,
          restartCount: 0,
          state: { running: { startedAt: '2026-12-29T10:09:05Z' } },
        }],
      },
    }
    expect(podCrashEvidenceFingerprint(retriedSucceededInit, nowMs)).toBe('')
  })

  it('rejects current-run evidence when container is no longer terminated or timestamps differ by 1s', () => {
    const waitingStatus = {
      name: 'app',
      restartCount: 2,
      state: { waiting: { reason: 'CrashLoopBackOff' } },
      lastState: { terminated: { exitCode: 1, finishedAt: '2026-12-29T10:00:00Z' } },
    }
    expect(
      crashEvidenceMatchesContainerStatus(
        {
          container: 'app',
          logSource: 'current',
          restartCount: 2,
          finishedAt: '2026-12-29T10:00:00Z',
          status: 'ok',
          logLine: 'FATAL: boom',
          logLineSelection: 'fatal_pattern',
        },
        waitingStatus,
      ),
    ).toBe(false)

    // 1 second difference must be rejected (exact RFC3339 second match).
    expect(
      crashEvidenceMatchesContainerStatus(
        {
          container: 'app',
          logSource: 'previous',
          restartCount: 2,
          finishedAt: '2026-12-29T10:00:01Z',
          status: 'ok',
          logLine: 'FATAL: boom',
          logLineSelection: 'fatal_pattern',
        },
        waitingStatus,
      ),
    ).toBe(false)
  })

  it('stays stable across Waiting(N) -> Running(N+1) with identical lastState and changes on a new crash', () => {
    const waiting = {
      metadata: { uid: 'u6' },
      status: {
        phase: 'Running',
        containerStatuses: [{
          name: 'vllm',
          restartCount: 4,
          state: { waiting: { reason: 'CrashLoopBackOff' } },
          lastState: { terminated: { exitCode: 1, reason: 'Error', containerID: 'c4', finishedAt: '2026-12-29T10:08:00Z' } },
        }],
      },
    }
    // Kubelet increments restartCount (4 -> 5) as the next attempt starts Running,
    // while lastState.terminated still points to run c4.
    const runningNextAttempt = {
      ...waiting,
      status: {
        ...waiting.status,
        containerStatuses: [{
          ...waiting.status.containerStatuses[0],
          restartCount: 5,
          state: { running: { startedAt: '2026-12-29T10:09:30Z' } },
        }],
      },
    }
    expect(podCrashEvidenceFingerprint(waiting, nowMs)).toBe(podCrashEvidenceFingerprint(runningNextAttempt, nowMs))
    expect(
      crashEvidenceMatchesContainerStatus(
        {
          container: 'vllm',
          logSource: 'previous',
          restartCount: 4,
          finishedAt: '2026-12-29T10:08:00Z',
          status: 'ok',
          logLine: 'RuntimeError: from c4',
          logLineSelection: 'fatal_pattern',
        },
        runningNextAttempt.status.containerStatuses[0],
      ),
    ).toBe(true)

    const nextCrash = {
      ...waiting,
      status: {
        ...waiting.status,
        containerStatuses: [{
          ...waiting.status.containerStatuses[0],
          restartCount: 5,
          lastState: { terminated: { exitCode: 1, reason: 'Error', containerID: 'c5', finishedAt: '2026-12-29T10:09:50Z' } },
        }],
      },
    }
    expect(podCrashEvidenceFingerprint(waiting, nowMs)).not.toBe(podCrashEvidenceFingerprint(nextCrash, nowMs))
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
        lastState: { terminated: { exitCode: 1, reason: 'Error', finishedAt: '2026-12-29T10:00:00Z' } },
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
      podUID: 'uid-1',
      containers: ['init-cfg', 'vllm'],
      initContainers: ['init-cfg'],
      evidence: [
        {
          container: 'init-cfg',
          logSource: 'previous',
          restartCount: 1,
          finishedAt: '2026-12-29T10:00:00Z',
          exitCode: 1,
          reason: 'Error',
          status: 'ok',
          logLine: 'WARN config file missing, retrying',
          logLineSelection: 'last_matched_line',
        },
        {
          container: 'vllm',
          logSource: 'previous',
          restartCount: 5,
          finishedAt: '2026-12-29T10:00:00Z',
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

    expect(host.textContent).toContain('Log excerpt')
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

  it('rejects mismatched podUID/restartCount and handles too_large, truncated, and Retry', () => {
    const onOpenLogs = vi.fn()
    const onRetry = vi.fn()
    const wrongUID: PodCrashEvidenceResponse = {
      podName: 'vllm-0',
      namespace: 'ml',
      podUID: 'uid-different',
      containers: ['init-cfg', 'vllm'],
      initContainers: ['init-cfg'],
      evidence: [{
        container: 'vllm',
        logSource: 'previous',
        restartCount: 5,
        status: 'ok',
        logLine: 'RuntimeError: stale pod',
        logLineSelection: 'fatal_pattern',
      }],
    }
    const { host, root } = mount(
      <PodRenderer
        data={crashingPod}
        onCopy={() => {}}
        copied={null}
        canViewLogs={true}
        onOpenLogs={onOpenLogs}
        crashEvidence={wrongUID}
      />,
    )
    expect(host.textContent).not.toContain('RuntimeError: stale pod')

    const tooLargeAndTruncated: PodCrashEvidenceResponse = {
      podName: 'vllm-0',
      namespace: 'ml',
      podUID: 'uid-1',
      containers: ['init-cfg', 'vllm'],
      initContainers: ['init-cfg'],
      truncated: true,
      evidence: [{
        container: 'vllm',
        logSource: 'previous',
        restartCount: 5,
        status: 'too_large',
      }],
    }
    act(() => {
      root.render(
        <PodRenderer
          data={crashingPod}
          onCopy={() => {}}
          copied={null}
          canViewLogs={true}
          onOpenLogs={onOpenLogs}
          crashEvidence={tooLargeAndTruncated}
          onRetryCrashEvidence={onRetry}
        />,
      )
    })
    expect(host.textContent).toContain('Previous log too large to preview.')
    expect(host.textContent).toContain('Previews are limited to 4 failing containers.')

    const prevBtns = host.querySelectorAll<HTMLButtonElement>('[data-crash-open-logs="previous"]')
    expect(prevBtns).toHaveLength(2)
    expect(prevBtns[0].textContent).toContain('View previous logs')
    expect(prevBtns[1].textContent).toContain('View previous logs')
    act(() => { prevBtns[1].click() })
    expect(onOpenLogs).toHaveBeenCalledWith('vllm-0', 'vllm', { previous: true })

    // A run-mismatched entry that WAS analyzed must NOT fall through to the 4-container truncation notice.
    const skewedButAnalyzed: PodCrashEvidenceResponse = {
      podName: 'vllm-0',
      namespace: 'ml',
      podUID: 'uid-1',
      containers: ['init-cfg', 'vllm'],
      initContainers: ['init-cfg'],
      truncated: true,
      evidence: [
        {
          container: 'init-cfg',
          logSource: 'previous',
          restartCount: 1,
          finishedAt: '2026-12-29T10:00:00Z',
          status: 'ok',
          logLine: 'FATAL: init',
          logLineSelection: 'fatal_pattern',
        },
        {
          container: 'vllm',
          logSource: 'previous',
          restartCount: 5,
          finishedAt: '2026-12-29T09:55:00Z', // stale finish time
          status: 'ok',
          logLine: 'RuntimeError: old crash',
          logLineSelection: 'fatal_pattern',
        },
      ],
    }
    act(() => {
      root.render(
        <PodRenderer
          data={crashingPod}
          onCopy={() => {}}
          copied={null}
          canViewLogs={true}
          onOpenLogs={onOpenLogs}
          crashEvidence={skewedButAnalyzed}
        />,
      )
    })
    expect(host.textContent).not.toContain('Previews are limited to 4 failing containers.')
    expect(host.textContent).not.toContain('RuntimeError: old crash')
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

  it('shows attributed Crash log section and switches to neutral Log excerpt on liveness probe failure', () => {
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
          restartCount: 8,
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
    expect(host.textContent).toContain('vllm-abc-123')
    expect(host.textContent).toContain('container vllm')
    expect(host.textContent).toContain('exit 1')
    expect(host.textContent).toContain('RuntimeError: NCCL error')

    // When Radar's own CrashLoopBackOff diagnosis already names the same
    // container and exit code, omit the redundant container + exit code from
    // the eyebrow, while keeping them if diagnosisSource overrides WHAT'S WRONG.
    const matchingLoopIssue: Issue = {
      ...baseIssue,
      cause: 'container "vllm" keeps restarting after exit code 1.',
      restart_loop: {
        container: 'vllm',
        restart_count: 8,
        last_exit_code: 1,
      },
    }
    act(() => {
      root.render(
        <IssuesView
          issues={[matchingLoopIssue]}
          anyData={true}
          linkedIssueId="crash-vllm"
          expandedIssue={() => expansion}
        />,
      )
    })
    const matchingHeading = host.querySelector('[data-crash-evidence="fatal_pattern"]')?.parentElement?.querySelector('h4')?.textContent ?? ''
    expect(matchingHeading).toContain('vllm-abc-123')
    expect(matchingHeading).not.toContain('container vllm')
    expect(matchingHeading).not.toContain('exit 1')

    const overridden = mount(
      <IssueRow
        issue={matchingLoopIssue}
        open={true}
        onToggle={() => {}}
        expandedIssue={expansion}
        diagnosisSource={{ cause: 'Custom host diagnosis' }}
      />,
    )
    const overriddenHeading = overridden.host.querySelector('[data-crash-evidence="fatal_pattern"]')?.parentElement?.querySelector('h4')?.textContent ?? ''
    expect(overriddenHeading).toContain('container vllm')
    expect(overriddenHeading).toContain('exit 1')

    // StartError diagnoses do not state an exit code in WHAT'S WRONG, so keep
    // exit N visible in both the meta line and the crash-log eyebrow.
    const startErrorIssue: Issue = {
      ...baseIssue,
      cause: 'container "vllm" keeps failing to start (StartError): the runtime could not start its process.',
      last_terminated_reason: 'StartError',
      restart_loop: {
        container: 'vllm',
        restart_count: 5,
        last_exit_code: 128,
        last_reason: 'StartError',
      },
    }
    const startErrorExpansion: IssueExpansion = {
      ...expansion,
      crashEvidence:
        expansion.crashEvidence?.status === 'ok'
          ? {
              ...expansion.crashEvidence,
              entry: { ...expansion.crashEvidence.entry, exitCode: 128 },
            }
          : expansion.crashEvidence,
    }
    const startErrorRow = mount(
      <IssueRow
        issue={startErrorIssue}
        open={true}
        onToggle={() => {}}
        expandedIssue={startErrorExpansion}
      />,
    )
    expect(startErrorRow.host.textContent).toContain('last exit: StartError (exit 128)')
    const startErrorHeading = startErrorRow.host.querySelector('[data-crash-evidence]')?.parentElement?.querySelector('h4')?.textContent ?? ''
    expect(startErrorHeading).toContain('exit 128')

    // On structural probe issues where pod-wide last_terminated_reason differs
    // from restart_loop.last_reason, pair reason and exit code strictly from
    // restart_loop (never fabricating "OOMKilled (exit 1)").
    const mixedContainerProbeIssue: Issue = {
      ...baseIssue,
      reason: 'LivenessProbeInvalid',
      cause: 'liveness probe targets missing port "admin".',
      restart_count: 99,
      last_terminated_reason: 'OOMKilled',
      restart_loop: {
        container: 'vllm',
        restart_count: 8,
        last_exit_code: 1,
        last_reason: 'Error',
      },
    }
    const mixedRow = mount(
      <IssueRow
        issue={mixedContainerProbeIssue}
        open={true}
        onToggle={() => {}}
        expandedIssue={expansion}
      />,
    )
    expect(mixedRow.host.textContent).toContain('container vllm · 8 restarts · last exit: Error (exit 1)')
    expect(mixedRow.host.textContent).not.toContain('99 restarts')
    expect(mixedRow.host.textContent).not.toContain('OOMKilled (exit 1)')

    act(() => {
      root.render(
        <IssuesView
          issues={[baseIssue]}
          anyData={true}
          linkedIssueId="crash-vllm"
          expandedIssue={() => expansion}
        />,
      )
    })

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

describe('DockContext ordinary Logs button vs targeted previous navigation', () => {
  it('emits implicit onlyIfPrevious request on ordinary Logs clicks and explicit request on previous clicks', () => {
    let openLogs!: ReturnType<typeof useOpenLogs>
    let tabs: ReturnType<typeof useDock>['tabs'] = []
    function Probe() {
      openLogs = useOpenLogs()
      tabs = useDock().tabs
      return null
    }
    mount(<DockProvider><Probe /></DockProvider>)

    // Ordinary open (no `previous` flag).
    act(() => {
      openLogs({ namespace: 'ml', podName: 'vllm-0', containers: ['vllm'], containerName: 'vllm' })
    })
    expect(tabs).toHaveLength(1)
    expect(tabs[0].logRequest).toBeUndefined()

    // Re-clicking ordinary Logs emits an implicit onlyIfPrevious request so
    // LogsViewer decides using its live showPrevious state (no-op when live,
    // exits Previous even if the user manually ticked the Previous checkbox).
    act(() => {
      openLogs({ namespace: 'ml', podName: 'vllm-0', containers: ['vllm'], containerName: 'vllm' })
    })
    expect(tabs).toHaveLength(1)
    expect(tabs[0].logRequest).toMatchObject({ container: 'vllm', previous: false, onlyIfPrevious: true })

    // Explicit View previous logs emits non-implicit logRequest with previous=true.
    act(() => {
      openLogs({ namespace: 'ml', podName: 'vllm-0', containers: ['vllm'], containerName: 'vllm', previous: true })
    })
    expect(tabs[0].logRequest).toMatchObject({ container: 'vllm', previous: true })
    expect(tabs[0].logRequest?.onlyIfPrevious).toBeUndefined()

    // Ordinary Logs click after Previous emits implicit onlyIfPrevious=true so
    // LogsViewer exits Previous if still in Previous, or does nothing if the
    // user already switched back to live streaming.
    act(() => {
      openLogs({ namespace: 'ml', podName: 'vllm-0', containers: ['vllm'], containerName: 'vllm' })
    })
    expect(tabs[0].logRequest).toMatchObject({ container: 'vllm', previous: false, onlyIfPrevious: true })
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

  it('clears userStopped latch when manually clicking Stream after initialPrevious so container switch streams', async () => {
    const fetchLogs = vi.fn(async () => ({ app: '2026-12-29T10:00:00Z RuntimeError: boom\n' }))
    const createStream = vi.fn(() => fakeStream())

    const { host } = mount(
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

    // Click Stream button manually to leave Previous mode.
    const streamBtn = Array.from(host.querySelectorAll('button')).find((b) => b.textContent?.trim() === 'Stream')
    expect(streamBtn).toBeTruthy()
    await act(async () => {
      streamBtn!.click()
      await Promise.resolve()
    })
    expect(createStream).toHaveBeenCalledTimes(1)
    expect(createStream).toHaveBeenLastCalledWith(expect.objectContaining({ container: 'app' }))

    // Switch container via select — must auto-stream `sidecar` instead of falling back to snapshot.
    const select = host.querySelector<HTMLSelectElement>('select')
    expect(select).toBeTruthy()
    await act(async () => {
      const setter = Object.getOwnPropertyDescriptor(HTMLSelectElement.prototype, 'value')!.set!
      setter.call(select, 'sidecar')
      select!.dispatchEvent(new Event('change', { bubbles: true }))
      await Promise.resolve()
    })
    expect(createStream).toHaveBeenCalledTimes(2)
    expect(createStream).toHaveBeenLastCalledWith(expect.objectContaining({ container: 'sidecar' }))
  })

  it('loads previous snapshot when Previous is ticked after a manual stream ends naturally', async () => {
    const listeners = new Map<string, Array<(ev: any) => void>>()
    const stream = {
      addEventListener: vi.fn((type: string, fn: (ev: any) => void) => {
        const list = listeners.get(type) ?? []
        list.push(fn)
        listeners.set(type, list)
      }),
      removeEventListener: vi.fn(),
      close: vi.fn(),
      readyState: 1,
      onerror: null,
      onmessage: null,
      onopen: null,
    } as unknown as EventSource
    const fetchLogs = vi.fn(async ({ previous }: { previous?: boolean }) => ({
      app: previous ? '2026-12-29T10:00:00Z FATAL: previous run\n' : '2026-12-29T10:01:00Z INFO: current run\n',
    }))
    const createStream = vi.fn(() => stream)

    const { host } = mount(
      <ToastProvider>
        <LogsViewer
          namespace="ml"
          podName="vllm-0"
          containers={['app']}
          initialContainer="app"
          initialPrevious={true}
          autoStream={true}
          fetchLogs={fetchLogs}
          createStream={createStream}
        />
      </ToastProvider>,
    )
    await act(async () => { await Promise.resolve() })
    expect(fetchLogs).toHaveBeenCalledTimes(1)

    // Manually click Stream, emit one current line, then end stream naturally.
    const streamBtn = Array.from(host.querySelectorAll('button')).find((b) => b.textContent?.trim() === 'Stream')!
    await act(async () => {
      streamBtn.click()
      await Promise.resolve()
    })
    await act(async () => {
      for (const fn of listeners.get('log') ?? []) {
        fn({ data: JSON.stringify({ content: 'INFO current stream line', timestamp: '2026-12-29T10:01:00Z', container: 'app' }) })
      }
      for (const fn of listeners.get('end') ?? []) {
        fn({ data: '{}' })
      }
      await Promise.resolve()
    })

    // Tick Previous checkbox — must fetch previous snapshot instead of skipping loadLogs.
    const checkbox = host.querySelector<HTMLInputElement>('input[type="checkbox"]')!
    expect(checkbox.disabled).toBe(false)
    await act(async () => {
      checkbox.click()
      await Promise.resolve()
    })
    expect(fetchLogs).toHaveBeenCalledTimes(2)
    expect(fetchLogs).toHaveBeenLastCalledWith(expect.objectContaining({ container: 'app', previous: true }))
  })

  it('clears buffer, bumps <500 range, handles repeated identical clicks, and returns cleanly to live stream', async () => {
    let resolvePending: ((v: { [k: string]: string }) => void) | null = null
    const fetchLogs = vi.fn(async ({ container, previous }: { container: string; previous?: boolean }) => {
      if (resolvePending === null && container === 'app' && previous) {
        return new Promise<{ [k: string]: string }>((resolve) => {
          resolvePending = resolve
        })
      }
      return { [container]: `2026-12-29T10:00:00Z ${container} prev=${String(previous)}\n` }
    })
    const streamInstances: ReturnType<typeof fakeStream>[] = []
    const createStream = vi.fn(() => {
      const s = fakeStream()
      streamInstances.push(s)
      return s
    })

    const { host, root } = mount(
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

    // Switch from live `sidecar` to previous `app` — request stays pending so we
    // verify stale buffer was cleared before loading completes, and tailLines >= 500.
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
    expect(fetchLogs).toHaveBeenCalledWith(expect.objectContaining({ container: 'app', previous: true, tailLines: 500 }))
    expect(host.textContent).not.toContain('ERR 1')

    await act(async () => {
      resolvePending?.({ app: '2026-12-29T10:00:00Z RuntimeError: first crash\n' })
      await Promise.resolve()
    })
    // Virtualizer has 0px viewport height in jsdom, so assert the live
    // severity chip updated from 0 to 1 error line on snapshot resolution.
    expect(host.textContent).toContain('ERR 1')

    // Repeated identical click (new nonce) must refetch.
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

    // Explicit transition back to Current on same container opens live stream.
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

    // Subsequent implicit ordinary Logs click while already live (!showPrevious)
    // must NOT reopen the stream or reset state.
    await act(async () => {
      root.render(
        <ToastProvider>
          <LogsViewer
            namespace="ml"
            podName="vllm-0"
            containers={['app', 'sidecar']}
            initialContainer="sidecar"
            runRequest={{ container: 'app', previous: false, onlyIfPrevious: true, nonce: 4 }}
            autoStream={true}
            fetchLogs={fetchLogs}
            createStream={createStream}
          />
        </ToastProvider>,
      )
      await Promise.resolve()
    })
    expect(createStream).toHaveBeenCalledTimes(2)
  })
})
