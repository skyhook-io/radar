import { afterEach, describe, expect, it, vi } from 'vitest'
import {
  initNavigationMap,
  resetNavigationMap,
} from '@skyhook-io/k8s-ui/utils/navigation'
import { openExternal, relatedResourcePath, resourcePath, runGroupHistoryPath, withCrossViewParams, writeViewParams } from './navigation'

afterEach(resetNavigationMap)

describe('openExternal', () => {
  afterEach(() => vi.unstubAllGlobals())

  it.each([
    ['the desktop endpoint is unavailable', () => Promise.resolve({ ok: false })],
    ['the request fails', () => Promise.reject(new Error('offline'))],
  ])('opens an isolated tab when %s', async (_, fetchResult) => {
    const open = vi.fn()
    vi.stubGlobal('fetch', vi.fn(fetchResult))
    vi.stubGlobal('window', { open })
    openExternal('https://example.com/')
    await vi.waitFor(() => expect(open).toHaveBeenCalledWith('https://example.com/', '_blank', 'noopener,noreferrer'))
  })
})

describe('resource navigation paths', () => {
  it('routes the native PodGroup by its scheduling API group', () => {
    initNavigationMap([
      {
        group: 'scheduling.k8s.io',
        version: 'v1beta1',
        kind: 'PodGroup',
        name: 'podgroups',
        namespaced: true,
        isCrd: false,
        verbs: ['get', 'list'],
      },
    ])

    expect(
      resourcePath({
        kind: 'PodGroup',
        group: 'scheduling.k8s.io',
        namespace: 'default',
        name: 'batch',
      }),
    ).toBe(
      '/resources/podgroups?resource=default%2Fbatch&apiGroup=scheduling.k8s.io',
    )
  })

  it('preserves Radar virtual PodGroup navigation without an API group', () => {
    expect(
      relatedResourcePath({
        kind: 'PodGroup',
        namespace: 'default',
        name: 'batch',
      }),
    ).toBe('/workload/pods/default/batch')
  })
})


describe('run group box navigation', () => {
  const box = (kind: string, group: string, namespace: string, name: string) => ({ definition: { kind, group, namespace, name } })

  it('opens the page of the definition whose runs the box stands for', () => {
    expect(runGroupHistoryPath(box('CronJob', 'batch', 'ops', 'backup'))).toBe('/workload/cronjobs/ops/backup?apiGroup=batch')
    expect(runGroupHistoryPath(box('WorkflowTemplate', 'argoproj.io', 'ci', 'build')))
      .toBe('/workload/workflowtemplates/ci/build?apiGroup=argoproj.io')
  })

  it('opens a cluster-scoped template without a namespace', () => {
    expect(runGroupHistoryPath(box('ClusterWorkflowTemplate', 'argoproj.io', '', 'shared')))
      .toBe('/workload/clusterworkflowtemplates/_/shared?apiGroup=argoproj.io')
  })

  it('opens nothing for a box that names no definition', () => {
    expect(runGroupHistoryPath({ hiddenRuns: 4 })).toBeUndefined()
  })
})

describe('JobSet investigation navigation', () => {
  it('preserves selected member and tab on the exact JobSet route', () => {
    expect(relatedResourcePath({ kind: 'jobsets', namespace: 'training', name: 'wide', group: 'jobset.x-k8s.io', run: 'jobs/training/worker-240', tab: 'logs' })).toBe('/workload/jobsets/training/wide?apiGroup=jobset.x-k8s.io&run=jobs%2Ftraining%2Fworker-240&tab=logs')
  })
  it('leaves colliding JobSet kinds in their group-aware drawer', () => {
    expect(relatedResourcePath({ kind: 'jobsets', namespace: 'training', name: 'wide', group: 'other.example' })).toBe('/resources/jobsets?resource=training%2Fwide&apiGroup=other.example')
  })
})



describe('withCrossViewParams', () => {
  it('carries the namespace pick and open investigation onto a bare path', () => {
    expect(withCrossViewParams('/gitops/argo/argocd/app', '?namespaces=a,b&ai-run=r1&tab=yaml'))
      .toBe('/gitops/argo/argocd/app?namespaces=a%2Cb&ai-run=r1')
  })

  it('keeps what the path sets itself, and its hash', () => {
    expect(withCrossViewParams('/resources/pods?namespaces=x#top', '?namespaces=a&ai-run=r1'))
      .toBe('/resources/pods?namespaces=x&ai-run=r1#top')
  })

  it('leaves the path alone when nothing is scoped', () => {
    expect(withCrossViewParams('/helm', '')).toBe('/helm')
  })
})

describe('writeViewParams', () => {
  it('keeps topology mode and grouping only on topology', () => {
    const topology = new URLSearchParams('namespace=old&apiGroup=example.com')
    writeViewParams(topology, [], { mode: 'architecture', grouping: 'app' })
    expect(topology.toString()).toBe('apiGroup=example.com&mode=architecture&group=app')

    const issues = new URLSearchParams('mode=architecture&group=app&kind=Widget&apiGroup=example.com&resource=ns%2Fw')
    writeViewParams(issues, ['ns'], null)
    expect(issues.toString()).toBe('kind=Widget&apiGroup=example.com&resource=ns%2Fw&namespaces=ns')

    // Legacy ?mode=traffic normalizes to default resources (mode param removed).
    const legacy = new URLSearchParams('mode=traffic&group=app')
    writeViewParams(legacy, [], { mode: 'resources', grouping: 'app' })
    expect(legacy.toString()).toBe('group=app')

    const deprecatedTrafficArg = new URLSearchParams('mode=traffic')
    writeViewParams(deprecatedTrafficArg, [], { mode: 'traffic', grouping: 'none' })
    expect(deprecatedTrafficArg.toString()).toBe('')
  })
})
