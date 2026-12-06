import { describe, expect, it } from 'vitest'
import type { ResourceCoverage } from '../../types/resource-coverage'
import { gitOpsRouteForKind, gitOpsRouteForResource } from '../../utils/gitops-route'
import fixture from './fixtures/sveltos-v1.18.json'
import eksFixture from './fixtures/sveltos-v1.18-eks.json'
import {
  indexSveltosSummaries,
  isSveltosPaused,
  normalizeSveltosClusterProfile,
  normalizeSveltosForTargets,
  normalizeSveltosProfile,
  readSveltosDelivery,
  sveltosModeNote,
  sveltosSyncBucket,
  sveltosTargetKey,
  type SveltosClusterRef,
  type SveltosClusterSummary,
  type SveltosProfile,
} from './sveltos'
import { gitOpsSyncState, hasSyncPolicy, summarizeGitOpsRows } from './GitOpsTableView'

const { profiles, summaries } = fixture as unknown as { profiles: SveltosProfile[]; summaries: SveltosClusterSummary[] }
const profile = (name: string) => profiles.find(p => p.metadata.name === name)!
const index = indexSveltosSummaries(summaries)
const fleet = { type: 'namespaces', namespaces: { count: 1, names: ['fleet'] } } as const
const coverage: ResourceCoverage = {
  status: 'complete',
  scope: { ...fleet, namespaces: { count: 1, names: ['fleet'] } },
  read: { ...fleet, namespaces: { count: 1, names: ['fleet'] } },
  gaps: [],
}
const unseen: SveltosClusterRef = { apiVersion: 'lib.projectsveltos.io/v1beta1', kind: 'SveltosCluster', namespace: 'other', name: 'unseen' }

