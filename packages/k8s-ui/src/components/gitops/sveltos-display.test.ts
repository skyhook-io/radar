import { describe, expect, it } from 'vitest'
import { gitOpsRouteForKind, gitOpsRouteForResource } from '../../utils/gitops-route'
import {
  SVELTOS_CAPI_GROUP,
  SVELTOS_CLUSTER_GROUP,
  SVELTOS_CONFIG_GROUP,
  SVELTOS_STATE_TONE,
  firstSveltosReasonLine,
  formatSveltosChartLabel,
  formatSveltosChartVersion,
  formatSveltosCompactTargets,
  formatSveltosDeploysSummary,
  formatSveltosSourceLabel,
  isSveltosOptimisticLockConflict,
  isSveltosProfileKind,
  parseSveltosTargetParam,
  stripSveltosPlanSummaryNotes,
  sveltosClusterConnectionStatus,
  sveltosClusterDeliverySegments,
  sveltosClusterDeliverySummary,
  sveltosClusterProfilesTooltip,
  sveltosActiveCleanupBehaviorLabel,
  sveltosCleanupBehaviorLabel,
  sveltosStopMatchingBehaviorLabel,
  sveltosSyncModeLabel,
  sveltosDeliveryCountForState,
  sveltosPauseLabel,
  sveltosProfileApiPath,
  sveltosProfileSyncDisplay,
  sveltosSyncBucket,
  sveltosTargetApiKey,
  sveltosTargetParam,
  sveltosWorstDeliveryState,
  sveltosHeaderLink,
} from './sveltos-display'

