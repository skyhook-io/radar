import { describe, expect, it } from 'vitest'
import type { ResourceCoverage } from '../../types/resource-coverage'
import fixture from './fixtures/sveltos-v1.18-eks.json'
import { indexSveltosSummaries, sveltosClusterRef, sveltosTargetReason, type SveltosCluster, type SveltosClusterSummary, type SveltosProfile } from './sveltos'
import {
  buildSveltosClusterRows, readSveltosAppliedGroups, sveltosClusterConfigurationName, sveltosClusterConnection,
  sveltosClusterReadGaps, sveltosProfilesForCluster, type SveltosClusterConfiguration,
} from './sveltos-clusters'

const clusters = fixture.clusters as SveltosCluster[]
const profiles = [...fixture.profiles, ...fixture.namespacedProfiles] as SveltosProfile[]
const summaries = indexSveltosSummaries(fixture.summaries as unknown as SveltosClusterSummary[])
const allNamespaces: ResourceCoverage = {
  status: 'complete', scope: { type: 'all_namespaces' }, read: { type: 'all_namespaces' }, gaps: [],
}
const coverage = {
  clusterProfiles: { status: 'complete', scope: { type: 'cluster' }, read: { type: 'cluster' }, gaps: [] } satisfies ResourceCoverage,
  profiles: allNamespaces,
  summaries: allNamespaces,
}

