import { summarizeSveltosFailure } from './sveltos-display'
import { gitOpsSyncState } from './GitOpsTableView'
import { describe, expect, it } from 'vitest'
import { gitOpsRouteForKind, gitOpsRouteForResource } from '../../utils/gitops-route'
import {
  SVELTOS_CAPI_GROUP,
  SVELTOS_CLUSTER_GROUP,
  SVELTOS_CONFIG_GROUP,
  SVELTOS_STATE_TONE,
  applySveltosPauseReadback,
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
  sveltosOverviewToGitOpsRow,
  sveltosProfileApiPath,
  sveltosRollupSyncBucket,
  formatSveltosTargetParam,
  sveltosHeaderLink,
} from './sveltos-display'
import type { SveltosProfileSummary } from '../../types/sveltos'

describe('sveltos-display', () => {
  it('merges a pause readback only for the same reviewed generation and UID', () => {
    const row: SveltosProfileSummary = {
      kind: 'ClusterProfile', namespace: '', name: 'canary-config', uid: 'uid-canary',
      resourceVersion: '10', generation: 1, syncMode: 'Continuous',
      paused: false, pauseAnnotationPresent: false, pauseState: 'active',
    }
    const fresh: SveltosProfileSummary = {
      ...row, resourceVersion: '11', paused: true, pauseAnnotationPresent: true, pauseState: 'pause_requested',
    }
    expect(applySveltosPauseReadback(row, { ...fresh, generation: 2 })).toBe(row)
    expect(applySveltosPauseReadback(row, { ...fresh, uid: 'uid-new' })).toBe(row)
    expect(applySveltosPauseReadback(row, fresh)).toEqual(fresh)
  })

  it('maps Go DeliveryRollup buckets to GitOps board sync facets (including wouldConflict as Warning)', () => {
    expect(sveltosRollupSyncBucket('failed')).toBe('Failed')
    expect(sveltosRollupSyncBucket('warning')).toBe('Warning')
    expect(sveltosRollupSyncBucket('progressing')).toBe('Reconciling')
    expect(sveltosRollupSyncBucket('delivered')).toBe('Synced')
    expect(sveltosRollupSyncBucket('dry_run')).toBe('DryRun')
    expect(sveltosRollupSyncBucket('paused')).toBe('Paused')
    expect(sveltosRollupSyncBucket('no_targets')).toBe('NoTargets')
    expect(sveltosRollupSyncBucket('unknown')).toBe('Unknown')

    const makeOverview = (overrides: Partial<SveltosProfileSummary>): SveltosProfileSummary => ({
      kind: 'ClusterProfile',
      namespace: '',
      name: 'platform',
      uid: 'uid-1',
      generation: 1,
      syncMode: 'Continuous',
      paused: false,
      pauseAnnotationPresent: false,
      pauseState: 'active',
      source: {  label: '1 Helm chart' },
      delivery: {
        scope: 'all',
        bucket: 'delivered',
        state: 'delivered',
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
        state: 'would_conflict',
        badgeLabel: 'Would conflict',
        badgeSeverity: 'warning',
        certainty: 'exact',
        counts: { total: 1, wouldConflict: 1 },
      },
    }))
    expect(gitOpsSyncState(wouldConflictRow)).toBe('Warning')

    // A paused profile with failed targets stays in Failed.
    const pausedFailedRow = sveltosOverviewToGitOpsRow(makeOverview({
      paused: true,
      pauseAnnotationPresent: true,
      pauseState: 'paused',
      delivery: {
        scope: 'all',
        bucket: 'failed',
        state: 'failed',
        badgeLabel: 'Failed',
        badgeSeverity: 'error',
        certainty: 'exact',
        counts: { total: 1, failed: 1 },
      },
    }))
    expect(gitOpsSyncState(pausedFailedRow)).toBe('Failed')
    expect(pausedFailedRow.pauseIntent).toBe(true)

    const pausedCleanRow = sveltosOverviewToGitOpsRow(makeOverview({
      paused: true,
      pauseAnnotationPresent: true,
      pauseState: 'paused',
      delivery: {
        scope: 'all',
        bucket: 'paused',
        state: 'paused',
        badgeLabel: 'Paused',
        badgeSeverity: 'info',
        certainty: 'exact',
        counts: { total: 1, paused: 1 },
      },
    }))
    expect(gitOpsSyncState(pausedCleanRow)).toBe('Paused')

    const noTargetsRow = sveltosOverviewToGitOpsRow(makeOverview({
      delivery: {
        scope: 'all',
        bucket: 'no_targets',
        badgeLabel: 'No targets',
        badgeSeverity: 'neutral',
        certainty: 'exact',
        counts: { total: 0 },
      },
    }))
    expect(gitOpsSyncState(noTargetsRow)).toBe('NoTargets')
  })

  it.each([
    ['sveltos/fleet/spoke-a', SVELTOS_CLUSTER_GROUP, 'SveltosCluster', 'spoke-a'],
    ['capi/fleet/prod', SVELTOS_CAPI_GROUP, 'Cluster', 'prod'],
  ])('round-trips the target %s for URLs and API requests', (key, group, kind, name) => {
    const ref = { group, kind, namespace: 'fleet', name }
    expect(formatSveltosTargetParam(ref)).toBe(key)
    expect(parseSveltosTargetParam(key)).toEqual({ ...ref, key })
  })

  it.each([
    'invalid',
    'fleet/spoke-a',
    'capi:fleet/prod',
    'other/fleet/prod',
    'sveltos/UPPER/spoke-a',
    'sveltos/fleet/a..b',
    'capi/fleet/a.-b',
    'sveltos/fleet/spoke-a,capi/fleet/prod',
  ])('rejects the invalid target %s', value => {
    expect(parseSveltosTargetParam(value)).toBeUndefined()
  })

  it('normalizes the target type and accepts a DNS subdomain name', () => {
    expect(parseSveltosTargetParam(' SVELTOS/fleet/a.b ')?.key).toBe('sveltos/fleet/a.b')
  })

  it('builds profile detail API paths with _ for cluster-scoped profiles', () => {
    expect(sveltosProfileApiPath('clusterprofiles', '', 'podinfo')).toBe('/sveltos/profiles/clusterprofiles/_/podinfo')
    expect(sveltosProfileApiPath('ClusterProfile', '', 'podinfo')).toBe('/sveltos/profiles/clusterprofiles/_/podinfo')
    expect(sveltosProfileApiPath('profiles', 'fleet', 'team-a')).toBe('/sveltos/profiles/profiles/fleet/team-a')
    expect(sveltosProfileApiPath('Profile', 'fleet', 'team-a')).toBe('/sveltos/profiles/profiles/fleet/team-a')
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

  it('takes the first nonblank reason line and replaces templated chart versions', () => {
    expect(firstSveltosReasonLine('  \n short cause \nsecond line')).toBe('short cause')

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
      ref: { group: SVELTOS_CLUSTER_GROUP, kind: 'SveltosCluster', name: 'spoke', uid: 'uid-spoke' },
      ready: true,
      connectionStatus: 'Healthy',
      ...{ reason: 'Previous timeout' },
    })).toEqual({ label: 'Connected', severity: 'success', level: 'healthy', known: true })

    expect(sveltosClusterConnectionStatus({
      ref: { group: SVELTOS_CLUSTER_GROUP, kind: 'SveltosCluster', name: 'spoke', uid: 'uid-spoke' },
      ready: false,
      connectionStatus: 'Down',
      ...{ reason: 'API unreachable' },
    })).toEqual({ label: 'Disconnected', severity: 'error', level: 'unhealthy', known: true })

    expect(sveltosClusterConnectionStatus({
      ref: { group: SVELTOS_CLUSTER_GROUP, kind: 'SveltosCluster', name: 'spoke', uid: 'uid-spoke' },
      ready: false,
      connectionStatus: 'Healthy',
      ...{ reason: 'Waiting for readiness' },
    })).toEqual({ label: 'Not ready', severity: 'error', level: 'unhealthy', known: true })
  })
})

