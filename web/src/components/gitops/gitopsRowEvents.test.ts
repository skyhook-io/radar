import { describe, expect, it } from 'vitest'
import { isGitOpsCountGroup } from '@skyhook-io/k8s-ui'
import {
  changesGitOpsRow,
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
