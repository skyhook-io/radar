import { describe, expect, it } from 'vitest'
import { renderToString } from 'react-dom/server'
import { KaiPodGroupRenderer, KaiQueueRenderer } from './KaiRenderers'
import { getKaiPodGroupStatus } from '../resource-utils-kai'

describe('KaiQueueRenderer', () => {
  it('renders queue hierarchy, quota table, allocated usage, and child queues', () => {
    const data = {
      apiVersion: 'scheduling.run.ai/v2',
      kind: 'Queue',
      metadata: { name: 'team-a' },
      spec: {
        parentQueue: 'dept-ml',
        priority: 100,
        resources: {
          gpu: { quota: 4, limit: 8, overQuotaWeight: 2 },
          cpu: { quota: 16000, limit: -1, overQuotaWeight: 1 },
        },
      },
      status: {
        allocated: { 'nvidia.com/gpu': '2', cpu: '8' },
        requested: { 'nvidia.com/gpu': '3' },
        childQueues: ['team-a-train', 'team-a-infer'],
      },
    }

    const html = renderToString(<KaiQueueRenderer data={data} />).replace(/<!-- -->/g, '')
    expect(html).toContain('Parent Queue')
    expect(html).toContain('dept-ml')
    expect(html).toContain('Quota &amp; Limits')
    expect(html).toContain('Deserved Quota')
    expect(html).toContain('GPU: 2')
    expect(html).toContain('team-a-train')
    expect(html).toContain('team-a-infer')
  })

  it('handles unlimited (-1) quota cleanly without crashing', () => {
    const data = {
      apiVersion: 'scheduling.run.ai/v2',
      kind: 'Queue',
      metadata: { name: 'root' },
      spec: {
        resources: {
          gpu: { quota: -1, limit: -1 },
        },
      },
    }

    const html = renderToString(<KaiQueueRenderer data={data} />).replace(/<!-- -->/g, '')
    expect(html).toContain('Unlimited')
  })
})

describe('KaiPodGroupRenderer', () => {
  it('renders v2alpha2 queue link, resourcesStatus, and schedulingConditions alert without fabricating pod counts', () => {
    const data = {
      apiVersion: 'scheduling.run.ai/v2alpha2',
      kind: 'PodGroup',
      metadata: { name: 'pg-train-0', namespace: 'ml-team' },
      spec: {
        queue: 'team-a',
        minMember: 4,
        priorityClassName: 'train',
      },
      status: {
        resourcesStatus: {
          allocated: { 'nvidia.com/gpu': '0' },
          requested: { 'nvidia.com/gpu': '4' },
        },
        schedulingConditions: [
          {
            type: 'UnschedulableOnNodePool',
            status: 'True',
            reason: 'NonPreemptibleOverQuota',
            message: 'insufficient nvidia.com/gpu in queue team-a',
          },
        ],
      },
    }

    const html = renderToString(<KaiPodGroupRenderer data={data} />).replace(/<!-- -->/g, '')
    expect(html).toContain('team-a')
    expect(html).toContain('Min Members')
    expect(html).toContain('0 allocated · 4 requested')
    expect(html).toContain('NonPreemptibleOverQuota')
    expect(html).toContain('insufficient nvidia.com/gpu in queue team-a')
    expect(html).not.toContain('0 running · 0 pending')
  })

  it('derives Allocated/Partially allocated/Pending from v2alpha2 resourcesStatus and formats milli GPU quantities', () => {
    const allocated = {
      apiVersion: 'scheduling.run.ai/v2alpha2',
      kind: 'PodGroup',
      metadata: { name: 'pg-half', namespace: 'ml-team' },
      spec: { queue: 'team-a', minMember: 1 },
      status: {
        resourcesStatus: {
          allocated: { 'nvidia.com/gpu': '500m' },
          requested: { 'nvidia.com/gpu': '500m' },
        },
      },
    }
    expect(getKaiPodGroupStatus(allocated)).toMatchObject({ text: 'Allocated', level: 'healthy' })
    const html = renderToString(<KaiPodGroupRenderer data={allocated} />).replace(/<!-- -->/g, '')
    expect(html).toContain('0.5 allocated · 0.5 requested')
    expect(html).not.toContain('500m')

    const partial = {
      ...allocated,
      status: { resourcesStatus: { allocated: { 'nvidia.com/gpu': '2' }, requested: { 'nvidia.com/gpu': '4' } } },
    }
    expect(getKaiPodGroupStatus(partial)).toMatchObject({ text: 'Partially allocated', level: 'degraded' })

    const pending = {
      ...allocated,
      status: { resourcesStatus: { allocated: { 'nvidia.com/gpu': '0' }, requested: { 'nvidia.com/gpu': '4' } } },
    }
    expect(getKaiPodGroupStatus(pending)).toMatchObject({ text: 'Pending', level: 'neutral' })
  })
})
