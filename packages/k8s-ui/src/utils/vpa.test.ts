import { describe, expect, it } from 'vitest'
import { formatVPATarget, vpaRecommendedTargets, vpaTargetRef, vpaTargetRequests } from './vpa'

const vpa = (targetRef: any) => ({ metadata: { namespace: 'shop' }, spec: { targetRef } })

describe('vpaTargetRef', () => {
  it('fills a built-in target group when targetRef has no apiVersion', () => {
    expect(vpaTargetRef(vpa({ kind: 'Deployment', name: 'web' }))).toEqual({ kind: 'Deployment', group: 'apps', namespace: 'shop', name: 'web' })
  })
  it('keeps a CRD target group', () => {
    expect(vpaTargetRef(vpa({ apiVersion: 'postgresql.cnpg.io/v1', kind: 'Cluster', name: 'db' }))).toEqual({ kind: 'Cluster', group: 'postgresql.cnpg.io', namespace: 'shop', name: 'db' })
  })
})

describe('vpaTargetRequests', () => {
  it('reads each pod template container', () => {
    const deploy = { apiVersion: 'apps/v1', kind: 'Deployment', spec: { template: { spec: { containers: [
      { name: 'app', resources: { requests: { cpu: '100m', memory: '128Mi' } } },
      { name: 'sidecar' },
    ] } } } }
    expect(vpaTargetRequests(deploy)).toEqual({ app: { cpu: '100m', memory: '128Mi' }, sidecar: {} })
  })
  it('reads init containers, where sidecars live', () => {
    const deploy = { apiVersion: 'apps/v1', kind: 'Deployment', spec: { template: { spec: {
      initContainers: [{ name: 'log-agent', restartPolicy: 'Always', resources: { requests: { cpu: '20m' } } }],
      containers: [{ name: 'app' }],
    } } } }
    expect(vpaTargetRequests(deploy)).toEqual({ 'log-agent': { cpu: '20m' }, app: {} })
  })
  it('reads a CloudNativePG Cluster as its postgres container', () => {
    const pg = { apiVersion: 'postgresql.cnpg.io/v1', kind: 'Cluster', spec: { resources: { requests: { cpu: '250m', memory: '512Mi' } } } }
    expect(vpaTargetRequests(pg)).toEqual({ postgres: { cpu: '250m', memory: '512Mi' } })
  })
  it('is unknown for a Rollout that references its template elsewhere', () => {
    expect(vpaTargetRequests({ apiVersion: 'argoproj.io/v1alpha1', kind: 'Rollout', spec: { workloadRef: { kind: 'Deployment', name: 'web' } } })).toBeUndefined()
  })
  it('is unknown without a target', () => {
    expect(vpaTargetRequests(undefined)).toBeUndefined()
  })
})

describe('vpaRecommendedTargets', () => {
  it('maps each container to its target', () => {
    const vpa = { status: { recommendation: { containerRecommendations: [
      { containerName: 'app', target: { cpu: '23m', memory: '351198544' }, upperBound: { cpu: '1' } },
      { containerName: 'empty', target: {} },
      { containerName: 'idle' },
    ] } } }
    expect(vpaRecommendedTargets(vpa)).toEqual({ app: { cpu: '23m', memory: '351198544' } })
  })
  it('is empty before the recommender reports', () => {
    expect(vpaRecommendedTargets({ status: {} })).toEqual({})
  })
})

describe('formatVPATarget', () => {
  it('uses the units of the rightsizing rows', () => {
    expect(formatVPATarget('cpu', '23m')).toBe('23m')
    expect(formatVPATarget('cpu', '0.12')).toBe('120m')
    expect(formatVPATarget('cpu', '100u')).toBe('<1m')
    expect(formatVPATarget('cpu', '1388m')).toBe('1.39')
    expect(formatVPATarget('memory', '262144k')).toBe('250Mi')
    expect(formatVPATarget('memory', '1610612736')).toBe('1.50Gi')
  })
  it('keeps a value it cannot read as written', () => {
    expect(formatVPATarget('memory', 'lots')).toBe('lots')
  })
})
