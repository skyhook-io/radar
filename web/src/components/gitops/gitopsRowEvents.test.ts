import { QueryClient, QueryObserver } from '@tanstack/react-query'
import { describe, expect, it, vi } from 'vitest'
import { isGitOpsCountGroup } from '@skyhook-io/k8s-ui'
import {
  changesGitOpsRow,
  createGitOpsInsightsInvalidator,
  gitopsDetailNamespaceFromPath,
  gitopsTableChange,
  matchesGitOpsInsightEventNamespace,
} from './gitopsRowEvents'

describe('changesGitOpsRow', () => {
  it('matches the kinds the GitOps table lists', () => {
    expect(changesGitOpsRow('Application', 'argoproj.io')).toBe(true)
    expect(changesGitOpsRow('ApplicationSet', 'argoproj.io')).toBe(true)
    expect(changesGitOpsRow('Kustomization', 'kustomize.toolkit.fluxcd.io')).toBe(true)
    expect(changesGitOpsRow('HelmRelease', 'helm.toolkit.fluxcd.io')).toBe(true)
    expect(changesGitOpsRow('ResourceSet', 'fluxcd.controlplane.io')).toBe(true)
    expect(changesGitOpsRow('FluxInstance', 'fluxcd.controlplane.io')).toBe(false)
  })

  it('tracks profile results and counts only in the right groups', () => {
    const group = 'config.projectsveltos.io'
    for (const kind of ['ClusterProfile', 'Profile']) {
      expect(gitopsTableChange(kind, group, 'add')).toEqual({ rows: true, counts: true })
      expect(changesGitOpsRow(kind, 'other.io')).toBe(false)
    }
    expect(changesGitOpsRow('ClusterSummary', group)).toBe(true)
    expect(gitopsTableChange('ClusterSummary', group, 'add').counts).toBe(false)
    expect(gitopsTableChange('SveltosCluster', 'lib.projectsveltos.io', 'update')).toEqual({ rows: true, counts: false })
    expect(gitopsTableChange('Cluster', 'cluster.x-k8s.io', 'update')).toEqual({ rows: true, counts: false })
    expect(changesGitOpsRow('Cluster', 'postgresql.cnpg.io')).toBe(false)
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
    expect(isGitOpsCountGroup('fluxcd.controlplane.io', 'ResourceSet')).toBe(true)
    expect(isGitOpsCountGroup('fluxcd.controlplane.io', 'FluxReport')).toBe(false)
    expect(isGitOpsCountGroup('apps')).toBe(false)
    expect(isGitOpsCountGroup('')).toBe(false)
    expect(isGitOpsCountGroup(undefined)).toBe(false)
  })
})

describe('gitopsTableChange', () => {
  it('refreshes rows on any row change but totals only on add or delete', () => {
    expect(gitopsTableChange('Application', 'argoproj.io', 'update')).toEqual({ rows: true, counts: false })
    expect(gitopsTableChange('Application', 'argoproj.io', 'add')).toEqual({ rows: true, counts: true })
    expect(gitopsTableChange('Alert', 'notification.toolkit.fluxcd.io', 'delete')).toEqual({ rows: false, counts: true })
    expect(gitopsTableChange('Alert', 'notification.toolkit.fluxcd.io', 'update')).toEqual({ rows: false, counts: false })
    expect(gitopsTableChange('Deployment', 'apps', 'add')).toEqual({ rows: false, counts: false })
  })
})

describe('gitopsDetailNamespaceFromPath', () => {
  it('extracts the root namespace from a GitOps detail route', () => {
    expect(gitopsDetailNamespaceFromPath('/gitops/detail/applications/argocd/guestbook')).toBe('argocd')
    expect(gitopsDetailNamespaceFromPath('/gitops/detail/kustomizations/flux-system/apps')).toBe('flux-system')
    expect(gitopsDetailNamespaceFromPath('/gitops/detail/applications/team%2Da/app')).toBe('team-a')
  })

  it('returns null for the GitOps list view and cluster-scoped detail routes', () => {
    expect(gitopsDetailNamespaceFromPath('/gitops')).toBeNull()
    expect(gitopsDetailNamespaceFromPath('/gitops/detail/clusterprofiles/_/prod')).toBeNull()
    expect(gitopsDetailNamespaceFromPath('/resources/pods')).toBeNull()
  })
})

describe('matchesGitOpsInsightEventNamespace', () => {
  it('matches only gitops-insights queries whose root namespace matches the event namespace', () => {
    const argoKey = ['gitops-insights', 'applications', 'argocd', 'guestbook', 'argoproj.io', []]
    const fluxKey = ['gitops-insights', 'kustomizations', 'flux-system', 'apps', 'kustomize.toolkit.fluxcd.io', []]

    expect(matchesGitOpsInsightEventNamespace(argoKey, 'argocd')).toBe(true)
    expect(matchesGitOpsInsightEventNamespace(argoKey, 'kube-system')).toBe(false)
    expect(matchesGitOpsInsightEventNamespace(argoKey, new Set(['kube-system', 'argocd']))).toBe(true)
    expect(matchesGitOpsInsightEventNamespace(fluxKey, new Set(['kube-system', 'argocd']))).toBe(false)
    expect(matchesGitOpsInsightEventNamespace(['gitops-tree', 'applications', 'argocd', 'guestbook'], 'argocd')).toBe(false)
    expect(matchesGitOpsInsightEventNamespace(['gitops-insights', 'applications', '', 'guestbook'], '')).toBe(false)
  })
})