describe('sveltosHeaderLink', () => {
  it('builds structured links across all five Sveltos drawer fact shapes', () => {
    const cluster = { group: SVELTOS_CLUSTER_GROUP, kind: 'SveltosCluster' as const, namespace: 'fleet', name: 'spoke-b' }
    const capi = { group: SVELTOS_CAPI_GROUP, kind: 'Cluster', namespace: 'fleet', name: 'capi-a' }
    const ownerProfile = { group: SVELTOS_CONFIG_GROUP, kind: 'ClusterProfile', name: 'podinfo' }
    const namespacedOwner = { group: SVELTOS_CONFIG_GROUP, kind: 'Profile', namespace: 'fleet', name: 'guardrails' }

    expect(sveltosHeaderLink({ cluster: { ref: cluster } })).toEqual({
      target: cluster, label: 'Open managed cluster',
    })
    expect(sveltosHeaderLink({ configuration: { target: capi } })).toEqual({
      target: capi, label: 'Open managed cluster',
    })
    expect(sveltosHeaderLink({
      summary: { ownerProfile, target: cluster, paused: false, features: [] },
    })).toEqual({
      target: { ...ownerProfile, target: 'sveltos/fleet/spoke-b' },
      label: 'Open profile on this cluster',
    })
    expect(sveltosHeaderLink({
      report: { ownerProfile: namespacedOwner, target: capi },
    })).toEqual({
      target: { ...namespacedOwner, target: 'capi/fleet/capi-a' },
      label: 'Open plan on this cluster',
    })

    expect(sveltosHeaderLink({
      profile: {
        kind: 'ClusterProfile', namespace: '', name: 'platform', uid: 'uid-platform', generation: 1,
        matchingCount: 1, syncMode: 'DryRun', paused: false, pauseAnnotationPresent: false,
        pauseState: 'active', specSummary: {},
      },
    })).toEqual({
      target: { ...ownerProfile, name: 'platform' },
      label: 'Open dry-run plan',
    })
    expect(sveltosHeaderLink({ summary: { ownerProfile, paused: false, features: [] } })?.label).toBe('Open profile')
    expect(sveltosHeaderLink({ report: { ownerProfile } })?.label).toBe('Open in GitOps')
    expect(sveltosHeaderLink({ report: { target: cluster } })).toBeNull()
    expect(sveltosHeaderLink({ summary: { target: cluster, paused: false, features: [] } })).toBeNull()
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
    expect(sveltosActiveCleanupBehaviorLabel({ state: 'dry_run', cleaning: false, stopMatchingBehavior: 'WithdrawPolicies' }))
      .toBeUndefined()
    expect(sveltosActiveCleanupBehaviorLabel({ state: 'would_conflict', cleaning: false, stopMatchingBehavior: 'WithdrawPolicies' }))
      .toBeUndefined()
    expect(sveltosActiveCleanupBehaviorLabel({ state: 'delivered', cleaning: false, stopMatchingBehavior: 'WithdrawPolicies' }))
      .toBeUndefined()
    expect(sveltosActiveCleanupBehaviorLabel({ state: 'failed', cleaning: true, stopMatchingBehavior: 'WithdrawPolicies' }))
      .toBe('Removing what this profile deployed')
  })
})

it('shortens recognized failures while keeping the affected cluster and object', () => {
  expect(summarizeSveltosFailure(`fleet/spoke-b: chart=podinfo/podinfo, releaseNamespace=podinfo, releaseName=podinfo: chart "podinfo" matching 99.0.0 not found in podinfo index. (try 'helm repo update'): no chart version found for podinfo-99.0.0`))
    .toBe('fleet/spoke-b: Chart podinfo version 99.0.0 not found')
  expect(summarizeSveltosFailure(`spoke-b: chart "podinfo" matching 99.0.0 not found in podinfo index`)).toBe('spoke-b: Chart podinfo version 99.0.0 not found')
  expect(summarizeSveltosFailure("spoke-a: health check 'ready' for feature Resources failed: resource ConfigMap canary/flags is not healthy details")).toBe('spoke-a: ConfigMap canary/flags failed its health check')
  expect(summarizeSveltosFailure('spoke-b: another failure')).toBe('spoke-b: another failure')
})
