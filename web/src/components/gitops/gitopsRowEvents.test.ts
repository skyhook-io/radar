import { InfiniteQueryObserver, QueryClient } from '@tanstack/react-query'
import { describe, expect, it, vi } from 'vitest'
import { isGitOpsCountGroup, type K8sEvent } from '@skyhook-io/k8s-ui'
import {
  changesGitOpsRow,
  changesSveltosClusterDetail,
  changesSveltosDelivery,
  changesSveltosExplainCandidates,
  changesSveltosTargeting,
  gitopsTableChange,
  invalidateSveltosQueries,
  isCAPIClusterEvent,
  isSveltosSetEvent,
} from './gitopsRowEvents'

describe('changesGitOpsRow', () => {
  it('matches the Argo and Flux kinds the GitOps table lists', () => {
    expect(changesGitOpsRow('Application', 'argoproj.io')).toBe(true)
    expect(changesGitOpsRow('ApplicationSet', 'argoproj.io')).toBe(true)
    expect(changesGitOpsRow('Kustomization', 'kustomize.toolkit.fluxcd.io')).toBe(true)
    expect(changesGitOpsRow('HelmRelease', 'helm.toolkit.fluxcd.io')).toBe(true)
  })

  it('routes Sveltos delivery updates and CAPI Cluster updates to exact invalidation flags', () => {
    expect(changesSveltosDelivery('ClusterProfile', 'config.projectsveltos.io')).toBe(true)
    expect(changesSveltosDelivery('Profile', 'config.projectsveltos.io')).toBe(true)
    expect(changesSveltosDelivery('ClusterSummary', 'config.projectsveltos.io')).toBe(true)
    expect(changesSveltosDelivery('SveltosCluster', 'lib.projectsveltos.io')).toBe(true)
    expect(changesSveltosDelivery('SveltosCluster', 'other.example')).toBe(false)
    expect(changesSveltosDelivery('Profile', 'another.example')).toBe(false)
    expect(changesSveltosDelivery('Cluster', 'cluster.x-k8s.io')).toBe(false)

    expect(isCAPIClusterEvent('Cluster', 'cluster.x-k8s.io')).toBe(true)
    expect(isCAPIClusterEvent('Cluster', 'postgresql.cnpg.io')).toBe(false)

    expect(isSveltosSetEvent('Set', 'lib.projectsveltos.io')).toBe(true)
    expect(isSveltosSetEvent('ClusterSet', 'lib.projectsveltos.io')).toBe(true)
    expect(isSveltosSetEvent('Set', 'other.example')).toBe(false)

    expect(changesSveltosClusterDetail('Cluster', 'cluster.x-k8s.io', 'add')).toBe(true)
    expect(changesSveltosClusterDetail('Cluster', 'cluster.x-k8s.io', 'delete')).toBe(true)
    expect(changesSveltosClusterDetail('Cluster', 'cluster.x-k8s.io', 'update', true)).toBe(true)
    expect(changesSveltosClusterDetail('Cluster', 'cluster.x-k8s.io', 'update', false)).toBe(false)
    expect(changesSveltosClusterDetail('Cluster', 'postgresql.cnpg.io', 'add')).toBe(false)
    expect(changesSveltosClusterDetail('SveltosCluster', 'lib.projectsveltos.io', 'update')).toBe(true)

    expect(changesSveltosTargeting('Set', 'lib.projectsveltos.io', 'update')).toBe(true)
    expect(changesSveltosTargeting('ClusterSet', 'lib.projectsveltos.io', 'update')).toBe(true)
    expect(changesSveltosTargeting('Set', 'other.example', 'update')).toBe(false)

    expect(changesSveltosExplainCandidates('SveltosCluster', 'lib.projectsveltos.io', 'add')).toBe(true)
    expect(changesSveltosExplainCandidates('SveltosCluster', 'lib.projectsveltos.io', 'delete')).toBe(true)
    expect(changesSveltosExplainCandidates('SveltosCluster', 'lib.projectsveltos.io', 'update')).toBe(false)
    expect(changesSveltosExplainCandidates('Cluster', 'cluster.x-k8s.io', 'add')).toBe(true)
    expect(changesSveltosExplainCandidates('Cluster', 'cluster.x-k8s.io', 'delete')).toBe(true)
    expect(changesSveltosExplainCandidates('Cluster', 'cluster.x-k8s.io', 'update')).toBe(false)
    expect(changesSveltosExplainCandidates('Cluster', 'postgresql.cnpg.io', 'add')).toBe(false)

    expect(gitopsTableChange('ClusterProfile', 'config.projectsveltos.io', 'add')).toEqual({
      rows: false, sveltos: true, sveltosCluster: true, sveltosTargeting: true, sveltosCandidates: true, counts: true,
    })
    expect(gitopsTableChange('Profile', 'config.projectsveltos.io', 'delete')).toEqual({
      rows: false, sveltos: true, sveltosCluster: true, sveltosTargeting: true, sveltosCandidates: true, counts: true,
    })
    expect(gitopsTableChange('ClusterSummary', 'config.projectsveltos.io', 'delete')).toEqual({
      rows: false, sveltos: true, sveltosCluster: true, sveltosTargeting: true, sveltosCandidates: false, counts: false,
    })
    expect(gitopsTableChange('SveltosCluster', 'lib.projectsveltos.io', 'update')).toEqual({
      rows: false, sveltos: true, sveltosCluster: true, sveltosTargeting: true, sveltosCandidates: false, counts: false,
    })
    expect(gitopsTableChange('SveltosCluster', 'lib.projectsveltos.io', 'add')).toEqual({
      rows: false, sveltos: true, sveltosCluster: true, sveltosTargeting: true, sveltosCandidates: true, counts: false,
    })
    expect(gitopsTableChange('Cluster', 'cluster.x-k8s.io', 'add')).toEqual({
      rows: false, sveltos: false, sveltosCluster: true, sveltosTargeting: true, sveltosCandidates: true, counts: false,
    })
    expect(gitopsTableChange('Cluster', 'cluster.x-k8s.io', 'delete')).toEqual({
      rows: false, sveltos: false, sveltosCluster: true, sveltosTargeting: true, sveltosCandidates: true, counts: false,
    })
    expect(gitopsTableChange('Cluster', 'cluster.x-k8s.io', 'update', true)).toEqual({
      rows: false, sveltos: false, sveltosCluster: true, sveltosTargeting: true, sveltosCandidates: false, counts: false,
    })
    expect(gitopsTableChange('Set', 'lib.projectsveltos.io', 'update')).toEqual({
      rows: false, sveltos: false, sveltosCluster: false, sveltosTargeting: true, sveltosCandidates: false, counts: false,
    })
    expect(gitopsTableChange('ClusterSet', 'lib.projectsveltos.io', 'update')).toEqual({
      rows: false, sveltos: false, sveltosCluster: false, sveltosTargeting: true, sveltosCandidates: false, counts: false,
    })
    expect(gitopsTableChange('Cluster', 'postgresql.cnpg.io', 'update', true)).toEqual({
      rows: false, sveltos: false, sveltosCluster: false, sveltosTargeting: false, sveltosCandidates: false, counts: false,
    })
    expect(gitopsTableChange('SveltosCluster', 'other.example', 'update')).toEqual({
      rows: false, sveltos: false, sveltosCluster: false, sveltosTargeting: false, sveltosCandidates: false, counts: false,
    })
    expect(gitopsTableChange('Profile', 'another.example', 'add')).toEqual({
      rows: false, sveltos: false, sveltosCluster: false, sveltosTargeting: false, sveltosCandidates: false, counts: false,
    })
  })

  it('does not trigger Sveltos invalidation for a CAPI status-only update frame carrying a non-nil diff', () => {
    const capiStatusFrame: K8sEvent = {
      kind: 'Cluster',
      group: 'cluster.x-k8s.io',
      namespace: 'fleet',
      name: 'capi-spoke',
      operation: 'update',
      diff: {
        fields: [{ path: 'status.conditions[Ready]', oldValue: 'False', newValue: 'True' }],
        summary: 'status.conditions[Ready] changed',
      },
    }
    expect(gitopsTableChange(capiStatusFrame.kind, capiStatusFrame.group, capiStatusFrame.operation, capiStatusFrame.notifySSE)).toEqual({
      rows: false,
      sveltos: false,
      sveltosCluster: false,
      sveltosTargeting: false,
      sveltosCandidates: false,
      counts: false,
    })

    const capiPauseFrame: K8sEvent = {
      ...capiStatusFrame,
      notifySSE: true,
    }
    expect(gitopsTableChange(capiPauseFrame.kind, capiPauseFrame.group, capiPauseFrame.operation, capiPauseFrame.notifySSE)).toEqual({
      rows: false,
      sveltos: false,
      sveltosCluster: true,
      sveltosTargeting: true,
      sveltosCandidates: false,
      counts: false,
    })
  })

  it('matches the Flux sources whose URLs the rows show', () => {
    for (const kind of ['GitRepository', 'HelmRepository', 'OCIRepository', 'Bucket']) {
      expect(changesGitOpsRow(kind, 'source.toolkit.fluxcd.io')).toBe(true)
    }
    expect(changesGitOpsRow('Alert', 'notification.toolkit.fluxcd.io')).toBe(false)
  })

  it('ignores other Argo kinds and same-named kinds from other groups', () => {
    expect(changesGitOpsRow('Rollout', 'argoproj.io')).toBe(false)
    expect(changesGitOpsRow('Workflow', 'argoproj.io')).toBe(false)
    expect(changesGitOpsRow('Application', 'app.k8s.io')).toBe(false)
    expect(changesGitOpsRow('Kustomization', 'kustomize.config.k8s.io')).toBe(false)
    expect(changesGitOpsRow('HelmRelease', undefined)).toBe(false)
  })
})

