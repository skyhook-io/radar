import { describe, expect, it } from 'vitest'
import { getNetworkPolicyResourceTarget } from './navigation'

const coverage = (...policyKinds: { kind: string; group: string }[]) => ({ policyKinds })

describe('getNetworkPolicyResourceTarget', () => {
  it('routes a Calico policy to its API group instead of the native policy list', () => {
    expect(getNetworkPolicyResourceTarget(coverage({ kind: 'NetworkPolicy', group: 'projectcalico.org' }))).toEqual({
      kind: 'networkpolicies',
      group: 'projectcalico.org',
    })
  })

  it('uses the Calico kind when the policies are all global', () => {
    expect(getNetworkPolicyResourceTarget(coverage({ kind: 'GlobalNetworkPolicy', group: 'crd.projectcalico.org' }))).toEqual({
      kind: 'globalnetworkpolicies',
      group: 'crd.projectcalico.org',
    })
  })

  it('routes staged Kubernetes Calico policies to their exact API group', () => {
    expect(getNetworkPolicyResourceTarget(coverage({ kind: 'StagedKubernetesNetworkPolicy', group: 'crd.projectcalico.org' }))).toEqual({
      kind: 'stagedkubernetesnetworkpolicies',
      group: 'crd.projectcalico.org',
    })
  })

  it('routes Cilium policies to their own list', () => {
    expect(getNetworkPolicyResourceTarget(coverage({ kind: 'CiliumNetworkPolicy', group: 'cilium.io' }))).toEqual({
      kind: 'ciliumnetworkpolicies',
      group: 'cilium.io',
    })
  })

  it('keeps the native NetworkPolicy API group', () => {
    expect(getNetworkPolicyResourceTarget(coverage({ kind: 'NetworkPolicy', group: 'networking.k8s.io' }))).toEqual({
      kind: 'networkpolicies',
      group: 'networking.k8s.io',
    })
  })

  it('uses the generic resources view when the policies span several lists', () => {
    expect(getNetworkPolicyResourceTarget(coverage(
      { kind: 'NetworkPolicy', group: 'networking.k8s.io' },
      { kind: 'NetworkPolicy', group: 'crd.projectcalico.org' },
    ))).toBeUndefined()
  })

  it('uses the generic resources view when the Radar does not say which kinds it counted', () => {
    expect(getNetworkPolicyResourceTarget({})).toBeUndefined()
    expect(getNetworkPolicyResourceTarget(null)).toBeUndefined()
  })
})