describe('Sveltos GitOps rows from controller observations', () => {
  it('reports a partial rollout without inventing workload health or counting Managing as delivered', () => {
    const row = normalizeSveltosClusterProfile(profile('podinfo'), index, coverage)
    expect(row).toMatchObject({ tool: 'sveltos', destination: '2 clusters', health: '', sync: '1/2 delivered · 1 failed' })
    expect(row.repository).toBe('https://stefanprodan.github.io/podinfo')
    expect(row.targetRevision).toBe('version set per cluster')
    expect(row.chart).toBe('podinfo/podinfo')
    expect(hasSyncPolicy(row)).toBe(false)
    expect(summarizeGitOpsRows([row]).healthy).toBe(0)
    expect(summarizeGitOpsRows([row]).outOfSync).toBe(1)
    expect(gitOpsSyncState(normalizeSveltosClusterProfile(profile('podinfo-monitoring'), index, coverage))).toBe('OutOfSync')
    expect(normalizeSveltosProfile(profile('team-a'), index, coverage)).toMatchObject({
      namespace: 'fleet', kindName: 'profiles', repository: '1 referenced ConfigMap/Secret', sync: '2/2 delivered',
    })
  })

  it('labels templated repository and chart fields without obscuring a literal version', () => {
    const base = profile('podinfo')
    const templated = { ...base, spec: { ...base.spec, helmCharts: [{
      chartName: 'podinfo/{{ .Cluster.metadata.name }}',
      repositoryURL: '{{ .Cluster.metadata.annotations.repository }}',
      chartVersion: '6.17.0',
    }] } }
    expect(normalizeSveltosClusterProfile(templated, index, coverage)).toMatchObject({
      repository: 'repository set per cluster', chart: 'chart set per cluster', targetRevision: '6.17.0',
    })
  })

  it('keeps a missing configured feature visible and withholds cluster delivery', () => {
    const base = profile('podinfo')
    const configured = { ...base, spec: { ...base.spec, policyRefs: [{ kind: 'ConfigMap' }] } }
    // Sveltos copied the new spec into the summaries but hasn't reported the feature.
    const caughtUp = indexSveltosSummaries(summaries.map(s => s.metadata.ownerReferences?.some(o => o.uid === base.metadata.uid)
      ? { ...s, spec: { ...s.spec!, clusterProfileSpec: configured.spec } } : s))
    const result = readSveltosDelivery(configured, caughtUp, coverage)
    expect(result.rows[0].features).toEqual(expect.arrayContaining([{ featureID: 'Resources' }]))
    expect(result.rows[0].delivered).toBe(false)
    expect(result.label).toBe('0/2 delivered · 1 failed · 1 unknown')
  })

  it('reads a cluster whose summary still holds the older spec as on the previous version', () => {
    const base = profile('podinfo')
    const changed = { ...base, spec: { ...base.spec, policyRefs: [{ kind: 'ConfigMap' }] } }
    const result = readSveltosDelivery(changed, index, coverage)
    expect(result.rows.find(row => row.ref.name === 'spoke-a')?.state).toBe('previous')
    expect(result.label).toBe('0/2 delivered · 1 failed · 1 on previous version')
  })

  it('uses exact owner UIDs and keeps equal Profile names in separate namespaces', () => {
    const base = profile('team-a')
    const other: SveltosProfile = {
      ...base,
      metadata: { ...base.metadata, namespace: 'other', uid: 'other-uid' },
      status: { matchingClusters: [unseen] },
    }
    expect(normalizeSveltosProfile(other, index, coverage).id).not.toBe(normalizeSveltosProfile(base, index, coverage).id)
    expect(readSveltosDelivery(other, index, coverage).rows[0].summary).toBeUndefined()
    const replaced = { ...base, metadata: { ...base.metadata, uid: 'new-uid' } }
    expect(readSveltosDelivery(replaced, index, coverage).rows.every(r => r.absence === 'not-started')).toBe(true)
  })

  it('treats namespace coverage as the evidence for absence', () => {
    const base = profile('podinfo')
    const selected = { ...base, status: { matchingClusters: [...base.status!.matchingClusters!, unseen] } }
    const result = readSveltosDelivery(selected, index, coverage)
    expect(result.label).toBe('≥1/3 delivered · ≥1 failed · 1 unknown')
    expect(result.rows.map(row => row.state)).toEqual(['failed', 'unknown', 'delivered'])
    expect(result.rows[1].absence).toBe('unknown')
    const notStarted = readSveltosDelivery(base, new Map(), coverage)
    expect(notStarted.rows[0].absence).toBe('not-started')
    expect(notStarted.label).toBe('0/2 delivered · 2 not started')
    const unknown = readSveltosDelivery(base, new Map(), { status: 'unknown' })
    expect(unknown.rows[0].absence).toBe('unknown')
    expect(unknown.label).toBe('Delivery count unknown · 2 unknown')
  })

  it('says a dry run applied nothing, without claiming it would change nothing', () => {
    const preview = readSveltosDelivery(profile('podinfo-upgrade-preview'), index, coverage)
    expect(preview.label).toBe('Dry run · nothing applied')
    expect(preview.rows.every(row => !row.delivered && !row.needsAttention)).toBe(true)
    expect(preview.rows[0].features[0].status).toBe('Dry run')
    expect(sveltosModeNote('OneTime')).toBe('OneTime: later spec changes are not applied')
  })

  it('reads a raw-object dry run, which Sveltos keeps Provisioning, as a dry run', () => {
    const live = eksFixture as unknown as { profiles: SveltosProfile[]; summaries: SveltosClusterSummary[] }
    const guardrails = live.profiles.find(p => p.metadata.name === 'guardrails-next')!
    const result = readSveltosDelivery(guardrails, indexSveltosSummaries(live.summaries), coverage)
    expect(result.rows.map(row => row.state)).toEqual(['dry-run', 'dry-run'])
    expect(result.label).toBe('Dry run · nothing applied')
  })

  it('reports a staged rollout as each cluster sees it, decided across the fleet', () => {
    const live = eksFixture as unknown as { profiles: SveltosProfile[]; summaries: SveltosClusterSummary[] }
    const index = indexSveltosSummaries(live.summaries)
    const canary = live.profiles.find(p => p.metadata.name === 'canary-config')!
    const key = (name: string) => sveltosTargetKey(canary.status!.matchingClusters!.find(ref => ref.name === name)!)
    const updating = normalizeSveltosForTargets(canary, new Set([key('spoke-a')]), index, coverage)!
    const waiting = normalizeSveltosForTargets(canary, new Set([key('spoke-b')]), index, coverage)!
    expect(updating.sveltosState).toBe('failed')
    expect(updating.sync).toBe('Failed')
    expect(updating.sveltosReason).toContain('canary-ready')
    expect(updating.sveltosFailedTargets).toBe(1)
    expect(updating.destination).toBe('fleet/spoke-a')
    expect(waiting.sveltosState).toBe('waiting')
    expect(waiting.sveltosFailedTargets).toBe(0)
    expect(waiting.sync).toBe('Waiting for rollout')
    expect(waiting.id).toBe(updating.id)

    const untargeted = live.profiles.find(p => p.metadata.name === 'prod-only')!
    expect(normalizeSveltosForTargets(untargeted, new Set([key('spoke-a')]), index, coverage)).toBeUndefined()
    const preview = live.profiles.find(p => p.metadata.name === 'guardrails-next')!
    expect(normalizeSveltosForTargets(preview, new Set([key('spoke-b')]), index, coverage)?.sveltosState).toBe('dry-run')
  })

  it('keeps a failing feature failed while Sveltos retries it', () => {
    const live = eksFixture as unknown as { profiles: SveltosProfile[]; summaries: SveltosClusterSummary[] }
    const canary = live.profiles.find(p => p.metadata.name === 'canary-config')!
    const retrying = live.summaries.map(s => s.metadata.ownerReferences?.some(o => o.uid === canary.metadata.uid)
      ? { ...s, status: { ...s.status, featureSummaries: s.status!.featureSummaries!.map(f => ({ ...f, status: 'Provisioning' })) } } : s)
    const row = readSveltosDelivery(canary, indexSveltosSummaries(retrying), coverage).rows.find(r => r.ref.name === 'spoke-a')!
    expect(row.state).toBe('failed')
    expect(row.features[0].consecutiveFailures).toBeGreaterThan(0)
  })

  it('keeps recorded failures visible while paused and qualifies a missing summary', () => {
    const base = profile('podinfo')
    const paused = { ...base, metadata: { ...base.metadata, annotations: { 'profile.projectsveltos.io/paused': 'true' } } }
    expect(isSveltosPaused(paused)).toBe(true)
    expect(isSveltosPaused({ ...base, metadata: { ...base.metadata, annotations: { 'profile.projectsveltos.io/paused': '' } } })).toBe(true)
    expect(readSveltosDelivery(paused, index, coverage).label).toBe('1/2 delivered · 1 failed · Paused')
    expect(readSveltosDelivery(paused, new Map(), coverage).rows[0].absence).toBe('paused')
  })

  it('does not claim zero targets when a paused profile has no matchingClusters status', () => {
    const base = profile('podinfo')
    const paused = { ...base, status: { reconciliationSuspended: true, suspensionReason: 'ClusterProfile is paused' } }
    expect(normalizeSveltosClusterProfile(paused, index, coverage)).toMatchObject({
      suspended: true, destination: '—', sync: 'Paused · targets not evaluated',
    })
    expect(readSveltosDelivery(paused, index, coverage).cleanup).toEqual([])
    expect(normalizeSveltosClusterProfile({ ...base, status: { matchingClusters: [] } })).toMatchObject({
      destination: '0 clusters', sync: 'No matching clusters',
    })
  })

  it('shows cleanup outside the target count and ignores a failure for a former target', () => {
    const base = profile('podinfo')
    const [first, former] = base.status!.matchingClusters!
    const changed = { ...base, status: { matchingClusters: [first], failedClusters: [{ clusterRef: former, failureMessage: 'old failure' }] } }
    const result = readSveltosDelivery(changed, index, coverage)
    expect(result.rows).toHaveLength(1)
    expect(result.cleanup).toEqual([expect.objectContaining({ ref: expect.objectContaining({ name: former.name }), unmatched: true })])
    expect(result.label).toBe('1/1 delivered · 1 cleanup record')
  })

  it('keeps prior Provisioned status beside a failed profile update without counting delivery', () => {
    const base = profile('podinfo')
    const target = base.status!.matchingClusters![0]
    const changed = { ...base, status: { matchingClusters: [target], failedClusters: [{ clusterRef: target, failureMessage: 'update failed' }] } }
    const result = readSveltosDelivery(changed, index, coverage)
    expect(result.rows[0]).toMatchObject({ delivered: false, needsAttention: true, profileFailure: 'update failed', features: [{ status: 'Provisioned' }] })
    expect(result.label).toBe('0/1 delivered · 1 failed · 1 cleanup record')
  })

  it('counts a losing Helm claimant as in conflict and keeps independent failures', () => {
    const rival = readSveltosDelivery(profile('podinfo-rival'), index, coverage)
    expect(rival.label).toBe('0/1 delivered · 1 in conflict')
    expect(rival.failedTargets).toBe(0)
    expect(rival.rows[0].needsAttention).toBe(true)
    const summary = rival.rows[0].summary!
    expect(summary.status?.helmReleaseSummaries?.[0]).toMatchObject({
      status: 'Conflict', conflictMessage: expect.stringContaining('podinfo-sveltos-spoke-a'),
    })
    const mixed = { ...summary, status: { ...summary.status, featureSummaries: [
      ...summary.status!.featureSummaries!, { featureID: 'Resources', status: 'Failed' },
    ] } }
    expect(readSveltosDelivery(profile('podinfo-rival'), indexSveltosSummaries([mixed]), coverage).label).toBe('0/1 delivered · 1 failed')
  })

  it('accounts for blocked and provisioning targets without reporting them as failures', () => {
    const monitoring = readSveltosDelivery(profile('podinfo-monitoring'), index, coverage)
    expect(monitoring.label).toBe('1/2 delivered · 1 blocked')
    expect(monitoring.rows[0]).toMatchObject({ state: 'blocked', needsAttention: false, delivered: false, features: [{ status: 'Blocked' }] })
    expect(monitoring.worst).toBe('blocked')
    const [waiting, ready] = monitoring.rows.map(row => row.summary!)
    const provisioning = { ...waiting, status: { featureSummaries: [{ featureID: 'Resources', status: 'Provisioning' }] } }
    expect(readSveltosDelivery(profile('podinfo-monitoring'), indexSveltosSummaries([ready, provisioning]), coverage).label).toBe('1/2 delivered · 1 in progress')
  })

  it('lists targets worst first and reports the worst state for the board', () => {
    const podinfo = readSveltosDelivery(profile('podinfo'), index, coverage)
    expect(podinfo.rows.map(row => row.state)).toEqual(['failed', 'delivered'])
    expect(podinfo.worst).toBe('failed')
    expect(sveltosSyncBucket(podinfo.worst)).toBe('OutOfSync')
    expect(sveltosSyncBucket(readSveltosDelivery(profile('podinfo-rival'), index, coverage).worst)).toBe('OutOfSync')
    expect(sveltosSyncBucket('blocked')).toBe('OutOfSync')
    expect(sveltosSyncBucket('provisioning')).toBe('Reconciling')
    expect(sveltosSyncBucket('delivered')).toBe('Synced')
    expect(sveltosSyncBucket(readSveltosDelivery(profile('podinfo-upgrade-preview'), index, coverage).worst)).toBe('DryRun')
  })

  it('keeps a dry run in the Dry run bucket before Sveltos reports a target', () => {
    const preview = profile('podinfo-upgrade-preview')
    expect(gitOpsSyncState(normalizeSveltosClusterProfile(preview, new Map(), coverage))).toBe('DryRun')
    const untargeted = { ...preview, status: { ...preview.status, matchingClusters: [] } }
    expect(gitOpsSyncState(normalizeSveltosClusterProfile(untargeted, new Map(), coverage))).toBe('DryRun')
  })

  it('routes profiles to GitOps only for the config.projectsveltos.io group', () => {
    expect(gitOpsRouteForResource(profile('podinfo'))).toBe('/gitops/detail/clusterprofiles/_/podinfo?apiGroup=config.projectsveltos.io')
    expect(gitOpsRouteForKind('Profile', 'fleet', 'team-a', 'config.projectsveltos.io')).toBe('/gitops/detail/profiles/fleet/team-a?apiGroup=config.projectsveltos.io')
    expect(gitOpsRouteForKind('Profile', 'fleet', 'team-a', 'another.example')).toBeNull()
    expect(gitOpsRouteForKind('Profile', 'fleet', 'team-a')).toBeNull()
  })
})
