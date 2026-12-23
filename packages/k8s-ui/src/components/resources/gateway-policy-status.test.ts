import { describe, expect, it } from 'vitest'
import { getGatewayPolicyStatus } from './gateway-policy-status'
import { getGenericResourceStatus } from './generic-status'
import { policyFailures } from './resource-utils-gateway'

const cond = (type: string, status: string, reason?: string, message?: string) => ({ type, status, reason, message })
const policy = (...ancestors: any[]) => ({ status: { ancestors } })
const anc = (...conditions: any[]) => ({ ancestorRef: { kind: 'Gateway', name: 'gw' }, conditions })

describe('Gateway API PolicyStatus', () => {
  it('gives the page a reason for every ancestor the badge counts as failed', () => {
    const p = policy(
      anc(cond('Accepted', 'False', 'Invalid')),
      anc(cond('Accepted', 'True'), cond('Programmed', 'False', 'ResourceNotFound')),
      anc(cond('Accepted', 'True'), cond('ResolvedRefs', 'False')),
      anc(cond('Accepted', 'False', 'Reconciling')),
      anc(cond('Accepted', 'True')),
    )
    expect(getGatewayPolicyStatus(p)).toMatchObject({ text: '3/5 failed' })
    expect(policyFailures(p).map(f => f.reason)).toEqual(['Invalid', 'ResourceNotFound', 'ResolvedRefs=False'])
  })

  // Taken from a live EnvoyPatchPolicy. The controller accepted the policy and
  // then could not apply it. Read positives-first — the way the generic ladder
  // resolves conditions — this object is healthy, which is the whole reason it
  // gets its own reader.
  it('reports the failure on a policy that was accepted and then not applied', () => {
    const p = policy(anc(cond('Accepted', 'True', 'Accepted'), cond('Programmed', 'False', 'ResourceNotFound')))
    expect(getGatewayPolicyStatus(p)).toMatchObject({ text: 'ResourceNotFound', tone: 'unhealthy' })
  })

  it('reports a plain accepted policy as healthy', () => {
    expect(getGatewayPolicyStatus(policy(anc(cond('Accepted', 'True', 'Accepted')))))
      .toMatchObject({ text: 'Accepted', tone: 'healthy' })
  })

  it('reports a rejected policy with the controller reason', () => {
    expect(getGatewayPolicyStatus(policy(anc(cond('Accepted', 'False', 'Conflicted')))))
      .toMatchObject({ text: 'Conflicted', tone: 'unhealthy' })
  })

  it('falls back to the condition type when the controller gave no reason', () => {
    expect(getGatewayPolicyStatus(policy(anc(cond('Accepted', 'False')))))
      .toMatchObject({ text: 'Not Accepted', tone: 'unhealthy' })
  })

  // Envoy Gateway publishes this combination. A positives-first read returns
  // healthy and the warning never surfaces.
  it('does not let an accepted policy hide a warning', () => {
    const p = policy(anc(cond('Accepted', 'True'), cond('Warning', 'True', 'ShadowedRules')))
    expect(getGatewayPolicyStatus(p)).toMatchObject({ text: 'ShadowedRules', tone: 'degraded' })
  })

  // Accepted=False reads as "Not Accepted"; Warning=True means there IS a
  // warning, so the same construction would invert it.
  it('names a reason-less warning after the condition, not its negation', () => {
    const p = policy(anc(cond('Accepted', 'True'), cond('Warning', 'True')))
    expect(getGatewayPolicyStatus(p)).toMatchObject({ text: 'Warning', tone: 'degraded' })
  })

  it('carries the controller message as the tooltip reason', () => {
    const p = policy(anc(cond('Accepted', 'False', 'Invalid', 'spec.targetRef.kind is not supported')))
    expect(getGatewayPolicyStatus(p)?.reason).toBe('spec.targetRef.kind is not supported')
  })
})