describe('sveltos-display', () => {
  it('maps target states to GitOps board sync buckets', () => {
    expect(sveltosSyncBucket('failed')).toBe('Failed')
    expect(sveltosSyncBucket('conflict')).toBe('Failed')
    expect(sveltosSyncBucket('blocked')).toBe('OutOfSync')
    expect(sveltosSyncBucket('provisioning')).toBe('Reconciling')
    expect(sveltosSyncBucket('waiting')).toBe('Reconciling')
    expect(sveltosSyncBucket('previous')).toBe('Reconciling')
    expect(sveltosSyncBucket('not-started')).toBe('Reconciling')
    expect(sveltosSyncBucket('delivered')).toBe('Synced')
    expect(sveltosSyncBucket('dry-run')).toBe('DryRun')
    expect(sveltosSyncBucket('wouldConflict')).toBe('DryRun')
    expect(sveltosSyncBucket('paused')).toBe('Paused')
    expect(sveltosSyncBucket(undefined, { paused: true })).toBe('Paused')
    expect(sveltosSyncBucket('failed', { paused: true })).toBe('Failed')
    expect(sveltosSyncBucket(undefined, { noTargets: true })).toBe('NoTargets')
    expect(sveltosSyncBucket('unknown')).toBe('Unknown')
    expect(sveltosSyncBucket(undefined)).toBe('Unknown')
  })

  it('shortens referenced ConfigMap/Secret source labels and preserves Helm URLs', () => {
    expect(formatSveltosSourceLabel({ referencedCount: 1, label: '1 referenced ConfigMap/Secret' })).toBe('1 ConfigMap/Secret')
    expect(formatSveltosSourceLabel({ referencedCount: 3, label: '3 referenced ConfigMaps/Secrets' })).toBe('3 ConfigMaps/Secrets')
    expect(formatSveltosSourceLabel({ referencedCount: 1 })).toBe('1 ConfigMap/Secret')
    expect(formatSveltosSourceLabel({ referencedCount: 2 })).toBe('2 ConfigMaps/Secrets')
    expect(formatSveltosSourceLabel({ repositoryURL: 'https://charts.example.com', label: 'https://charts.example.com' })).toBe('https://charts.example.com')
    expect(formatSveltosSourceLabel(undefined)).toBe('')
  })

  it('derives compact state badge and single-line breakdown for Sveltos profile sync cells', () => {
    expect(sveltosProfileSyncDisplay({ state: 'delivered', deliveryLabel: '2/2 delivered' }))
      .toEqual({ badgeLabel: 'Delivered', badgeSeverity: 'success', breakdown: '2/2 delivered' })
    expect(sveltosProfileSyncDisplay({ state: 'failed', deliveryLabel: '1/2 delivered · 1 failed' }))
      .toEqual({ badgeLabel: 'Failed', badgeSeverity: 'error', breakdown: '1/2 delivered · 1 failed' })
    expect(sveltosProfileSyncDisplay({ state: 'conflict', deliveryLabel: '0/1 delivered · 1 in conflict' }))
      .toEqual({ badgeLabel: 'In conflict', badgeSeverity: 'error', breakdown: '0/1 delivered · 1 in conflict' })
    expect(sveltosProfileSyncDisplay({ state: 'blocked', deliveryLabel: '1/2 delivered · 1 blocked' }))
      .toEqual({ badgeLabel: 'Blocked', badgeSeverity: 'warning', breakdown: '1/2 delivered · 1 blocked' })
    expect(sveltosProfileSyncDisplay({ state: 'dry-run', deliveryLabel: 'Dry run · nothing applied' }))
      .toEqual({ badgeLabel: 'Dry run', badgeSeverity: 'neutral', breakdown: 'Nothing applied' })
    expect(sveltosProfileSyncDisplay({ state: 'failed', deliveryLabel: 'Dry run · nothing applied · 1 needs attention' }))
      .toEqual({ badgeLabel: 'Failed', badgeSeverity: 'error', breakdown: 'Dry run · nothing applied · 1 needs attention' })
    expect(sveltosProfileSyncDisplay({ paused: true, deliveryLabel: 'Paused · targets not evaluated' }))
      .toEqual({ badgeLabel: 'Paused', badgeSeverity: 'info', breakdown: 'Targets not evaluated' })
    expect(sveltosProfileSyncDisplay({ noTargets: true, deliveryLabel: 'No matching clusters' }))
      .toEqual({ badgeLabel: 'No targets', badgeSeverity: 'neutral', breakdown: 'No matching clusters' })
    expect(sveltosProfileSyncDisplay({ state: 'failed', deliveryLabel: 'Failed' }))
      .toEqual({ badgeLabel: 'Failed', badgeSeverity: 'error', breakdown: undefined })
    expect(sveltosProfileSyncDisplay({ deliveryLabel: 'Cleaning up' }))
      .toEqual({ badgeLabel: 'Cleanup', badgeSeverity: 'warning', breakdown: undefined })
  })

  it('builds problems-first semantic delivery segments and profile-count tooltips for clusters', () => {
    expect(sveltosClusterDeliverySegments({
      counts: { total: 10, failed: 1, conflict: 1, blocked: 1, waiting: 1, dryRun: 2, delivered: 4 },
    })).toEqual([
      { state: 'failed', count: 1, text: '1 failed', severity: 'error' },
      { state: 'conflict', count: 1, text: '1 in conflict', severity: 'error' },
      { state: 'blocked', count: 1, text: '1 blocked', severity: 'warning' },
      { state: 'waiting', count: 1, text: '1 waiting for rollout', severity: 'info' },
      { state: 'dry-run', count: 2, text: '2 dry run', severity: 'neutral' },
      { state: 'delivered', count: 4, text: '4 delivered', severity: 'success' },
    ])

    expect(sveltosClusterDeliverySegments({
      partial: true,
      counts: { total: 3, failed: 2, unknown: 1 },
    })).toEqual([
      { state: 'failed', count: 2, text: '≥2 failed', severity: 'error' },
      { state: 'unknown', count: 1, text: '1 unknown', severity: 'neutral' },
    ])

    expect(sveltosClusterProfilesTooltip({ profileCount: 12, unevaluatedProfiles: 1 })).toBe(
      "1 paused profile's targets were not evaluated — actual count may be higher.",
    )
    expect(sveltosClusterProfilesTooltip({ profileCount: 0, unevaluatedProfiles: 2 })).toBe(
      "2 paused profiles' targets were not evaluated — targeting could not be fully determined.",
    )
    expect(sveltosClusterProfilesTooltip({ profileCount: 4, profilesPartial: true, unevaluatedProfiles: 1 })).toBe(
      "1 paused profile's targets were not evaluated; Radar couldn't read all ClusterProfiles or Profiles — actual count may be higher.",
    )
    expect(sveltosClusterProfilesTooltip({ profileCount: 4 })).toBeUndefined()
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
    expect(sveltosSyncModeLabel('ContinuousWithDriftDetection')).toBe('Continuous, with drift detection')
    expect(sveltosSyncModeLabel('DryRun')).toBe('Dry run')
    expect(sveltosSyncModeLabel('OneTime')).toBe('One-time')
    expect(sveltosSyncModeLabel('Continuous')).toBe('Continuous')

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

  it('truncates firstSveltosReasonLine to maxLength with an ellipsis and replaces templated chart versions', () => {
    const multiLineLong = `${'health check canary-ready failed: '.repeat(6)}\nsecond detail line`
    const truncated = firstSveltosReasonLine(multiLineLong, 140)!
    expect(truncated.length).toBeLessThanOrEqual(140)
    expect(truncated.endsWith('…')).toBe(true)
    expect(truncated).not.toContain('\n')
    expect(truncated).not.toContain('second detail line')
    expect(firstSveltosReasonLine('short cause\nsecond line', 140)).toBe('short cause')

    const tpl = '{{ if eq .Cluster.metadata.labels.env "prod" }}6.17.0{{ else }}6.16.0{{ end }}'
    expect(formatSveltosChartVersion(tpl)).toBe('version set per cluster')
    expect(formatSveltosChartVersion('6.17.0')).toBe('6.17.0')
    expect(formatSveltosChartVersion(undefined)).toBeUndefined()
    expect(formatSveltosChartLabel({ repositoryName: 'podinfo', chartName: 'podinfo', chartVersion: tpl })).toBe(
      'podinfo/podinfo (version set per cluster)',
    )
    expect(formatSveltosDeploysSummary({
      helmCharts: [{ repositoryName: 'podinfo', chartName: 'podinfo', chartVersion: tpl }],
    })).toBe('chart podinfo/podinfo (version set per cluster)')
  })

  it('treats ready=true with healthy connection as Connected even when an older failureMessage is present', () => {
    expect(sveltosClusterConnectionStatus({
      ready: true,
      disconnected: false,
      connectionStatus: 'Healthy',
      failureMessage: 'Previous timeout',
    })).toEqual({ label: 'Connected', severity: 'success', level: 'healthy', known: true })

    expect(sveltosClusterConnectionStatus({
      ready: false,
      disconnected: true,
      connectionStatus: 'Down',
      failureMessage: 'API unreachable',
    })).toEqual({ label: 'Disconnected', severity: 'error', level: 'unhealthy', known: true })

    expect(sveltosClusterConnectionStatus({
      ready: false,
      disconnected: true,
      connectionStatus: 'Healthy',
      failureMessage: 'Waiting for readiness',
    })).toEqual({ label: 'Not ready', severity: 'error', level: 'unhealthy', known: true })
  })
})

describe('sveltosHeaderLink', () => {
  const owner = [{ apiVersion: 'config.projectsveltos.io/v1beta1', kind: 'ClusterProfile', name: 'podinfo' }]

  it('opens the managed cluster from a SveltosCluster or ClusterConfiguration', () => {
    expect(sveltosHeaderLink({
      apiVersion: 'lib.projectsveltos.io/v1beta1', kind: 'SveltosCluster', metadata: { namespace: 'fleet', name: 'spoke-b' },
    })).toEqual({ path: '/gitops/detail/sveltosclusters/fleet/spoke-b?apiGroup=lib.projectsveltos.io', label: 'Open managed cluster' })
    expect(sveltosHeaderLink({
      apiVersion: 'config.projectsveltos.io/v1beta1', kind: 'ClusterConfiguration',
      metadata: { namespace: 'fleet', name: 'sveltos--spoke-b', labels: { 'projectsveltos.io/cluster-name': 'spoke-b', 'projectsveltos.io/cluster-type': 'Sveltos' } },
    })?.path).toBe('/gitops/detail/sveltosclusters/fleet/spoke-b?apiGroup=lib.projectsveltos.io')
  })

  it('opens the owning profile pinned to the cluster from a ClusterSummary or ClusterReport', () => {
    const spec = { clusterNamespace: 'fleet', clusterName: 'spoke-b', clusterType: 'Sveltos' }
    const summary = sveltosHeaderLink({
      apiVersion: 'config.projectsveltos.io/v1beta1', kind: 'ClusterSummary',
      metadata: { namespace: 'fleet', name: 'podinfo-sveltos-spoke-b', ownerReferences: owner }, spec,
    })
    expect(summary?.label).toBe('Open profile on this cluster')
    expect(summary?.path).toContain('/gitops/detail/clusterprofiles/_/podinfo?')
    expect(summary?.path).toContain('target=')
    expect(sveltosHeaderLink({
      apiVersion: 'config.projectsveltos.io/v1beta1', kind: 'ClusterReport',
      metadata: { namespace: 'fleet', name: 'r', ownerReferences: owner }, spec,
    })?.label).toBe('Open plan on this cluster')
  })

  it('links only dry-run profiles, and nothing for unrelated kinds', () => {
    expect(sveltosHeaderLink({ apiVersion: 'config.projectsveltos.io/v1beta1', kind: 'ClusterProfile', metadata: { name: 'p' }, spec: { syncMode: 'Continuous' } })).toBeNull()
    expect(sveltosHeaderLink({ apiVersion: 'config.projectsveltos.io/v1beta1', kind: 'ClusterProfile', metadata: { name: 'p' }, spec: { syncMode: 'DryRun' } })?.label).toBe('Open dry-run plan')
    expect(sveltosHeaderLink({ apiVersion: 'cluster.x-k8s.io/v1beta1', kind: 'Cluster', metadata: { namespace: 'a', name: 'b' } })).toBeNull()
    expect(sveltosHeaderLink({ apiVersion: 'v1', kind: 'Service', metadata: { namespace: 'a', name: 'b' } })).toBeNull()
  })
})

describe('sveltosClusterDeliverySummary', () => {
  it('excludes dry runs from delivered denominator and preserves honesty on partial coverage', () => {
    expect(
      sveltosClusterDeliverySummary({
        counts: { total: 10, failed: 1, blocked: 1, waiting: 1, dryRun: 3, delivered: 4 },
      }),
    ).toEqual({
      worstState: 'failed',
      value: '4 of 7 delivered',
      subtitle: 'Not counted: 3 dry run',
    })

    expect(
      sveltosClusterDeliverySummary({
        counts: { total: 10, failed: 1, blocked: 1, waiting: 1, dryRun: 2, wouldConflict: 1, delivered: 4 },
      }),
    ).toEqual({
      worstState: 'failed',
      value: '4 of 7 delivered',
      subtitle: 'Not counted: 3 dry run (1 would conflict)',
    })

    expect(
      sveltosClusterDeliverySummary({
        counts: { total: 2, dryRun: 2 },
      }),
    ).toEqual({
      worstState: 'dry-run',
      value: '2 dry run',
      subtitle: 'Nothing applied',
    })

    expect(
      sveltosClusterDeliverySummary({
        counts: { total: 2, failed: 1, blocked: 1 },
        incomplete: true,
        profilesPartial: true,
      }),
    ).toEqual({
      worstState: 'failed',
      value: 'Delivery unknown',
      subtitle: 'Partial coverage',
    })

    expect(
      sveltosClusterDeliverySummary({
        counts: { total: 5, delivered: 3, failed: 2 },
        incomplete: true,
        profilesPartial: true,
      }),
    ).toEqual({
      worstState: 'failed',
      value: '≥3 of ≥5 delivered',
      subtitle: 'Partial coverage',
    })

    expect(
      sveltosClusterDeliverySummary({
        counts: { total: 5, delivered: 3, unknown: 2 },
        incomplete: true,
        profilesPartial: false,
      }),
    ).toEqual({
      worstState: 'unknown',
      value: '≥3 of 5 delivered',
      subtitle: '2 profiles unreadable',
    })
  })

  it('uses info (blue) for waiting for rollout and keeps badge and dot tones aligned across all states', () => {
    expect(SVELTOS_STATE_TONE.waiting).toEqual({ badge: 'info', dot: 'neutral' })
    const expectedDotByBadge: Record<string, string> = {
      error: 'unhealthy',
      warning: 'degraded',
      info: 'neutral',
      neutral: 'unknown',
      success: 'healthy',
    }
    for (const [state, tone] of Object.entries(SVELTOS_STATE_TONE)) {
      expect(tone.dot, `dot tone for ${state} should match badge severity ${tone.badge}`).toBe(expectedDotByBadge[tone.badge])
    }
  })

  it('formats stopMatchingBehavior and cleanup behavior copy honestly for observed policy, absence, and dry-run', () => {
    expect(sveltosStopMatchingBehaviorLabel(undefined)).toBe('Remove deployed objects (default)')
    expect(sveltosStopMatchingBehaviorLabel('')).toBe('Remove deployed objects (default)')
    expect(sveltosStopMatchingBehaviorLabel('WithdrawPolicies')).toBe('Remove deployed objects (default)')
    expect(sveltosStopMatchingBehaviorLabel('LeavePolicies')).toBe('Leave deployed objects in place')

    expect(sveltosCleanupBehaviorLabel(undefined)).toBeUndefined()
    expect(sveltosCleanupBehaviorLabel('')).toBeUndefined()
    expect(sveltosCleanupBehaviorLabel('WithdrawPolicies')).toBe('Removing what this profile deployed')
    expect(sveltosCleanupBehaviorLabel('LeavePolicies')).toBe('Leaving deployed objects in place (LeavePolicies)')

    expect(sveltosActiveCleanupBehaviorLabel({ state: 'cleanup', cleaning: true, stopMatchingBehavior: 'WithdrawPolicies' }))
      .toBe('Removing what this profile deployed')
    expect(sveltosActiveCleanupBehaviorLabel({ state: 'cleanup', cleaning: true, stopMatchingBehavior: 'LeavePolicies' }))
      .toBe('Leaving deployed objects in place (LeavePolicies)')
    expect(sveltosActiveCleanupBehaviorLabel({ state: 'cleanup', cleaning: true }))
      .toBeUndefined()
    expect(sveltosActiveCleanupBehaviorLabel({ state: 'dry-run', cleaning: false, stopMatchingBehavior: 'WithdrawPolicies' }))
      .toBeUndefined()
    expect(sveltosActiveCleanupBehaviorLabel({ state: 'wouldConflict', cleaning: false, stopMatchingBehavior: 'WithdrawPolicies' }))
      .toBeUndefined()
    expect(sveltosActiveCleanupBehaviorLabel({ state: 'delivered', cleaning: false, stopMatchingBehavior: 'WithdrawPolicies' }))
      .toBeUndefined()
    expect(sveltosActiveCleanupBehaviorLabel({ state: 'failed', cleaning: true, stopMatchingBehavior: 'WithdrawPolicies' }))
      .toBe('Removing what this profile deployed')
  })
})