describe('Sveltos managed clusters', () => {
  it('inverts profile delivery on the live EKS fleet', () => {
    const rows = buildSveltosClusterRows(clusters, profiles, summaries, coverage)
    expect(rows.map(row => row.ref.name)).toEqual(['spoke-a', 'spoke-b'])
    const [a, b] = rows
    for (const row of rows) {
      expect(sveltosClusterConnection(row.registration)).toMatchObject({ disconnected: false, ready: true })
      expect(row.registration?.status?.connectionStatus).toBe('Healthy')
      expect(row.profileCount).toBeGreaterThan(0)
      expect(row.profilesIncomplete).toBe(false)
      expect(row.hasDeliveryProblem).toBe(true)
    }
    expect(a.deliveryLabel).toMatch(/^2 failed · 1 in conflict/)
    expect(b.deliveryLabel).toMatch(/^1 failed · 1 blocked/)
    const targeting = (row: typeof a) => sveltosProfilesForCluster(row.ref, profiles, summaries, coverage.summaries)
    const spokeA = targeting(a)
    expect(spokeA.slice(0, 3).map(row => [row.profile.metadata.name, row.delivery.state])).toEqual([
      ['canary-config', 'failed'], ['tier1-observability', 'failed'], ['podinfo-rival', 'conflict'],
    ])
    expect(sveltosTargetReason(spokeA[0].delivery)).toContain("health check 'canary-ready'")
    expect(sveltosTargetReason(spokeA[2].delivery)).toContain('ClusterSummary podinfo-sveltos-spoke-a managing it')
    const spokeB = targeting(b)
    expect(spokeB.slice(0, 2).map(row => [row.profile.metadata.name, row.delivery.state])).toEqual([
      ['podinfo', 'failed'], ['podinfo-monitoring', 'blocked'],
    ])
    expect(sveltosTargetReason(spokeB[0].delivery)).toContain('99.0.0')
    expect(sveltosTargetReason(spokeB[1].delivery)).toContain('podinfo is a dependency')
  })

  it('keeps inventory and delivery bounds tied to the namespace that was read', () => {
    const partial: ResourceCoverage = {
      status: 'partial',
      scope: { type: 'namespaces', namespaces: { count: 2, names: ['fleet', 'unread'] } },
      read: { type: 'namespaces', namespaces: { count: 1, names: ['fleet'] } },
      gaps: [{ code: 'user_forbidden', namespaces: { count: 1, names: ['unread'] } }],
    }
    expect(sveltosClusterReadGaps({ ...coverage, profiles: partial, summaries: partial }, 'fleet'))
      .toEqual({ clusterProfiles: false, profiles: false, summaries: false })
    const unread = { ...clusters[0], metadata: { name: 'unknown', namespace: 'unread' } }
    const target = sveltosClusterRef('SveltosCluster', 'unread', 'unknown')
    const [row] = buildSveltosClusterRows([unread], [], summaries, { ...coverage, profiles: partial, summaries: partial })
    expect(row).toMatchObject({ profileCount: 0, profilesIncomplete: true, deliveryLabel: 'Unknown' })
    const matches = { ...profiles[0], status: { matchingClusters: [target] } }
    const [known] = buildSveltosClusterRows([unread], [matches], summaries, { ...coverage, profiles: partial, summaries: partial })
    expect(known).toMatchObject({ profileCount: 1, profilesIncomplete: true, deliveryLabel: '1 unknown' })
    const [knownDelivery] = buildSveltosClusterRows([clusters[0]], profiles, summaries, { ...coverage, clusterProfiles: { status: 'unknown' } })
    expect(knownDelivery.deliveryLabel).toMatch(/^≥2 failed · ≥1 in conflict/)
  })

  it('keeps colliding CAPI and Sveltos targets separate and sorts a disconnected cluster first', () => {
    const capi = sveltosClusterRef('Cluster', 'fleet', 'spoke-a')
    const [spokeA, spokeB] = clusters
    const broken = { ...spokeB, status: { ...spokeB.status, ready: false, connectionStatus: 'Down', failureMessage: 'API unreachable' } }
    const capiProfile = { ...profiles[0], status: { matchingClusters: [capi] } }
    const rows = buildSveltosClusterRows([spokeA, broken], [capiProfile], summaries, coverage)
    expect(rows.map(row => [row.ref.kind, row.ref.name, row.profileCount])).toEqual([
      ['SveltosCluster', 'spoke-b', 0], ['Cluster', 'spoke-a', 1], ['SveltosCluster', 'spoke-a', 0],
    ])
    expect(sveltosClusterConnection(rows[0].registration)).toEqual({ disconnected: true, ready: false, readiness: false, reason: 'API unreachable' })
    expect(rows[1].registration).toBeUndefined()
    expect(sveltosClusterConnection(rows[1].registration)).toMatchObject({ disconnected: false, ready: false })
    expect(sveltosClusterConfigurationName(capi)).toBe('capi--spoke-a')
    expect(sveltosClusterConnection({ ...spokeA, status: { failureMessage: 'Kubeconfig missing' } }))
      .toEqual({ disconnected: true, ready: false, readiness: false, reason: 'Kubeconfig missing' })
  })

  it('keeps readable profile targets without a registration and preserves the registration where readable', () => {
    const [registration] = clusters
    const missing = sveltosClusterRef('SveltosCluster', 'unread', 'missing')
    const profile = { ...profiles[0], status: { matchingClusters: [
      sveltosClusterRef('SveltosCluster', registration.metadata.namespace!, registration.metadata.name), missing,
    ] } }
    const rows = buildSveltosClusterRows([registration], [profile], indexSveltosSummaries([]), coverage)
    expect(rows.find(row => row.ref.name === 'missing')).toMatchObject({ ref: missing, profileCount: 1 })
    expect(rows.find(row => row.ref.name === 'missing')?.registration).toBeUndefined()
    expect(rows.find(row => row.ref.name === registration.metadata.name)?.registration).toBe(registration)
  })

  it('shows no delivery when complete profile reads prove zero targets despite missing summaries', () => {
    const [row] = buildSveltosClusterRows([clusters[0]], [], summaries, { ...coverage, summaries: { status: 'unknown' } })
    expect(row).toMatchObject({ profileCount: 0, profilesIncomplete: false, deliveryLabel: '—' })
  })

  it('preserves the controller reason even when the registration is connected', () => {
    const registration = { ...clusters[0], status: { ready: true, connectionStatus: 'Healthy', failureMessage: 'Previous timeout' } }
    expect(sveltosClusterConnection(registration)).toMatchObject({ ready: true, disconnected: false, reason: 'Previous timeout' })
  })

  it('reads applied objects and Helm charts from the capitalized Features field', () => {
    for (const row of clusters) {
      const name = sveltosClusterConfigurationName(sveltosClusterRef('SveltosCluster', row.metadata.namespace!, row.metadata.name))
      const configuration = fixture.configurations.find(item => item.metadata.name === name) as SveltosClusterConfiguration
      expect(configuration.metadata.namespace).toBe('fleet')
      const applied = readSveltosAppliedGroups(configuration)
      expect(applied.find(group => group.name === 'team-a')).toMatchObject({
        kind: 'Profile', namespace: 'fleet', resources: [{ kind: 'ConfigMap', namespace: 'default', name: 'team-a-settings' }],
      })
      if (row.metadata.name === 'spoke-a') {
        expect(applied.find(group => group.name === 'podinfo')).toMatchObject({
          kind: 'ClusterProfile', namespace: '', charts: [{
            namespace: 'podinfo', releaseName: 'podinfo', chartVersion: '6.17.0', repoURL: 'https://stefanprodan.github.io/podinfo',
          }],
        })
      }
    }
  })
})
