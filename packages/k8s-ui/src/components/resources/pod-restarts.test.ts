import { describe, expect, it } from 'vitest'
import { getPodProblems, getPodRestarts, podMatchesProblemCategory } from './resource-utils'

const podWith = (appRestarts: number, sidecarRestarts = 7) => ({
  metadata: { name: 'mesh-app', namespace: 'default' },
  spec: {
    initContainers: [
      { name: 'db-migrate', image: 'migrate:1' },
      { name: 'envoy', image: 'envoy:1', restartPolicy: 'Always' },
    ],
    containers: [{ name: 'app', image: 'app:1' }],
  },
  status: {
    phase: 'Running',
    initContainerStatuses: [
      // A regular init container that retried before it completed.
      { name: 'db-migrate', ready: false, restartCount: 3, state: { terminated: { exitCode: 0 } } },
      // A native sidecar that the kubelet has restarted `sidecarRestarts` times (7 by default).
      { name: 'envoy', ready: true, restartCount: sidecarRestarts, state: { running: {} } },
    ],
    containerStatuses: [{ name: 'app', ready: true, restartCount: appRestarts, state: { running: {} } }],
  },
})

describe('getPodRestarts', () => {
  it('adds the native sidecar restarts and not those of a completed regular init container', () => {
    // sidecar 7 + app 0; the completed init container's 3 must not be added.
    expect(getPodRestarts(podWith(0))).toBe(7)
  })

  it('adds sidecar restarts to the restarts of the regular containers', () => {
    expect(getPodRestarts(podWith(2))).toBe(9)
  })

  it('does not count a regular init container that restarted when the pod has no sidecar', () => {
    const pod = {
      spec: { initContainers: [{ name: 'db-migrate' }], containers: [{ name: 'app' }] },
      status: {
        initContainerStatuses: [{ name: 'db-migrate', restartCount: 3, state: { terminated: { exitCode: 0 } } }],
        containerStatuses: [{ name: 'app', ready: true, restartCount: 0, state: { running: {} } }],
      },
    }
    expect(getPodRestarts(pod)).toBe(0)
  })

  it('is unchanged for a pod without init containers', () => {
    const pod = {
      spec: { containers: [{ name: 'app' }, { name: 'log' }] },
      status: {
        containerStatuses: [
          { name: 'app', restartCount: 4 },
          { name: 'log', restartCount: 1 },
        ],
      },
    }
    expect(getPodRestarts(pod)).toBe(5)
  })

  it('returns 0 for a missing pod instead of throwing', () => {
    expect(getPodRestarts(undefined)).toBe(0)
  })
})

describe('Other problem filter with native sidecar restarts', () => {
  it('does not match a pod whose app container has 6 restarts and whose sidecar has 1', () => {
    const pod = podWith(6, 1)
    const restarts = getPodRestarts(pod)
    const problems = getPodProblems(pod)
    // The pod total (6 + 1) differs from the per-container message ("6 restarts").
    expect(restarts).toBe(7)
    expect(problems.map(p => p.message)).toEqual(['6 restarts'])
    expect(podMatchesProblemCategory(problems, restarts, 'Other')).toBe(false)
    expect(podMatchesProblemCategory(problems, restarts, 'High Restarts')).toBe(true)
  })

  it('does not match Other when the pod total equals the container restart count', () => {
    const pod = podWith(6, 0)
    const restarts = getPodRestarts(pod)
    expect(restarts).toBe(6)
    expect(podMatchesProblemCategory(getPodProblems(pod), restarts, 'Other')).toBe(false)
  })

  it('still matches Other for an unrecognised problem next to a restart message', () => {
    const problems = [
      { severity: 'medium' as const, message: '6 restarts' },
      { severity: 'high' as const, message: 'Evicted' },
    ]
    expect(podMatchesProblemCategory(problems, 7, 'Other')).toBe(true)
  })
})
