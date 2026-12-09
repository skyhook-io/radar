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
  isSveltosProfileKind,
  parseSveltosTargetParam,
  sveltosClusterConnectionStatus,
  sveltosClusterDeliverySegments,
  sveltosClusterProfilesTooltip,
  sveltosActiveCleanupBehaviorLabel,
  sveltosCleanupBehaviorLabel,
  sveltosStopMatchingBehaviorLabel,
  sveltosSyncModeLabel,
  sveltosDeliveryCountForState,
  sveltosOverviewToGitOpsRow,
  sveltosPauseLabel,
  sveltosProfileApiPath,
  sveltosRollupSyncBucket,
  sveltosTargetApiKey,
  sveltosTargetParam,
  sveltosHeaderLink,
  type SveltosProfileOverview,
} from './sveltos-display'

describe('sveltos-display', () => {
  it('maps Go DeliveryRollup buckets to GitOps board sync facets (including wouldConflict as Warning)', () => {
    expect(sveltosRollupSyncBucket('failed')).toBe('Failed')
    expect(sveltosRollupSyncBucket('warning')).toBe('Warning')
    expect(sveltosRollupSyncBucket('progressing')).toBe('Reconciling')
    expect(sveltosRollupSyncBucket('delivered')).toBe('Synced')
    expect(sveltosRollupSyncBucket('dryRun')).toBe('DryRun')
    expect(sveltosRollupSyncBucket('paused')).toBe('Paused')
    expect(sveltosRollupSyncBucket('noTargets')).toBe('NoTargets')
    expect(sveltosRollupSyncBucket('unknown')).toBe('Unknown')

    const makeOverview = (overrides: Partial<SveltosProfileOverview>): SveltosProfileOverview => ({
      kind: 'ClusterProfile',
      namespace: '',
      name: 'platform',
      uid: 'uid-1',
      syncMode: 'Continuous',
      paused: false,
      pauseAnnotationPresent: false,
      pauseState: 'active',
      source: { referencedCount: 1, label: '1 Helm chart' },
      delivery: {
        scope: 'all',
        bucket: 'delivered',
        state: 'delivered',
        urgency: 'ok',
        badgeLabel: 'Delivered',
        badgeSeverity: 'success',
        certainty: 'exact',
        coverageStatus: 'complete',
        counts: { total: 1, delivered: 1 },
      },
      ...overrides,
    })

    // wouldConflict sits in the Warning facet, not DryRun.
    const wouldConflictRow = sveltosOverviewToGitOpsRow(makeOverview({
      syncMode: 'DryRun',
      delivery: {
        scope: 'all',
        bucket: 'warning',
        state: 'wouldConflict',
        urgency: 'warning',
        badgeLabel: 'Would conflict',
        badgeSeverity: 'warning',
        certainty: 'exact',
        coverageStatus: 'complete',
        counts: { total: 1, wouldConflict: 1 },
        warnings: ['would_conflict'],
      },
    }))
    expect(wouldConflictRow.delivery?.syncFacet).toBe('Warning')

    // A paused profile with failed targets stays in Failed.
    const pausedFailedRow = sveltosOverviewToGitOpsRow(makeOverview({
      paused: true,
      pauseAnnotationPresent: true,
      pauseState: 'paused',
      delivery: {
        scope: 'all',
        bucket: 'failed',
        state: 'failed',
        urgency: 'critical',
        badgeLabel: 'Failed',
        badgeSeverity: 'error',
        certainty: 'exact',
        coverageStatus: 'complete',
        counts: { total: 1, failed: 1 },
      },
    }))
    expect(pausedFailedRow.delivery?.syncFacet).toBe('Failed')
    expect(pausedFailedRow.pauseIntent).toBe(true)

    const pausedCleanRow = sveltosOverviewToGitOpsRow(makeOverview({
      paused: true,
      pauseAnnotationPresent: true,
      pauseState: 'paused',
      delivery: {
        scope: 'all',
        bucket: 'paused',
        state: 'paused',
        urgency: 'info',
        badgeLabel: 'Paused',
        badgeSeverity: 'info',
        certainty: 'exact',
        coverageStatus: 'complete',
        counts: { total: 1, paused: 1 },
      },
    }))
    expect(pausedCleanRow.delivery?.syncFacet).toBe('Paused')

    const noTargetsRow = sveltosOverviewToGitOpsRow(makeOverview({
      delivery: {
        scope: 'all',
        bucket: 'noTargets',
        urgency: 'ok',
        badgeLabel: 'No targets',
        badgeSeverity: 'neutral',
        certainty: 'exact',
        coverageStatus: 'complete',
        counts: { total: 0 },
      },
    }))
    expect(noTargetsRow.delivery?.syncFacet).toBe('NoTargets')
  })

  it('builds problems-first semantic delivery segments and profile-count tooltips for clusters', () => {
    expect(sveltosClusterDeliverySegments({
      delivery: {
        scope: 'all',
        bucket: 'failed',
        urgency: 'critical',
        badgeLabel: 'Failed',
        badgeSeverity: 'error',
        certainty: 'exact',
        coverageStatus: 'complete',
        counts: { total: 10, failed: 2, wouldConflict: 1, waiting: 1, dryRun: 2, delivered: 4 },
      },
    })).toEqual([
      { state: 'failed', count: 2, text: '2 failed', severity: 'error' },
      { state: 'wouldConflict', count: 1, text: '1 would conflict', severity: 'warning' },
      { state: 'waiting', count: 1, text: '1 waiting for rollout', severity: 'info' },
      { state: 'dry-run', count: 2, text: '2 dry run', severity: 'neutral' },
      { state: 'delivered', count: 4, text: '4 delivered', severity: 'success' },
    ])

    expect(sveltosClusterDeliverySegments({
      partial: true,
      delivery: {
        scope: 'all',
        bucket: 'failed',
        urgency: 'critical',
        badgeLabel: 'Failed',
        badgeSeverity: 'error',
        certainty: 'lowerBound',
        coverageStatus: 'partial',
        counts: { total: 3, failed: 2, unread: 1 },
      },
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

  it('humanizes sync modes and summarizes payloads/targets', () => {
    expect(sveltosSyncModeLabel('ContinuousWithDriftDetection')).toBe('Continuous, with drift detection')
    expect(sveltosSyncModeLabel('DryRun')).toBe('Dry run')
    expect(sveltosSyncModeLabel('OneTime')).toBe('One-time')
    expect(sveltosSyncModeLabel('Continuous')).toBe('Continuous')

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
  it('resolves Go-provided structured detailTarget and detailLabel across all five Sveltos drawer fact shapes', () => {
    expect(sveltosHeaderLink({
      cluster: {
        disconnected: false,
        paused: false,
        pullMode: false,
        detailTarget: { group: SVELTOS_CLUSTER_GROUP, kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-b' },
        detailLabel: 'Open managed cluster',
      },
    })).toEqual({
      target: { group: SVELTOS_CLUSTER_GROUP, kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-b' },
      path: '/gitops/detail/sveltosclusters/fleet/spoke-b?apiGroup=lib.projectsveltos.io',
      label: 'Open managed cluster',
    })

    expect(sveltosHeaderLink({
      configuration: {
        detailTarget: { group: SVELTOS_CLUSTER_GROUP, kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-b' },
        detailLabel: 'Open managed cluster',
      },
    })?.path).toBe('/gitops/detail/sveltosclusters/fleet/spoke-b?apiGroup=lib.projectsveltos.io')

    expect(sveltosHeaderLink({
      summary: {
        paused: false,
        features: [],
        detailTarget: {
          group: SVELTOS_CONFIG_GROUP,
          kind: 'ClusterProfile',
          name: 'podinfo',
          target: { group: SVELTOS_CLUSTER_GROUP, kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-b' },
        },
        detailLabel: 'Open profile on this cluster',
      },
    })).toMatchObject({
      path: '/gitops/detail/clusterprofiles/_/podinfo?apiGroup=config.projectsveltos.io&target=fleet%2Fspoke-b',
      label: 'Open profile on this cluster',
    })

    expect(sveltosHeaderLink({
      report: {
        detailTarget: {
          group: SVELTOS_CONFIG_GROUP,
          kind: 'ClusterProfile',
          name: 'podinfo',
          target: { group: SVELTOS_CLUSTER_GROUP, kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-b' },
        },
        detailLabel: 'Open plan on this cluster',
      },
    })).toMatchObject({
      path: '/gitops/detail/clusterprofiles/_/podinfo?apiGroup=config.projectsveltos.io&target=fleet%2Fspoke-b',
      label: 'Open plan on this cluster',
    })

    expect(sveltosHeaderLink({
      profile: {
        matchingCount: 1,
        syncMode: 'DryRun',
        paused: false,
        pauseAnnotationPresent: false,
        pauseState: 'active',
        specSummary: {},
        detailTarget: { group: SVELTOS_CONFIG_GROUP, kind: 'ClusterProfile', name: 'p' },
        detailLabel: 'Open dry-run plan',
      },
    })).toMatchObject({
      path: '/gitops/detail/clusterprofiles/_/p?apiGroup=config.projectsveltos.io',
      label: 'Open dry-run plan',
    })

    expect(sveltosHeaderLink(undefined)).toBeNull()
    expect(sveltosHeaderLink({})).toBeNull()
  })
})

describe('sveltos display tones and cleanup labels', () => {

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
