import { describe, expect, it } from 'vitest'
import fixture from './fixtures/sveltos-v1.18-eks.json'
import { indexSveltosSummaries, readSveltosDelivery, sveltosFeatureDrift, sveltosRolloutPosition, sveltosTargetKey, type SveltosClusterRef, type SveltosClusterSummary, type SveltosProfile } from './sveltos'
import {
  groupSveltosPlans, indexSveltosConfigurations, indexSveltosReports, readSveltosApplied, readSveltosPlan,
  sveltosPlanSummary, type SveltosClusterReport,
} from './sveltos-evidence'
import { sveltosClusterConfigurationName, type SveltosClusterConfiguration } from './sveltos-clusters'

// Captured from a live Sveltos v1.18.0 fleet (one management cluster, two
// spokes), with ClusterReport messages as Radar serves them.
const data = fixture as unknown as {
  profiles: SveltosProfile[]
  namespacedProfiles: SveltosProfile[]
  summaries: SveltosClusterSummary[]
  configurations: SveltosClusterConfiguration[]
  reports: SveltosClusterReport[]
}
const profile = (name: string) => [...data.profiles, ...data.namespacedProfiles].find(p => p.metadata.name === name)!
const spoke = (name: string): SveltosClusterRef => ({ apiVersion: 'lib.projectsveltos.io/v1beta1', kind: 'SveltosCluster', namespace: 'fleet', name })
const summary = (profileName: string, cluster: string) => data.summaries.find(s =>
  s.spec?.clusterName === cluster && s.metadata.ownerReferences?.some(o => o.uid === profile(profileName).metadata.uid))
const configurations = indexSveltosConfigurations(data.configurations)
const reports = indexSveltosReports(data.reports)
const report = (profileName: string, cluster: string) => reports.get(profile(profileName).metadata.uid!)?.get(sveltosTargetKey(spoke(cluster)))

describe('applied objects', () => {
  it('reads what each profile applied to a cluster from its ClusterConfiguration', () => {
    const record = configurations.get(sveltosTargetKey(spoke('spoke-a')))
    expect(record?.metadata.name).toBe(sveltosClusterConfigurationName(spoke('spoke-a')))

    const guardrails = readSveltosApplied(record, profile('platform-guardrails'))
    expect(guardrails?.resources.map(r => `${r.kind} ${r.namespace ?? ''}/${r.name}`)).toEqual([
      'Namespace /platform-guardrails', 'ConfigMap platform-guardrails/guardrails',
    ])
    expect(readSveltosApplied(record, profile('podinfo'))?.charts.map(c => `${c.namespace}/${c.releaseName}@${c.chartVersion}`)).toEqual(['podinfo/podinfo@6.17.0'])
    expect(readSveltosApplied(record, profile('team-a'))?.resources).toHaveLength(1)
  })
})

