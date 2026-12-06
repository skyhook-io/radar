import { describe, expect, it } from 'vitest'
import type { ResourceCoverage } from '../../types/resource-coverage'
import fixture from './fixtures/sveltos-v1.18-eks.json'
import {
  indexSveltosSummaries, readSveltosDelivery, sveltosClusterRef, type SveltosCluster, type SveltosProfile,
} from './sveltos'
import { explainSveltosTargeting, type SveltosCapiCluster, type SveltosSet } from './sveltos-why'

const [spokeA, spokeB] = fixture.clusters as SveltosCluster[]
const a = sveltosClusterRef('SveltosCluster', 'fleet', 'spoke-a')
const b = sveltosClusterRef('SveltosCluster', 'fleet', 'spoke-b')
const profiles = fixture.profiles as unknown as SveltosProfile[]
const base: SveltosProfile = { apiVersion: profiles[0].apiVersion, kind: 'ClusterProfile', metadata: { name: 'test' } }
const clusterScope = { type: 'cluster' } as const
const fleetScope = { type: 'namespaces', namespaces: { count: 1, names: ['fleet'] } } as const
const clusterCoverage: ResourceCoverage = { status: 'complete', scope: clusterScope, read: clusterScope, gaps: [] }
const fleetCoverage: ResourceCoverage = {
  status: 'complete', scope: { ...fleetScope, namespaces: { count: 1, names: ['fleet'] } },
  read: { ...fleetScope, namespaces: { count: 1, names: ['fleet'] } }, gaps: [],
}

