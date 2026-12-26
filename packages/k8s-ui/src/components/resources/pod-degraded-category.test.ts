import { describe, expect, it } from 'vitest'
import { getPodProblems, getPodRestarts, podMatchesProblemCategory } from './resource-utils'

// The pods the server counts as degraded on the dashboard (health.Pod degraded or
// unknown) and the ones it counts elsewhere; the link's filter must agree.
const ago = (minutes: number) => new Date(Date.now() - minutes * 60_000).toISOString()
const running = (container: Record<string, unknown>) => ({
  metadata: { name: 'p', creationTimestamp: ago(60) },
  spec: { nodeName: 'n1' },
  status: { phase: 'Running', podIP: '10.0.0.1', containerStatuses: [{ name: 'app', ready: true, restartCount: 0, state: { running: {} }, ...container }] },
})

const probed = (notReadyFor: number) => ({
  ...running({ ready: false }),
  spec: { nodeName: 'n1', containers: [{ name: 'app', readinessProbe: { httpGet: { path: '/' } } }] },
  status: { ...running({ ready: false }).status, conditions: [{ type: 'Ready', status: 'False', lastTransitionTime: ago(notReadyFor) }] },
})

const startupProbed = (started: boolean) => ({
  ...running({ ready: false, started }),
  spec: { nodeName: 'n1', containers: [{ name: 'app', startupProbe: { exec: { command: ['cat', '/tmp/ready'] } }, readinessProbe: { exec: { command: ['cat', '/tmp/ready'] } } }] },
  status: { ...running({ ready: false, started }).status, conditions: [{ type: 'Ready', status: 'False', lastTransitionTime: ago(10) }] },
})

const degraded = {
  'running, its readiness probe failing for six minutes': probed(6),
  'running, its readiness probe failing after its startup probe passed': startupProbed(true),
  'pending past the startup grace with no container problem yet': { metadata: { name: 'p', creationTimestamp: ago(7) }, spec: { nodeName: 'n1' }, status: { phase: 'Pending' } },
  'unschedulable past the grace': { metadata: { name: 'p', creationTimestamp: ago(7) }, spec: {}, status: { phase: 'Pending', conditions: [{ type: 'PodScheduled', status: 'False', reason: 'Unschedulable' }] } },
  'on a lost node (phase Unknown)': { metadata: { name: 'p', creationTimestamp: ago(60) }, spec: { nodeName: 'n1' }, status: { phase: 'Unknown' } },
  // The kubelet stopped reporting, so the last container state is stale: unknown, not failing.
  'on a lost node with a stale ImagePullBackOff': { metadata: { name: 'p', creationTimestamp: ago(60) }, spec: { nodeName: 'n1' }, status: { phase: 'Unknown', containerStatuses: [{ name: 'app', ready: false, restartCount: 0, state: { waiting: { reason: 'ImagePullBackOff' } } }] } },
}

const notDegraded = {
  healthy: running({}),
  'running, its readiness probe failing for one minute (still rolling out)': probed(1),
  'running, a container not ready with no readiness probe': running({ ready: false }),
  'running, its startup probe not passed yet, so the readiness probe has not run': startupProbed(false),
  'crash looping (counted as failing)': running({ ready: false, restartCount: 9, state: { waiting: { reason: 'CrashLoopBackOff' } } }),
  'failed (counted as failing)': { metadata: { name: 'p', creationTimestamp: ago(60) }, spec: {}, status: { phase: 'Failed' } },
  'pending within the grace': { metadata: { name: 'p', creationTimestamp: ago(1) }, spec: { nodeName: 'n1' }, status: { phase: 'Pending' } },
  'unschedulable within the startup grace': { metadata: { name: 'p', creationTimestamp: ago(1) }, spec: {}, status: { phase: 'Pending', conditions: [{ type: 'PodScheduled', status: 'False', reason: 'Unschedulable' }] } },
  'healthy but stuck terminating': { ...running({}), metadata: { name: 'p', creationTimestamp: ago(60), deletionTimestamp: ago(30) } },
}

const matches = (pod: unknown) => podMatchesProblemCategory(getPodProblems(pod), getPodRestarts(pod), 'Degraded', pod)

describe('the Degraded pod filter', () => {
  it.each(Object.entries(degraded))('matches a pod %s', (_, pod) => {
    expect(matches(pod)).toBe(true)
  })

  it.each(Object.entries(notDegraded))('leaves out a pod %s', (_, pod) => {
    expect(matches(pod)).toBe(false)
  })

  it('needs the pod itself, since its problem list says nothing about a slow Pending', () => {
    const pod = degraded['pending past the startup grace with no container problem yet']
    expect(getPodProblems(pod)).toEqual([])
    expect(podMatchesProblemCategory([], 0, 'Degraded')).toBe(false)
  })
})

// The server's failing bucket (health.Pod unhealthy): Failed phase, stable crash
// loops, active OOMKilled, and every fatal waiting reason, init or main.
const waiting = (reason: string) => running({ ready: false, state: { waiting: { reason } } })
const failing = {
  'with a config error': waiting('CreateContainerConfigError'),
  'that can’t create its container': waiting('CreateContainerError'),
  'that can’t run its container': waiting('RunContainerError'),
  'with an invalid image name': waiting('InvalidImageName'),
  'pulling an image that fails': waiting('ImagePullBackOff'),
  'crash looping': waiting('CrashLoopBackOff'),
  'in phase Failed': notDegraded['failed (counted as failing)'],
  'with a failing init container': { metadata: { name: 'p', creationTimestamp: ago(60) }, spec: { nodeName: 'n1' }, status: { phase: 'Pending', initContainerStatuses: [{ name: 'init', state: { waiting: { reason: 'CreateContainerConfigError' } } }] } },
}

describe('the Failing pod filter', () => {
  const failingMatch = (pod: unknown) => podMatchesProblemCategory(getPodProblems(pod), getPodRestarts(pod), 'Failing', pod)

  it.each(Object.entries(failing))('matches a pod %s', (_, pod) => {
    expect(failingMatch(pod)).toBe(true)
  })

  it.each(Object.entries(degraded))('leaves out a degraded pod %s', (_, pod) => {
    expect(failingMatch(pod)).toBe(false)
  })
})

describe('the Failing pod filter', () => {
  const failing = (pod: unknown) => podMatchesProblemCategory(getPodProblems(pod), getPodRestarts(pod), 'Failing', pod)
  const oom = { terminated: { reason: 'OOMKilled', exitCode: 137, finishedAt: ago(0.2) } }

  it('matches a container back up seconds after an OOM kill, with no readiness probe', () => {
    expect(failing(running({ restartCount: 1, lastState: oom, state: { running: { startedAt: ago(0.1) } } }))).toBe(true)
  })

  it('leaves it out once the settle window has passed', () => {
    expect(failing(running({ restartCount: 1, lastState: oom, state: { running: { startedAt: ago(10) } } }))).toBe(false)
  })
})