describe('dry-run plan', () => {
  it('reads a previewed change with its diff, and the withheld Secret diff', () => {
    const plan = readSveltosPlan(profile('team-quotas'), report('team-quotas', 'spoke-a'))
    expect(plan.pending).toEqual([])
    const [configMap, secret] = plan.entries
    expect(configMap).toMatchObject({ action: 'Update', kind: 'ConfigMap', name: 'team-quotas' })
    expect(configMap.diff).toContain('+  cpu: "60"')
    expect(secret).toMatchObject({ action: 'Update', kind: 'Secret', withheld: 'secret' })
    expect(secret.diff).toBeUndefined()
    expect(sveltosPlanSummary(plan)).toBe('2 updates')
  })

  it('keeps a conflict and the creates of a raw-object dry run', () => {
    const plan = readSveltosPlan(profile('guardrails-next'), report('guardrails-next', 'spoke-a'))
    expect(plan.entries.map(e => `${e.action} ${e.kind}`)).toEqual(['Conflict ConfigMap', 'Create ConfigMap', 'Create Secret'])
    expect(plan.entries[0].note).toContain('ClusterProfile platform-guardrails')
    expect(sveltosPlanSummary(plan)).toBe('1 conflict · 2 creates')
  })

  it('reads a Helm install plan', () => {
    const plan = readSveltosPlan(profile('podinfo-upgrade-preview'), report('podinfo-upgrade-preview', 'spoke-b'))
    expect(plan.entries).toEqual([expect.objectContaining({ source: 'Helm', action: 'Install', name: 'podinfo-preview', version: '6.17.0' })])
    expect(sveltosPlanSummary(plan)).toBe('1 install')
  })

  it('says pending, never "no changes", when the report has no part for a configured feature', () => {
    const plan = readSveltosPlan(profile('team-quotas'), undefined)
    expect(plan.pending).toEqual(['Resources'])
    expect(sveltosPlanSummary(plan)).toBe('Plan pending')
  })

  it('describes what an unchanged report recorded without claiming the plan is current or complete', () => {
    const p = profile('podinfo-upgrade-preview')
    const target = spoke('spoke-b')
    const record = report('podinfo-upgrade-preview', target.name)!
    const unchanged = { ...record, status: { releaseReports: record.status!.releaseReports!.map(item => ({ ...item, action: 'No Action' })) } }
    const s = summary('podinfo-upgrade-preview', target.name)!
    expect(sveltosPlanSummary(readSveltosPlan(p, unchanged, target, s))).toBe('No changes reported')
    const stillPending = { ...p, spec: { ...p.spec, policyRefs: [{ kind: 'ConfigMap' }] } }
    expect(sveltosPlanSummary(readSveltosPlan(stillPending, unchanged))).toBe('Plan pending · No changes reported')

    const updated = { ...p, spec: { ...p.spec, tier: 150 } }
    const retrying = { ...s, status: { featureSummaries: [
      { featureID: 'Helm', status: 'Provisioning', consecutiveFailures: 2, failureMessage: 'chart could not be rendered' },
      { featureID: 'Resources', status: 'Failed', failureMessage: 'no longer configured' },
    ] } }
    const previous = readSveltosPlan(updated, unchanged, target, retrying)
    expect(sveltosPlanSummary(previous)).toBe('No changes reported · Computed for the previous profile spec · Plan may be partial (Helm failed)')
    expect(groupSveltosPlans([
      { target, plan: previous },
      { target, plan: readSveltosPlan(p, unchanged, target, s) },
    ])).toHaveLength(2)
  })

  it('does not describe an unrecognized action as unchanged', () => {
    const record = report('podinfo-upgrade-preview', 'spoke-b')!
    const unknown = { ...record, status: { releaseReports: record.status!.releaseReports!.map(item => ({ ...item, action: undefined })) } }
    expect(sveltosPlanSummary(readSveltosPlan(profile('podinfo-upgrade-preview'), unknown))).toBe('1 unrecognized action')
  })

  it('keeps actions from every report array after the sources are removed from the profile', () => {
    const record = report('podinfo-upgrade-preview', 'spoke-b')!
    const resource = (name: string) => ({ action: 'Delete', resource: { kind: 'ConfigMap', name } })
    const deletions = { ...record, status: {
      releaseReports: record.status!.releaseReports!.map(item => ({ ...item, action: 'Delete' })),
      helmResourceReports: [resource('rendered-by-helm')],
      resourceReports: [resource('raw-object')],
      kustomizeResourceReports: [resource('kustomized-object')],
    } }
    const p = { ...profile('podinfo-upgrade-preview'), spec: { syncMode: 'DryRun' } }
    const plan = readSveltosPlan(p, deletions)
    expect(plan.pending).toEqual([])
    expect(plan.entries.map(entry => entry.name)).toEqual(['podinfo-preview', 'rendered-by-helm', 'raw-object', 'kustomized-object'])
    expect(sveltosPlanSummary(plan)).toBe('4 deletes')
  })

  it('groups targets whose plans are identical', () => {
    const groups = groupSveltosPlans(['spoke-a', 'spoke-b'].map(target => ({ target, plan: readSveltosPlan(profile('podinfo-upgrade-preview'), report('podinfo-upgrade-preview', target)) })))
    expect(groups).toHaveLength(1)
    expect(groups[0].targets).toEqual(['spoke-a', 'spoke-b'])
  })
})