describe('Sveltos targeting', () => {
  it('explains prod-only on the EKS fixture clause by clause', () => {
    const prod = profiles.find(profile => profile.metadata.name === 'prod-only')!
    const result = explainSveltosTargeting(prod, a, { registration: spokeA })
    expect(result).toMatchObject({ verdict: 'no-match', recorded: 'no-match', reason: 'Selector env In [prod] · cluster has env=demo' })
    expect(result.checks).toContainEqual({ result: 'match', text: 'Selector region Exists · cluster has region=us-east-1' })
  })

  it('uses the EKS ClusterSet selection and ignores candidates the set did not select', () => {
    const profile = profiles.find(profile => profile.metadata.name === 'tier1-observability')!
    const sets = fixture.clusterSets as SveltosSet[]
    expect(explainSveltosTargeting(profile, a, { registration: spokeA, sets })).toMatchObject({
      verdict: 'match', recorded: 'match', reason: 'ClusterSet tier-1 selected this cluster',
    })
    expect(explainSveltosTargeting(profile, b, { registration: spokeB, sets })).toMatchObject({
      verdict: 'no-match', reason: 'ClusterSet tier-1 did not select this cluster',
    })
    expect(explainSveltosTargeting(profile, b, {})).toMatchObject({ verdict: 'unknown', reason: "Radar couldn't read ClusterSet tier-1" })
    expect(explainSveltosTargeting(profile, b, { sets: [], setCoverage: clusterCoverage })).toMatchObject({
      verdict: 'no-match', reason: 'ClusterSet tier-1 was not found',
    })
  })

  it.each([
    ['In', 'env', ['demo'], 'match'],
    ['In', 'env', ['prod'], 'no-match'],
    ['NotIn', 'env', ['prod'], 'match'],
    ['NotIn', 'env', ['demo'], 'no-match'],
    ['NotIn', 'missing', ['prod'], 'match'],
    ['Exists', 'env', [], 'match'],
    ['Exists', 'missing', [], 'no-match'],
    ['DoesNotExist', 'env', [], 'no-match'],
    ['DoesNotExist', 'missing', [], 'match'],
  ] as const)('applies %s for %s with %j', (operator, key, values, verdict) => {
    const profile = { ...base, spec: { clusterSelector: { matchExpressions: [{ operator, key, values: [...values] }] } } }
    expect(explainSveltosTargeting(profile, a, { registration: spokeA }).verdict).toBe(verdict)
  })

  it('uses AND across matchLabels and matchExpressions and distinguishes unread from absent labels', () => {
    const profile = { ...base, spec: { clusterSelector: {
      matchLabels: { env: 'prod' }, matchExpressions: [{ key: 'region', operator: 'Exists' }],
    } } }
    expect(explainSveltosTargeting(profile, a, { registration: spokeA }).verdict).toBe('no-match')
    expect(explainSveltosTargeting(profile, a, {}).verdict).toBe('unknown')
    const { labels: _labels, ...metadata } = spokeA.metadata
    expect(explainSveltosTargeting(profile, a, { registration: { ...spokeA, metadata } }).reason).toContain('cluster has no env label')
  })

  it('matches an explicit reference independently of selector readiness and registration access', () => {
    const profile = { ...base, spec: { clusterRefs: [a], clusterSelector: { matchLabels: { env: 'demo' } } } }
    expect(explainSveltosTargeting(base, a, {})).toMatchObject({ verdict: 'no-match', reason: 'Empty selector matches no clusters' })
    expect(explainSveltosTargeting(profile, a, {})).toMatchObject({ verdict: 'match', reason: 'Cluster is explicitly referenced' })
    expect(explainSveltosTargeting(profile, a, { registration: { ...spokeA, status: {} } }).verdict).toBe('match')
    expect(explainSveltosTargeting(profile, sveltosClusterRef('Cluster', a.namespace, a.name), {}).verdict).toBe('unknown')
    expect(explainSveltosTargeting({ ...base, spec: { clusterRefs: [a] } },
      sveltosClusterRef('Cluster', a.namespace, a.name), {}).verdict).toBe('no-match')
  })

  it('restricts Profile matches and set lookups to the Profile namespace', () => {
    const profile: SveltosProfile = { ...base, kind: 'Profile', metadata: { ...base.metadata, namespace: 'fleet' }, spec: { setRefs: ['test'] } }
    const set: SveltosSet = {
      apiVersion: a.apiVersion, kind: 'Set', metadata: { name: 'test', namespace: 'other' },
      status: { selectedClusterRefs: [a] },
    }
    expect(explainSveltosTargeting(profile, a, { sets: [set], setCoverage: fleetCoverage })).toMatchObject({
      verdict: 'no-match', reason: 'Set fleet/test was not found',
    })
    const options = { sets: [{ ...set, metadata: { ...set.metadata, namespace: 'fleet' } }] }
    expect(explainSveltosTargeting(profile, a, options).verdict).toBe('match')
    const outside = { ...a, namespace: 'other' }
    expect(explainSveltosTargeting({ ...profile, spec: { clusterRefs: [outside] } }, outside, options)).toMatchObject({
      verdict: 'no-match', reason: 'Profile only targets clusters in fleet · this cluster is in other',
    })
    for (const namespace of ['', 'other']) {
      expect(explainSveltosTargeting({ ...profile, spec: { clusterRefs: [{ ...a, namespace }] } }, a, {})).toMatchObject({
        verdict: 'match', reason: 'Cluster is explicitly referenced',
      })
    }
  })

  it('accounts for observed dependents without assuming automatic dependency deployment is enabled', () => {
    const dependent = {
      ...base, metadata: { name: 'dependent' }, spec: { dependsOn: [base.metadata.name] }, status: { matchingClusters: [a] },
    }
    const relatedProfiles = [dependent]
    const recorded = { ...base, status: { matchingClusters: [a] } }
    expect(explainSveltosTargeting(recorded, a, { relatedProfiles })).toMatchObject({
      verdict: 'unknown', recorded: 'match', disagreement: false,
      reason: expect.stringContaining('dependent depends on this profile and targets this cluster'),
    })
    expect(explainSveltosTargeting(base, a, { relatedProfiles, autoDeployDependencies: true }).verdict).toBe('match')
    expect(explainSveltosTargeting(base, a, { relatedProfiles, autoDeployDependencies: false }).verdict).toBe('no-match')
    expect(explainSveltosTargeting(base, b, { relatedProfiles }).verdict).toBe('no-match')
    expect(explainSveltosTargeting(base, a, {
      relatedProfiles: [{ ...dependent, kind: 'Profile', metadata: { ...dependent.metadata, namespace: 'fleet' } }],
    }).verdict).toBe('no-match')
  })

  it('uses readiness and deletion for selectors while preserving matches during connection loss', () => {
    const profile = { ...base, spec: { clusterSelector: { matchLabels: { env: 'demo' } } } }
    expect(explainSveltosTargeting(profile, a, { registration: { ...spokeA, status: {} } }).reason).toBe('Cluster is not ready')
    expect(explainSveltosTargeting(profile, a, { registration: {
      ...spokeA, metadata: { ...spokeA.metadata, deletionTimestamp: '2026-12-05T12:00:00Z' },
    } }).reason).toBe('Cluster is being deleted')
    expect(explainSveltosTargeting(profile, a, { registration: {
      ...spokeA, status: { ...spokeA.status, connectionStatus: 'Down' }, spec: { paused: true },
    } })).toMatchObject({ verdict: 'match', clusterPaused: true, disconnected: true })
  })

  it('evaluates Cluster API initialization and selective onboarding when the controller setting is known', () => {
    const ref = sveltosClusterRef('Cluster', 'fleet', 'capi')
    const registration: SveltosCapiCluster = {
      apiVersion: 'cluster.x-k8s.io/v1beta2', kind: 'Cluster',
      metadata: { namespace: ref.namespace, name: ref.name, labels: { env: 'demo' }, annotations: { onboard: '' } },
      status: { conditions: [{ type: 'ControlPlaneInitialized', status: 'True' }] },
    }
    const profile = { ...base, spec: { clusterSelector: { matchLabels: { env: 'demo' } } } }
    expect(explainSveltosTargeting(profile, ref, { registration }).verdict).toBe('unknown')
    expect(explainSveltosTargeting(profile, ref, { registration, capiOnboardAnnotation: 'onboard' }).verdict).toBe('match')
    expect(explainSveltosTargeting(profile, ref, { registration, capiOnboardAnnotation: 'other' }).reason).toBe('Cluster lacks onboarding annotation other')
    expect(explainSveltosTargeting(profile, ref, {
      registration: { ...registration, status: { initialization: { controlPlaneInitialized: true } } }, capiOnboardAnnotation: '',
    }).verdict).toBe('match')
    expect(explainSveltosTargeting(profile, ref, { registration: { ...registration, status: {} } }).verdict).toBe('no-match')
    expect(explainSveltosTargeting(profile, ref, {
      registration: { ...registration, apiVersion: 'cluster.x-k8s.io/v1beta1', status: {} },
    }).verdict).toBe('unknown')
  })

  it('compares both directions of disagreement and carries the existing delivery answer', () => {
    const profile = profiles.find(profile => profile.metadata.name === 'podinfo-monitoring')!
    const index = indexSveltosSummaries(fixture.summaries as unknown as Parameters<typeof indexSveltosSummaries>[0])
    const delivery = readSveltosDelivery(profile, index, fleetCoverage).rows.find(row => row.ref.name === b.name)
    const altered = { ...profile, spec: { clusterSelector: { matchLabels: { env: 'prod' } } } }
    expect(explainSveltosTargeting(altered, b, { registration: spokeB, delivery })).toMatchObject({
      verdict: 'no-match', recorded: 'match', disagreement: true, delivery: { state: 'blocked' },
    })
    expect(explainSveltosTargeting({ ...profile, status: {} }, b, { registration: spokeB })).toMatchObject({
      verdict: 'match', recorded: 'no-match', disagreement: true,
    })
    const paused = profiles.find(item => item.metadata.name === 'experimental-flags')!
    expect(explainSveltosTargeting(paused, a, { registration: spokeA })).toMatchObject({
      verdict: 'match', recorded: 'not-evaluated', disagreement: false, profilePaused: true,
    })
  })
})
