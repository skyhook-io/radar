import { describe, expect, it } from 'vitest'
import { isGitOpsCountGroup, type K8sEvent } from '@skyhook-io/k8s-ui'
import { changesGitOpsRow, changesSveltosClusterDetail, changesSveltosDelivery, gitopsTableChange, isCAPIClusterEvent } from './gitopsRowEvents'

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

    expect(changesSveltosClusterDetail('Cluster', 'cluster.x-k8s.io', 'add')).toBe(true)
    expect(changesSveltosClusterDetail('Cluster', 'cluster.x-k8s.io', 'delete')).toBe(true)
    expect(changesSveltosClusterDetail('Cluster', 'cluster.x-k8s.io', 'update', true)).toBe(true)
    expect(changesSveltosClusterDetail('Cluster', 'cluster.x-k8s.io', 'update', false)).toBe(false)
    expect(changesSveltosClusterDetail('Cluster', 'postgresql.cnpg.io', 'add')).toBe(false)
    expect(changesSveltosClusterDetail('SveltosCluster', 'lib.projectsveltos.io', 'update')).toBe(true)

    expect(gitopsTableChange('ClusterProfile', 'config.projectsveltos.io', 'add')).toEqual({ rows: false, sveltos: true, sveltosCluster: true, counts: true })
    expect(gitopsTableChange('Profile', 'config.projectsveltos.io', 'delete')).toEqual({ rows: false, sveltos: true, sveltosCluster: true, counts: true })
    expect(gitopsTableChange('ClusterSummary', 'config.projectsveltos.io', 'delete')).toEqual({ rows: false, sveltos: true, sveltosCluster: true, counts: false })
    expect(gitopsTableChange('SveltosCluster', 'lib.projectsveltos.io', 'update')).toEqual({ rows: false, sveltos: true, sveltosCluster: true, counts: false })
    expect(gitopsTableChange('Cluster', 'cluster.x-k8s.io', 'add')).toEqual({ rows: false, sveltos: false, sveltosCluster: true, counts: false })
    expect(gitopsTableChange('Cluster', 'cluster.x-k8s.io', 'delete')).toEqual({ rows: false, sveltos: false, sveltosCluster: true, counts: false })
    expect(gitopsTableChange('Cluster', 'cluster.x-k8s.io', 'update', true)).toEqual({ rows: false, sveltos: false, sveltosCluster: true, counts: false })
    expect(gitopsTableChange('Cluster', 'postgresql.cnpg.io', 'update', true)).toEqual({ rows: false, sveltos: false, sveltosCluster: false, counts: false })
    expect(gitopsTableChange('SveltosCluster', 'other.example', 'update')).toEqual({ rows: false, sveltos: false, sveltosCluster: false, counts: false })
    expect(gitopsTableChange('Profile', 'another.example', 'add')).toEqual({ rows: false, sveltos: false, sveltosCluster: false, counts: false })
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
    expect(gitopsTableChange('Application', 'argoproj.io', 'update')).toEqual({ rows: true, sveltos: false, sveltosCluster: false, counts: false })
    expect(gitopsTableChange('Application', 'argoproj.io', 'add')).toEqual({ rows: true, sveltos: false, sveltosCluster: false, counts: true })
    expect(gitopsTableChange('Alert', 'notification.toolkit.fluxcd.io', 'delete')).toEqual({ rows: false, sveltos: false, sveltosCluster: false, counts: true })
    expect(gitopsTableChange('Alert', 'notification.toolkit.fluxcd.io', 'update')).toEqual({ rows: false, sveltos: false, sveltosCluster: false, counts: false })
    expect(gitopsTableChange('Deployment', 'apps', 'add')).toEqual({ rows: false, sveltos: false, sveltosCluster: false, counts: false })
  })
})
