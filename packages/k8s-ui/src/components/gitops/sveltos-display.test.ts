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
  isSveltosProfileKind,
  parseSveltosTargetParam,
  sveltosClusterConnectionStatus,
  sveltosActiveCleanupBehaviorLabel,
  sveltosCleanupBehaviorLabel,
  sveltosStopMatchingBehaviorLabel,
  sveltosSyncModeLabel,
  sveltosDeliveryCountForState,
  sveltosOverviewToGitOpsRow,
  sveltosPauseLabel,
  sveltosProfileApiPath,
  sveltosProfileOnClusterWorkloadHealth,
  sveltosRollupSyncBucket,
  sveltosTargetServerKey,
  sveltosTargetUrlParam,
  sveltosHeaderLink,
  type SveltosProfileSummary,
} from './sveltos-display'

describe('sveltos-display', () => {
  it('preserves observed health with partial coverage when eligibility is unknown', () => {
    const row = {
      profile: { group: 'config.projectsveltos.io', kind: 'ClusterProfile', namespace: '', name: 'platform' },
      delivery: { ref: { group: SVELTOS_CLUSTER_GROUP, kind: 'SveltosCluster', name: 'spoke-a' }, state: 'unknown', healthEligibility: 'unknown' },
    } as const
    expect(sveltosProfileOnClusterWorkloadHealth(row)).toMatchObject({ level: 'unknown', coverageStatus: 'partial' })
    expect(sveltosProfileOnClusterWorkloadHealth({
      ...row,
      workloadHealth: { level: 'healthy', label: 'Healthy', coverageStatus: 'complete' },
    })).toMatchObject({ level: 'healthy', coverageStatus: 'partial' })
    expect(sveltosProfileOnClusterWorkloadHealth({
      ...row,
      workloadHealth: { level: 'neutral', label: 'Nothing deployed' },
    })).toMatchObject({ level: 'unknown', coverageStatus: 'partial' })
  })

  it('maps Go DeliveryRollup buckets to GitOps board sync facets (including wouldConflict as Warning)', () => {
    expect(sveltosRollupSyncBucket('failed')).toBe('Failed')
    expect(sveltosRollupSyncBucket('warning')).toBe('Warning')
    expect(sveltosRollupSyncBucket('progressing')).toBe('Reconciling')
    expect(sveltosRollupSyncBucket('delivered')).toBe('Synced')
    expect(sveltosRollupSyncBucket('dryRun')).toBe('DryRun')
    expect(sveltosRollupSyncBucket('paused')).toBe('Paused')
    expect(sveltosRollupSyncBucket('noTargets')).toBe('NoTargets')
    expect(sveltosRollupSyncBucket('unknown')).toBe('Unknown')

    const makeOverview = (overrides: Partial<SveltosProfileSummary>): SveltosProfileSummary => ({
      kind: 'ClusterProfile',
      namespace: '',
      name: 'platform',
      uid: 'uid-1',
      syncMode: 'Continuous',
      paused: false,
      pauseAnnotationPresent: false,
      pauseState: 'active',
      source: {  label: '1 Helm chart' },
      delivery: {
        scope: 'all',
        bucket: 'delivered',
        state: 'delivered',
        urgency: 'ok',
        badgeLabel: 'Delivered',
        badgeSeverity: 'success',
        certainty: 'exact',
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
        counts: { total: 0 },
      },
    }))
    expect(noTargetsRow.delivery?.syncFacet).toBe('NoTargets')
  })

  it('formats and parses both browser URL and server API target params', () => {
    const sveltosRef = { group: SVELTOS_CLUSTER_GROUP, kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-a' }
    const capiRef = { group: SVELTOS_CAPI_GROUP, kind: 'Cluster', namespace: 'fleet', name: 'prod' }

    expect(sveltosTargetUrlParam(sveltosRef)).toBe('fleet/spoke-a')
    expect(sveltosTargetUrlParam(capiRef)).toBe('capi:fleet/prod')
    expect(sveltosTargetServerKey(sveltosRef)).toBe('sveltos/fleet/spoke-a')
    expect(sveltosTargetServerKey(capiRef)).toBe('capi/fleet/prod')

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
    expect(sveltosDeliveryCountForState({ failed: 1, notStarted: 2, dryRun: 1, delivered: 1 }, 'notStarted')).toBe(2)
    expect(sveltosDeliveryCountForState({ dryRun: 1 }, 'dryRun')).toBe(1)
    expect(sveltosPauseLabel('paused')).toBe('Paused')
    expect(sveltosPauseLabel('suspended')).toBe('Suspended')
    expect(sveltosPauseLabel('suspended', 'Suspended')).toBe('Suspended')
    expect(sveltosPauseLabel('pauseRequested')).toBe('Pause requested')
    expect(sveltosPauseLabel('resumeRequested')).toBe('Resume requested')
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

  it('humanizes sync modes', () => {
    expect(sveltosSyncModeLabel('ContinuousWithDriftDetection')).toBe('Continuous, with drift detection')
    expect(sveltosSyncModeLabel('DryRun')).toBe('Dry run')
    expect(sveltosSyncModeLabel('OneTime')).toBe('One-time')
    expect(sveltosSyncModeLabel('Continuous')).toBe('Continuous')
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
  })

  it('treats ready=true with healthy connection as Connected even when an older failureMessage is present', () => {
    expect(sveltosClusterConnectionStatus({
      ready: true,
      disconnected: false,
      connectionStatus: 'Healthy',
      reason: 'Previous timeout',
    })).toEqual({ label: 'Connected', severity: 'success', level: 'healthy', known: true })

    expect(sveltosClusterConnectionStatus({
      ready: false,
      disconnected: true,
      connectionStatus: 'Down',
      reason: 'API unreachable',
    })).toEqual({ label: 'Disconnected', severity: 'error', level: 'unhealthy', known: true })

    expect(sveltosClusterConnectionStatus({
      ready: false,
      disconnected: true,
      connectionStatus: 'Healthy',
      reason: 'Waiting for readiness',
    })).toEqual({ label: 'Not ready', severity: 'error', level: 'unhealthy', known: true })
  })
})

describe('sveltosHeaderLink', () => {
  it('resolves Go-provided structured detailTarget and detailLabel across all five Sveltos drawer fact shapes', () => {
    expect(sveltosHeaderLink({
      cluster: {
        ref: { group: SVELTOS_CLUSTER_GROUP, kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-b' },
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
        target: { group: SVELTOS_CLUSTER_GROUP, kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-b' },
        paused: false,
        features: [],
        detailTarget: {
          group: SVELTOS_CONFIG_GROUP,
          kind: 'ClusterProfile',
          name: 'podinfo',
        },
        detailLabel: 'Open profile on this cluster',
      },
    })).toMatchObject({
      path: '/gitops/detail/clusterprofiles/_/podinfo?apiGroup=config.projectsveltos.io&target=fleet%2Fspoke-b',
      label: 'Open profile on this cluster',
    })

    expect(sveltosHeaderLink({
      report: {
        target: { group: SVELTOS_CLUSTER_GROUP, kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-b' },
        detailTarget: {
          group: SVELTOS_CONFIG_GROUP,
          kind: 'ClusterProfile',
          name: 'podinfo',
        },
        detailLabel: 'Open plan on this cluster',
      },
    })).toMatchObject({
      path: '/gitops/detail/clusterprofiles/_/podinfo?apiGroup=config.projectsveltos.io&target=fleet%2Fspoke-b',
      label: 'Open plan on this cluster',
    })

    expect(sveltosHeaderLink({
      profile: {
        kind: 'ClusterProfile', namespace: '', name: 'platform', uid: 'uid-platform',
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
    expect(sveltosActiveCleanupBehaviorLabel({ state: 'dryRun', cleaning: false, stopMatchingBehavior: 'WithdrawPolicies' }))
      .toBeUndefined()
    expect(sveltosActiveCleanupBehaviorLabel({ state: 'wouldConflict', cleaning: false, stopMatchingBehavior: 'WithdrawPolicies' }))
      .toBeUndefined()
    expect(sveltosActiveCleanupBehaviorLabel({ state: 'delivered', cleaning: false, stopMatchingBehavior: 'WithdrawPolicies' }))
      .toBeUndefined()
    expect(sveltosActiveCleanupBehaviorLabel({ state: 'failed', cleaning: true, stopMatchingBehavior: 'WithdrawPolicies' }))
      .toBe('Removing what this profile deployed')
  })
})