describe('drift', () => {
  const drift = (name: string, cluster: string, status?: string) => {
    const features = summary(name, cluster)?.status?.featureSummaries ?? []
    return features.map(f => sveltosFeatureDrift(status ? { ...f, status } : f)).find(Boolean)
  }

  it('reports the last drift and whether Sveltos reapplied the profile after it', () => {
    expect(drift('platform-guardrails', 'spoke-a')?.resources.map(r => `${r.kind} ${r.namespace}/${r.name}`)).toEqual(['ConfigMap platform-guardrails/guardrails'])
    expect(drift('platform-guardrails', 'spoke-a')?.reconciled).toBe(true)
    expect(drift('podinfo', 'spoke-a')).toBeUndefined()
  })

  it('does not call a drift reconciled while the feature is failing', () => {
    expect(drift('platform-guardrails', 'spoke-a', 'Failed')?.reconciled).toBe(false)
  })
})

describe('rollout position', () => {
  it('reads every summary of a settled fleet as current, including a copy with an empty selector', () => {
    for (const s of data.summaries) {
      const owner = [...data.profiles, ...data.namespacedProfiles].find(p => s.metadata.ownerReferences?.some(o => o.uid === p.metadata.uid))
      if (!owner || owner.metadata.name === 'canary-config') continue
      expect(sveltosRolloutPosition(owner, spoke(s.spec!.clusterName), s), s.metadata.name).toBe('current')
    }
  })

  it('reads a summary updated to an older spec as the previous version', () => {
    const p = profile('edge')
    const changed = { ...p, spec: { ...p.spec, tier: 150 } }
    expect(sveltosRolloutPosition(changed, spoke('spoke-a'), summary('edge', 'spoke-a'))).toBe('previous')
  })

  it('reads a cluster outside an active wave as waiting for a rollout slot', () => {
    const p = profile('canary-config')
    expect(p.status?.updatingClusters?.clusters?.map(c => c.name)).toEqual(['spoke-a'])
    expect(sveltosRolloutPosition(p, spoke('spoke-b'), summary('canary-config', 'spoke-b'))).toBe('waiting')
    expect(sveltosRolloutPosition(p, spoke('spoke-a'), summary('canary-config', 'spoke-a'))).toBe('current')
  })

  it.each([
    [undefined, undefined],
    [0, undefined],
    [2, undefined],
    ['50%', undefined],
    ['30%', 'waiting'],
    ['2', 'waiting'],
  ])('uses maxUpdate %s against all matching clusters to infer waiting', (maxUpdate, expected) => {
    const p = profile('canary-config')
    const configured = { ...p, spec: { ...p.spec, maxUpdate }, status: {
      ...p.status, matchingClusters: [spoke('spoke-a'), spoke('spoke-b'), spoke('spoke-c')],
    } }
    expect(sveltosRolloutPosition(configured, spoke('spoke-b'), summary('canary-config', 'spoke-b'))).toBe(expected)
  })

  it('keeps OneTime targets delivered when Sveltos retains their original spec', () => {
    const p = profile('edge')
    const target = spoke('spoke-a')
    const s = summary('edge', target.name)!
    const applied = { ...s, spec: { ...s.spec!, clusterProfileSpec: { ...s.spec?.clusterProfileSpec, syncMode: 'OneTime' } } }
    const edited = { ...p, spec: { ...p.spec, syncMode: 'OneTime', tier: 150 } }
    expect(sveltosRolloutPosition(edited, target, applied)).toBeUndefined()
    expect(readSveltosDelivery(edited, indexSveltosSummaries([applied])).rows.find(row => row.ref.name === target.name)?.state).toBe('delivered')
  })
})