describe('aggregating across ancestors', () => {
  // A policy may attach to several Gateways with different outcomes. Collapsing
  // to a bare "Accepted" would hide the one that rejected it.
  it('reports a failure anywhere, and how widespread it is', () => {
    const p = policy(
      anc(cond('Accepted', 'True')),
      anc(cond('Accepted', 'False', 'NotAllowed')),
      anc(cond('Accepted', 'True')),
    )
    expect(getGatewayPolicyStatus(p)).toMatchObject({ text: 'NotAllowed (1/3)', tone: 'unhealthy' })
  })

  it('does not add a count when the policy attaches to one ancestor', () => {
    expect(getGatewayPolicyStatus(policy(anc(cond('Accepted', 'False', 'NotAllowed'))))?.text)
      .toBe('NotAllowed')
  })

  // Absence is not acceptance: an ancestor the controller has not answered for
  // must not be counted as healthy just because its sibling was.
  it('does not read an ancestor with no verdict as accepted', () => {
    const p = policy(anc(cond('Accepted', 'True')), anc())
    expect(getGatewayPolicyStatus(p)).toMatchObject({ text: 'Pending (1/2)', tone: 'degraded' })
  })

  it('treats Unknown as undecided rather than as failure', () => {
    const p = policy(anc(cond('Accepted', 'Unknown', 'Pending')))
    expect(getGatewayPolicyStatus(p)).toMatchObject({ tone: 'degraded' })
  })

  // One slot for both kinds of problem showed the warning's reason next to the
  // failure's count and tone — the operator reads the warning as the failure.
  it('reports the failure, not an earlier warning, when both are present', () => {
    const p = policy(
      anc(cond('Accepted', 'True'), cond('Warning', 'True', 'ShadowedRules')),
      anc(cond('Accepted', 'False', 'NotAllowed')),
    )
    expect(getGatewayPolicyStatus(p)).toMatchObject({ text: 'NotAllowed (1/2)', tone: 'unhealthy' })
  })

  it('still reports the warning when nothing failed', () => {
    const p = policy(
      anc(cond('Accepted', 'True'), cond('Warning', 'True', 'ShadowedRules')),
      anc(cond('Accepted', 'True')),
    )
    expect(getGatewayPolicyStatus(p)).toMatchObject({ text: 'ShadowedRules (1/2)', tone: 'degraded' })
  })

  it('is healthy only when every ancestor accepted', () => {
    expect(getGatewayPolicyStatus(policy(anc(cond('Accepted', 'True')), anc(cond('Accepted', 'True')))))
      .toMatchObject({ text: 'Accepted', tone: 'healthy' })
  })
})

describe('shapes that are not a verdict', () => {
  // Yields nothing rather than a verdict, so a policy that also publishes
  // top-level conditions still gets read from those.
  it('declines to judge a policy that attaches to nothing', () => {
    expect(getGatewayPolicyStatus(policy())).toBeNull()
  })

  it('ignores malformed ancestors rather than throwing', () => {
    expect(() => getGatewayPolicyStatus({ status: { ancestors: [null, 'nope', 42] } })).not.toThrow()
    expect(() => getGatewayPolicyStatus({ status: { ancestors: [{ conditions: 'nope' }] } })).not.toThrow()
  })

  it('yields nothing when ancestors is absent or not an array', () => {
    expect(getGatewayPolicyStatus({ status: { conditions: [] } })).toBeNull()
    expect(getGatewayPolicyStatus({ status: { ancestors: {} } })).toBeNull()
    expect(getGatewayPolicyStatus({ status: {} })).toBeNull()
  })
})

describe('wiring into the generic ladder', () => {
  it('resolves a policy through its own reader', () => {
    const p = policy(anc(cond('Accepted', 'True', 'Accepted'), cond('Programmed', 'False', 'ResourceNotFound')))
    expect(getGenericResourceStatus(p)).toMatchObject({ text: 'ResourceNotFound', tone: 'unhealthy' })
  })

  // The dispatch is on shape, so it must not intercept an ordinary resource.
  it('leaves a resource with top-level conditions alone', () => {
    const r = { status: { conditions: [{ type: 'Ready', status: 'True' }] } }
    expect(getGenericResourceStatus(r)).toMatchObject({ text: 'Ready', tone: 'healthy' })
  })

  it('leaves a phase-based resource alone', () => {
    expect(getGenericResourceStatus({ status: { phase: 'Running' } })).toMatchObject({ text: 'Running', tone: 'healthy' })
  })
})

