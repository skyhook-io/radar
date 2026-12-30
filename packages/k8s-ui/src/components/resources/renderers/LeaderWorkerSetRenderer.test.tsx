import { describe, expect, it } from 'vitest'
import { renderToString } from 'react-dom/server'
import { LeaderWorkerSetRenderer } from './LeaderWorkerSetRenderer'

describe('LeaderWorkerSetRenderer', () => {
  it('renders status, group sizing, rollout policy, leader/worker templates with GPU requests, and conditions', () => {
    const lws = {
      apiVersion: 'leaderworkerset.x-k8s.io/v1',
      kind: 'LeaderWorkerSet',
      metadata: { name: 'vllm-deepseek', namespace: 'serving' },
      spec: {
        replicas: 2,
        startupPolicy: 'LeaderCreated',
        rolloutStrategy: {
          type: 'RollingUpdate',
          rollingUpdateConfiguration: { maxUnavailable: 1, maxSurge: 0 },
        },
        leaderWorkerTemplate: {
          size: 4,
          restartPolicy: 'RecreateGroupOnPodRestart',
          leaderTemplate: {
            spec: {
              containers: [
                {
                  name: 'vllm-leader',
                  image: 'vllm/vllm-openai:v0.8.0',
                  resources: { limits: { 'nvidia.com/gpu': '8' } },
                },
              ],
            },
          },
          workerTemplate: {
            spec: {
              containers: [
                {
                  name: 'vllm-worker',
                  image: 'vllm/vllm-openai:v0.8.0',
                  resources: { limits: { 'nvidia.com/gpu': '8' } },
                },
              ],
            },
          },
        },
      },
      status: {
        readyReplicas: 2,
        updatedReplicas: 2,
        conditions: [{ type: 'Available', status: 'True', reason: 'AllGroupsReady' }],
      },
    }
    const html = renderToString(<LeaderWorkerSetRenderer data={lws} />).replace(/<!-- -->/g, '')
    expect(html).toContain('Available')
    expect(html).toContain('2/2')
    expect(html).toContain('4 pods per group')
    expect(html).toContain('LeaderCreated')
    expect(html).toContain('RecreateGroupOnPodRestart')
    expect(html).toContain('vllm-leader')
    expect(html).toContain('vllm-worker')
    expect(html).toContain('nvidia.com/gpu=8')
  })
})
