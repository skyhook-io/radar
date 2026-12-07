import { describe, expect, it } from 'vitest'
import { gitOpsRouteForKind, gitOpsRouteForResource } from '../../utils/gitops-route'
import {
  SVELTOS_CAPI_GROUP,
  SVELTOS_CLUSTER_GROUP,
  SVELTOS_CONFIG_GROUP,
  formatSveltosCompactTargets,
  formatSveltosDeploysSummary,
  humanizeSveltosSyncMode,
  isSveltosOptimisticLockConflict,
  isSveltosProfileKind,
  parseSveltosTargetParam,
  stripSveltosPlanSummaryNotes,
  sveltosDeliveryCountForState,
  sveltosPauseLabel,
  sveltosProfileApiPath,
  sveltosSyncBucket,
  sveltosTargetApiKey,
  sveltosTargetParam,
  sveltosWorstDeliveryState,
} from './sveltos-display'

describe('sveltos-display', () => {
  it('maps target states to GitOps board sync buckets', () => {
    expect(sveltosSyncBucket('failed')).toBe('OutOfSync')
    expect(sveltosSyncBucket('conflict')).toBe('OutOfSync')
    expect(sveltosSyncBucket('blocked')).toBe('OutOfSync')
    expect(sveltosSyncBucket('provisioning')).toBe('Reconciling')
    expect(sveltosSyncBucket('waiting')).toBe('Reconciling')
    expect(sveltosSyncBucket('previous')).toBe('Reconciling')
    expect(sveltosSyncBucket('not-started')).toBe('Reconciling')
    expect(sveltosSyncBucket('delivered')).toBe('Synced')
    expect(sveltosSyncBucket('dry-run')).toBe('DryRun')
    expect(sveltosSyncBucket('wouldConflict')).toBe('DryRun')
    expect(sveltosSyncBucket('paused')).toBe('Unknown')
    expect(sveltosSyncBucket('unknown')).toBe('Unknown')
    expect(sveltosSyncBucket(undefined)).toBe('Unknown')
  })

  it('formats and parses both browser URL and server API target params', () => {
    const sveltosRef = { group: SVELTOS_CLUSTER_GROUP, kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-a' }
    const capiRef = { group: SVELTOS_CAPI_GROUP, kind: 'Cluster', namespace: 'fleet', name: 'prod' }

    expect(sveltosTargetParam(sveltosRef)).toBe('fleet/spoke-a')
    expect(sveltosTargetParam(capiRef)).toBe('capi:fleet/prod')
    expect(sveltosTargetApiKey(sveltosRef)).toBe('sveltos/fleet/spoke-a')
    expect(sveltosTargetApiKey(capiRef)).toBe('capi/fleet/prod')

    expect(parseSveltosTargetParam('fleet/spoke-a')).toEqual({
      type: 'sveltos',
      group: SVELTOS_CLUSTER_GROUP,
      kind: 'SveltosCluster',
      namespace: 'fleet',
      name: 'spoke-a',
      param: 'fleet/spoke-a',
      apiKey: 'sveltos/fleet/spoke-a',
    })
    expect(parseSveltosTargetParam('sveltos/fleet/spoke-a')?.apiKey).toBe('sveltos/fleet/spoke-a')
    expect(parseSveltosTargetParam('capi:fleet/prod')).toEqual({
      type: 'capi',
      group: SVELTOS_CAPI_GROUP,
      kind: 'Cluster',
      namespace: 'fleet',
      name: 'prod',
      param: 'capi:fleet/prod',
      apiKey: 'capi/fleet/prod',
    })
    expect(parseSveltosTargetParam('capi/fleet/prod')?.param).toBe('capi:fleet/prod')
    expect(parseSveltosTargetParam('invalid')).toBeUndefined()
    expect(parseSveltosTargetParam('other/fleet/prod')).toBeUndefined()
    expect(parseSveltosTargetParam('UPPER/spoke-a')).toBeUndefined()
  })

  it('builds profile detail API paths with _ for cluster-scoped profiles', () => {
    expect(sveltosProfileApiPath('clusterprofiles', '', 'podinfo')).toBe('/sveltos/profiles/clusterprofiles/_/podinfo')
    expect(sveltosProfileApiPath('ClusterProfile', '', 'podinfo')).toBe('/sveltos/profiles/clusterprofiles/_/podinfo')
    expect(sveltosProfileApiPath('profiles', 'fleet', 'team-a')).toBe('/sveltos/profiles/profiles/fleet/team-a')
    expect(sveltosProfileApiPath('Profile', 'fleet', 'team-a')).toBe('/sveltos/profiles/profiles/fleet/team-a')
  })

  it('reads per-state counts and pause labels from derived wire fields', () => {
    expect(sveltosDeliveryCountForState({ total: 5, failed: 1, notStarted: 2, dryRun: 1, delivered: 1 }, 'not-started')).toBe(2)
    expect(sveltosDeliveryCountForState({ total: 5, dryRun: 1 }, 'dry-run')).toBe(1)
    expect(sveltosPauseLabel('paused')).toBe('Paused')
    expect(sveltosPauseLabel('suspended')).toBe('Suspended')
    expect(sveltosPauseLabel('suspended', 'Suspended')).toBe('Suspended')
    expect(sveltosPauseLabel('pause-requested')).toBe('Pause requested')
    expect(sveltosPauseLabel('resume-requested')).toBe('Resume requested')
    expect(sveltosPauseLabel('active')).toBeUndefined()
    expect(sveltosPauseLabel('paused', 'Custom controller label')).toBe('Custom controller label')
  })

  it('routes profiles to GitOps only for the config.projectsveltos.io group', () => {
    expect(isSveltosProfileKind('clusterprofiles', SVELTOS_CONFIG_GROUP)).toBe(true)
    expect(isSveltosProfileKind('profiles', SVELTOS_CONFIG_GROUP)).toBe(true)
    expect(isSveltosProfileKind('profiles', 'other.example.io')).toBe(false)
    expect(gitOpsRouteForResource({
      apiVersion: `${SVELTOS_CONFIG_GROUP}/v1beta1`,
      kind: 'ClusterProfile',
      metadata: { name: 'podinfo' },
    })).toBe('/gitops/detail/clusterprofiles/_/podinfo?apiGroup=config.projectsveltos.io')
    expect(gitOpsRouteForKind('Profile', 'fleet', 'team-a', SVELTOS_CONFIG_GROUP)).toBe(
      '/gitops/detail/profiles/fleet/team-a?apiGroup=config.projectsveltos.io',
    )
    expect(gitOpsRouteForKind('Profile', 'fleet', 'team-a', 'other.example.io')).toBeNull()
  })

  it('humanizes sync modes, detects optimistic-lock conflicts, and summarizes payloads/targets/plans', () => {
    expect(humanizeSveltosSyncMode('ContinuousWithDriftDetection')).toBe('Continuous, with drift detection')
    expect(humanizeSveltosSyncMode('DryRun')).toBe('Dry run')
    expect(humanizeSveltosSyncMode('OneTime')).toBe('One-time')
    expect(humanizeSveltosSyncMode('Continuous')).toBe('Continuous')

    expect(isSveltosOptimisticLockConflict(
      'Operation cannot be fulfilled on clustersummaries.config.projectsveltos.io "x": the object has been modified; please apply your changes to the latest version and try again',
    )).toBe(true)
    expect(isSveltosOptimisticLockConflict('namespace "foo" not found')).toBe(false)

    expect(formatSveltosDeploysSummary({
      helmCharts: [{ repositoryName: 'podinfo', chartName: 'podinfo', chartVersion: '99.0.0' }],
    })).toBe('chart podinfo/podinfo 99.0.0')
    expect(formatSveltosDeploysSummary({
      policyRefs: [{ kind: 'ConfigMap', name: 'a' }, { kind: 'Secret', name: 'b' }],
    })).toBe('2 ConfigMap/Secret refs')
    expect(formatSveltosDeploysSummary({
      kustomizationRefs: [{ kind: 'GitRepository', name: 'repo' }],
    })).toBe('1 Kustomize source')

    expect(formatSveltosCompactTargets({
      clusterSelector: { matchLabels: { env: 'demo', tier: '1', extra: 'x' } },
      setRefs: ['tier-1'],
    })).toBe('env=demo, tier=1 +1 · Set: tier-1')

    expect(sveltosWorstDeliveryState({ total: 5, failed: 1, delivered: 4 })).toEqual({ state: 'failed', count: 1 })
    expect(stripSveltosPlanSummaryNotes('2 updates · Plan may predate the latest profile change')).toEqual({
      summary: '2 updates',
      hadPredateNote: true,
      hadPreviousNote: false,
      hadPartialNote: false,
    })
  })
})