describe('condition vocabulary beyond Accepted', () => {
  // GKE reports attachment with its own condition; Gateway API's
  // BackendTLSPolicy requires ResolvedRefs as well as Accepted.
  it.each([
    ['Attached', 'InvalidTarget'],
    ['ResolvedRefs', 'InvalidCACertificateRef'],
    ['Programmed', 'ResourceNotFound'],
  ])('treats %s=False as a failure', (type, reason) => {
    const p = policy(anc(cond('Accepted', 'True'), cond(type, 'False', reason)))
    expect(getGatewayPolicyStatus(p)).toMatchObject({ text: reason, tone: 'unhealthy' })
  })

  // GEP-713 lists Reconciling as a legitimate state on the way to being
  // applied. Painting ordinary convergence red teaches operators to ignore red.
  it.each(['Reconciling', 'Pending'])('treats %s as in-flight, not failed', reason => {
    const p = policy(anc(cond('Accepted', 'True'), cond('Programmed', 'False', reason)))
    expect(getGatewayPolicyStatus(p)).toMatchObject({ text: reason, tone: 'degraded' })
  })

  it('reports a failure that follows a condition still settling, as the page does', () => {
    const p = policy(anc(cond('Accepted', 'False', 'Pending'), cond('ResolvedRefs', 'False', 'InvalidKind')))
    expect(getGatewayPolicyStatus(p)).toMatchObject({ text: 'InvalidKind', tone: 'unhealthy' })
    expect(policyFailures(p).map(f => f.reason)).toEqual(['InvalidKind'])
  })

  // GKE's healthy shape carries no Accepted condition at all. Checking only
  // Accepted read it as pending, which is a policy that works reported amber.
  it('accepts a verdict that is not spelled Accepted', () => {
    expect(getGatewayPolicyStatus(policy(anc(cond('Attached', 'True')))))
      .toMatchObject({ text: 'Attached', tone: 'healthy' })
    expect(getGatewayPolicyStatus(policy(anc(cond('Programmed', 'True')))))
      .toMatchObject({ text: 'Programmed', tone: 'healthy' })
  })

  // Refs resolving is a precondition, not a statement that the policy applies.
  it('does not treat ResolvedRefs alone as a verdict', () => {
    expect(getGatewayPolicyStatus(policy(anc(cond('ResolvedRefs', 'True')))))
      .toMatchObject({ tone: 'degraded' })
  })

  it('does not read a partially applied policy as success', () => {
    const p = policy(anc(cond('Accepted', 'True'), cond('Programmed', 'True', 'PartiallyProgrammed')))
    expect(getGatewayPolicyStatus(p)).toMatchObject({ text: 'PartiallyProgrammed', tone: 'degraded' })
  })

  // Reporting the first reason with a count claims every ancestor failed that
  // way. When they differ, say how many failed instead of guessing why.
  it('does not attribute one ancestor\'s reason to another', () => {
    const p = policy(
      anc(cond('Accepted', 'False', 'NotAllowed')),
      anc(cond('Accepted', 'False', 'ResourceNotFound')),
      anc(cond('Accepted', 'True')),
    )
    expect(getGatewayPolicyStatus(p)).toMatchObject({ text: '2/3 failed', tone: 'unhealthy' })
  })

  // The badge says "2/3 failed"; the tooltip must say which Gateway failed
  // how, or the operator digs through raw status for the names.
  it('names each failed ancestor and its reason in the tooltip', () => {
    const p = policy(
      { ancestorRef: { kind: 'Gateway', namespace: 'team-a', name: 'gw-a' }, conditions: [cond('Accepted', 'False', 'NotAllowed')] },
      { ancestorRef: { kind: 'Gateway', name: 'gw-b' }, conditions: [cond('Accepted', 'False', 'ResourceNotFound')] },
      anc(cond('Accepted', 'True')),
    )
    expect(getGatewayPolicyStatus(p)).toMatchObject({
      text: '2/3 failed',
      tone: 'unhealthy',
      reason: 'team-a/gw-a: NotAllowed; gw-b: ResourceNotFound',
    })
  })

  // GEP-713 keys ancestor status on ancestorRef + controllerName: the same
  // Gateway appears once per controller, and a bare ns/name label would
  // attribute both verdicts to one indistinguishable thing.
  it('tells colliding labels apart by controller', () => {
    const p = policy(
      { ancestorRef: { namespace: 'team-a', name: 'gw' }, controllerName: 'ctrl-a.example', conditions: [cond('Accepted', 'False', 'NotAllowed')] },
      { ancestorRef: { namespace: 'team-a', name: 'gw' }, controllerName: 'ctrl-b.example', conditions: [cond('Accepted', 'False', 'ResourceNotFound')] },
    )
    expect(getGatewayPolicyStatus(p)?.reason)
      .toBe('team-a/gw (ctrl-a.example): NotAllowed; team-a/gw (ctrl-b.example): ResourceNotFound')
  })

  // sectionName and a non-Gateway kind are part of the identity and short
  // enough to always carry.
  it('carries section and kind in the label', () => {
    const p = policy(
      { ancestorRef: { namespace: 'team-a', name: 'gw', sectionName: 'tls' }, conditions: [cond('Accepted', 'False', 'NotAllowed')] },
      { ancestorRef: { kind: 'Service', namespace: 'team-a', name: 'svc' }, conditions: [cond('Accepted', 'False', 'ResourceNotFound')] },
    )
    expect(getGatewayPolicyStatus(p)?.reason)
      .toBe('team-a/gw:tls: NotAllowed; Service team-a/svc: ResourceNotFound')
  })

  // The collision that qualifies a controller may be with an ancestor that
  // SUCCEEDED: two controllers on one Gateway, one failing, must still say
  // which one failed.
  it('names the controller when the collision is with a successful ancestor', () => {
    const p = policy(
      { ancestorRef: { namespace: 'team-a', name: 'gw' }, controllerName: 'ctrl-a.example', conditions: [cond('Accepted', 'False', 'NotAllowed')] },
      { ancestorRef: { namespace: 'team-a', name: 'gw' }, controllerName: 'ctrl-b.example', conditions: [cond('Accepted', 'True')] },
      { ancestorRef: { name: 'gw-b' }, conditions: [cond('Accepted', 'False', 'ResourceNotFound')] },
    )
    expect(getGatewayPolicyStatus(p)?.reason)
      .toBe('team-a/gw (ctrl-a.example): NotAllowed; gw-b: ResourceNotFound')
  })

  // group and port are part of the composite key too: entries differing only
  // by them must not render identically.
  it('carries group and port in the label', () => {
    const p = policy(
      { ancestorRef: { group: 'multicluster.x-k8s.io', kind: 'ServiceImport', namespace: 'team-a', name: 'svc' }, conditions: [cond('Accepted', 'False', 'NotAllowed')] },
      { ancestorRef: { namespace: 'team-a', name: 'gw', port: 443 }, conditions: [cond('Accepted', 'False', 'ResourceNotFound')] },
    )
    expect(getGatewayPolicyStatus(p)?.reason)
      .toBe('ServiceImport.multicluster.x-k8s.io team-a/svc: NotAllowed; team-a/gw:443: ResourceNotFound')
  })

  // Reasons may be 1024 chars and foreign CRDs need not honor the 16-ancestor
  // cap, so the list is bounded rather than trusted.
  it('caps the tooltip detail list', () => {
    const p = policy(
      ...[1, 2, 3, 4, 5, 6].map(i => ({
        ancestorRef: { name: `gw-${i}` },
        conditions: [cond('Accepted', 'False', `R${i}`)],
      })),
    )
    expect(getGatewayPolicyStatus(p)?.reason).toBe('gw-1: R1; gw-2: R2; gw-3: R3; gw-4: R4; +2 more')
  })

  it('keeps the reason when every failure agrees', () => {
    const p = policy(anc(cond('Accepted', 'False', 'NotAllowed')), anc(cond('Accepted', 'False', 'NotAllowed')))
    expect(getGatewayPolicyStatus(p)).toMatchObject({ text: 'NotAllowed (2/2)', tone: 'unhealthy' })
  })
})

describe('policies that also publish top-level conditions', () => {
  // GCPBackendPolicy declares both status.ancestors and status.conditions.
  // Dispatching on the shape alone suppressed the conditions entirely.
  it('falls back to top-level conditions when the ancestors say nothing', () => {
    const dual = { status: { ancestors: [], conditions: [{ type: 'Ready', status: 'False', reason: 'Invalid' }] } }
    expect(getGenericResourceStatus(dual)).toMatchObject({ text: 'Invalid', tone: 'unhealthy' })
  })

  it('still prefers a verdict the ancestors did give', () => {
    const dual = {
      status: {
        ancestors: [{ conditions: [cond('Accepted', 'False', 'NotAllowed')] }],
        conditions: [{ type: 'Ready', status: 'True' }],
      },
    }
    expect(getGenericResourceStatus(dual)).toMatchObject({ text: 'NotAllowed', tone: 'unhealthy' })
  })
})

