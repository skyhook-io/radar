import { describe, expect, it } from 'vitest'
import { getPodRestarts } from './resource-utils'

const podWith = (appRestarts: number) => ({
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
      // A native sidecar that the kubelet has restarted 7 times.
      { name: 'envoy', ready: true, restartCount: 7, state: { running: {} } },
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