describe('isGitOpsCountGroup', () => {
  it('covers every group the GitOps totals count, and nothing else', () => {
    for (const group of ['argoproj.io', 'source.toolkit.fluxcd.io', 'kustomize.toolkit.fluxcd.io', 'helm.toolkit.fluxcd.io', 'notification.toolkit.fluxcd.io']) {
      expect(isGitOpsCountGroup(group)).toBe(true)
    }
    expect(isGitOpsCountGroup('apps')).toBe(false)
    expect(isGitOpsCountGroup('')).toBe(false)
    expect(isGitOpsCountGroup(undefined)).toBe(false)
  })
})

describe('gitopsTableChange', () => {
  it('refreshes rows on any row change but totals only on add or delete', () => {
    expect(gitopsTableChange('Application', 'argoproj.io', 'update')).toEqual({
      rows: true, sveltos: false, sveltosCluster: false, sveltosTargeting: false, sveltosCandidates: false, counts: false,
    })
    expect(gitopsTableChange('Application', 'argoproj.io', 'add')).toEqual({
      rows: true, sveltos: false, sveltosCluster: false, sveltosTargeting: false, sveltosCandidates: false, counts: true,
    })
    expect(gitopsTableChange('Alert', 'notification.toolkit.fluxcd.io', 'delete')).toEqual({
      rows: false, sveltos: false, sveltosCluster: false, sveltosTargeting: false, sveltosCandidates: false, counts: true,
    })
    expect(gitopsTableChange('Alert', 'notification.toolkit.fluxcd.io', 'update')).toEqual({
      rows: false, sveltos: false, sveltosCluster: false, sveltosTargeting: false, sveltosCandidates: false, counts: false,
    })
    expect(gitopsTableChange('Deployment', 'apps', 'add')).toEqual({
      rows: false, sveltos: false, sveltosCluster: false, sveltosTargeting: false, sveltosCandidates: false, counts: false,
    })
  })
})