describe('createGitOpsInsightsInvalidator', () => {
  it('never cancels an in-flight insights fetch and queues at most one trailing refresh', async () => {
    const queryClient = new QueryClient({
      defaultOptions: { queries: { retry: false, staleTime: 5000 } },
    })
    const invalidator = createGitOpsInsightsInvalidator()
    const key = ['gitops-insights', 'applications', 'argocd', 'guestbook', 'argoproj.io', []] as const

    let resolveFirst!: (val: string) => void
    let resolveSecond!: (val: string) => void
    let fetchCount = 0
    const abortedSignals: boolean[] = []

    const queryFn = vi.fn(({ signal }: { signal: AbortSignal }) => {
      fetchCount += 1
      const callNum = fetchCount
      return new Promise<string>((resolve) => {
        signal.addEventListener('abort', () => { abortedSignals.push(true) })
        if (callNum === 1) resolveFirst = resolve
        else resolveSecond = resolve
      })
    })

    const observer = new QueryObserver<string>(queryClient, { queryKey: key, queryFn, staleTime: 5000 })
    const unsub = observer.subscribe(() => {})
    await Promise.resolve()
    expect(fetchCount).toBe(1)

    // Multiple invalidations during the slow in-flight fetch must NOT abort it or start parallel fetches.
    invalidator.invalidate(queryClient)
    invalidator.invalidate(queryClient)
    invalidator.invalidate(queryClient)
    expect(fetchCount).toBe(1)
    expect(abortedSignals).toHaveLength(0)

    // Once the first fetch resolves, exactly one trailing refetch starts.
    resolveFirst('first')
    await new Promise((r) => setTimeout(r, 0))
    expect(fetchCount).toBe(2)

    resolveSecond('second')
    await new Promise((r) => setTimeout(r, 0))
    unsub()
    queryClient.clear()
  })

  it('marks matching inactive cached queries stale without fetching immediately and honors reset()', async () => {
    const queryClient = new QueryClient({
      defaultOptions: { queries: { retry: false, staleTime: 60_000 } },
    })
    const invalidator = createGitOpsInsightsInvalidator()
    const argoKey = ['gitops-insights', 'applications', 'argocd', 'guestbook', 'argoproj.io', []] as const
    const fluxKey = ['gitops-insights', 'kustomizations', 'flux-system', 'apps', 'kustomize.toolkit.fluxcd.io', []] as const

    const argoFn = vi.fn(async () => 'v1')
    const fluxFn = vi.fn(async () => 'v1')
    await queryClient.fetchQuery({ queryKey: argoKey, queryFn: argoFn, staleTime: 60_000 })
    await queryClient.fetchQuery({ queryKey: fluxKey, queryFn: fluxFn, staleTime: 60_000 })

    // Both queries are inactive and fresh.
    expect(queryClient.getQueryCache().find({ queryKey: argoKey })?.isStale()).toBe(false)
    expect(queryClient.getQueryCache().find({ queryKey: fluxKey })?.isStale()).toBe(false)

    // An Event in argocd marks the inactive argocd query stale with zero immediate refetches.
    invalidator.markInactiveStale(queryClient, (q) => matchesGitOpsInsightEventNamespace(q.queryKey, 'argocd'))
    expect(queryClient.getQueryCache().find({ queryKey: argoKey })?.isStale()).toBe(true)
    expect(queryClient.getQueryCache().find({ queryKey: fluxKey })?.isStale()).toBe(false)
    expect(argoFn).toHaveBeenCalledTimes(1)

    // reset() suppresses any trailing refresh queued before a cluster switch.
    let resolveInFlight!: (v: string) => void
    let slowCount = 0
    const slowFn = vi.fn(() => {
      slowCount += 1
      return new Promise<string>((resolve) => { resolveInFlight = resolve })
    })
    const observer = new QueryObserver<string>(queryClient, { queryKey: argoKey, queryFn: slowFn })
    const unsub = observer.subscribe(() => {})
    await Promise.resolve()
    invalidator.invalidate(queryClient)
    invalidator.reset()
    resolveInFlight('old-cluster')
    await new Promise((r) => setTimeout(r, 0))
    expect(slowCount).toBe(1)

    unsub()
    queryClient.clear()
  })

  it('re-marks inactive query stale when an unmounted in-flight fetch resolves after an Event arrived', async () => {
    const queryClient = new QueryClient({
      defaultOptions: { queries: { retry: false, staleTime: 60_000 } },
    })
    const invalidator = createGitOpsInsightsInvalidator()
    const argoKey = ['gitops-insights', 'applications', 'argocd', 'guestbook', 'argoproj.io', []] as const

    let resolveInFlight!: (v: string) => void
    const fn = vi.fn(() => new Promise<string>((resolve) => { resolveInFlight = resolve }))
    const observer = new QueryObserver<string>(queryClient, { queryKey: argoKey, queryFn: fn, staleTime: 60_000 })
    const unsub = observer.subscribe(() => {})
    await Promise.resolve()

    // Unmount while fetch is still in flight (request not aborted).
    unsub()
    expect(queryClient.getQueryCache().find({ queryKey: argoKey })?.state.fetchStatus).toBe('fetching')

    // Event arrives while query is inactive + fetching.
    invalidator.markInactiveStale(queryClient, (q) => matchesGitOpsInsightEventNamespace(q.queryKey, 'argocd'))

    // Older in-flight response settles: query must STILL be stale so quick remount refetches.
    resolveInFlight('pre-event')
    await new Promise((r) => setTimeout(r, 0))
    expect(queryClient.getQueryCache().find({ queryKey: argoKey })?.isStale()).toBe(true)
    expect(fn).toHaveBeenCalledTimes(1)

    queryClient.clear()
  })
})