describe('Sveltos explanation invalidation', () => {
  it('marks loaded delivery pages stale and refreshes single-page reads after a ClusterSummary event', async () => {
    const client = new QueryClient()
    const paged = { pages: ['first', 'second'], pageParams: [undefined, 'cursor'] }
    const single = { pages: ['first'], pageParams: [undefined] }
    const keys = [
      ['sveltos', 'overview', '/api', '', 'profiles'],
      ['sveltos', 'overview', '/api', '', 'registrations'],
      ['sveltos', 'profile', '/api', 'clusterprofiles', '', 'baseline'],
    ]
    const observe = (queryKey: string[], initialData: typeof paged, queryFn: () => Promise<string>) =>
      new InfiniteQueryObserver(client, {
        queryKey, initialData, queryFn, initialPageParam: undefined,
        getNextPageParam: () => undefined, staleTime: Infinity,
      }).subscribe(() => {})
    const pagedFetch = vi.fn(async () => 'updated')
    const singleFetch = vi.fn(async () => 'updated')
    const singleKey = ['sveltos', 'profile', '/api', 'clusterprofiles', '', 'other']
    const unsubscribe = [
      ...keys.map(key => observe(key, paged, pagedFetch)),
      observe(singleKey, single, singleFetch),
    ]
    try {
      const change = gitopsTableChange('ClusterSummary', 'config.projectsveltos.io', 'update')
      invalidateSveltosQueries(client, { profile: change.sveltos })
      invalidateSveltosQueries(client, { overview: change.sveltos })

      for (const key of keys) {
        expect(client.getQueryData(key)).toEqual(paged)
        expect(client.getQueryState(key)?.isInvalidated).toBe(true)
      }
      expect(pagedFetch).not.toHaveBeenCalled()
      await vi.waitFor(() => expect(client.getQueryData(singleKey)).toEqual({ ...single, pages: ['updated'] }))
    } finally {
      unsubscribe.forEach(stop => stop())
      client.clear()
    }
  })

  it('invalidates open explanation queries on Set/ClusterSet changes without churning delivery queries', () => {
    for (const kind of ['Set', 'ClusterSet']) {
      const change = gitopsTableChange(kind, 'lib.projectsveltos.io', 'update')
      const invalidateQueries = vi.fn()
      invalidateSveltosQueries(
        { invalidateQueries },
        {
          profile: change.sveltos,
          cluster: change.sveltosCluster,
          targeting: change.sveltosTargeting,
          candidates: change.sveltosCandidates,
        },
      )
      const keys = invalidateQueries.mock.calls.map(([arg]) => arg.queryKey)
      expect(keys).toEqual([
        ['sveltos', 'profile-explain'],
        ['sveltos', 'cluster-non-targeting'],
      ])
    }
  })

  it('invalidates the candidate picker on SveltosCluster and CAPI Cluster add/delete events', () => {
    for (const [kind, group, op] of [
      ['SveltosCluster', 'lib.projectsveltos.io', 'add'],
      ['SveltosCluster', 'lib.projectsveltos.io', 'delete'],
      ['Cluster', 'cluster.x-k8s.io', 'add'],
      ['Cluster', 'cluster.x-k8s.io', 'delete'],
    ] as const) {
      const change = gitopsTableChange(kind, group, op)
      const invalidateQueries = vi.fn()
      invalidateSveltosQueries(
        { invalidateQueries },
        {
          profile: change.sveltos,
          cluster: change.sveltosCluster,
          targeting: change.sveltosTargeting,
          candidates: change.sveltosCandidates,
        },
      )
      const keys = invalidateQueries.mock.calls.map(([arg]) => arg.queryKey)
      expect(keys).toContainEqual(['sveltos', 'profile-explain-candidates'])
    }
  })
})
