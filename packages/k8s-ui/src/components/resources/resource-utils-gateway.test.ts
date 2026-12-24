import { describe, expect, it } from 'vitest'
import { getCellFilterValue } from './resource-utils'
import {
  failingListeners, getBackendTLSPolicyStatus, getGatewayApiColumnValue, getListenerSetStatus,
  isListenerFailing, listenerProblems, policyFailures,
} from './resource-utils-gateway'

const GROUP = 'gateway.networking.k8s.io'
const cond = (type: string, status: string, reason = type, message = '') => ({ type, status, reason, message })
const object = (kind: string, spec: any, status?: any, apiVersion = `${GROUP}/v1`) => ({ apiVersion, kind, metadata: { name: 'x', namespace: 'shop' }, spec, status })

// As Envoy Gateway 1.10 writes them.
const working = { name: 'http', attachedRoutes: 1, conditions: [cond('Accepted', 'True'), cond('Programmed', 'True'), cond('ResolvedRefs', 'True'), cond('Conflicted', 'False', 'NoConflicts')] }
const noCertificate = {
  name: 'https', attachedRoutes: 0, conditions: [
    cond('ResolvedRefs', 'False', 'InvalidCertificateRef', 'Secret shop/store-tls does not exist.'),
    cond('Accepted', 'True'),
    cond('Programmed', 'False', 'ListenersNotValid', 'Listener is invalid, see other Conditions for details.'),
  ],
}

describe('listener failures', () => {
  it('finds a dead listener in a set whose own conditions are all True', () => {
    const set = object('ListenerSet', { listeners: [{ name: 'http' }, { name: 'https' }] }, { conditions: [cond('Accepted', 'True'), cond('Programmed', 'True')], listeners: [working, noCertificate] })
    expect(getListenerSetStatus(set)).toMatchObject({ text: 'Programmed', level: 'healthy' })
    expect(failingListeners(set)).toEqual([noCertificate])
    expect(failingListeners({ ...set, spec: { listeners: [{ name: 'http' }] } }), 'a removed listener').toEqual([])
  })

  it.each([
    ['an unresolved reference on a listener that is programmed', [cond('Programmed', 'True'), cond('ResolvedRefs', 'False', 'PartiallyInvalidCertificateRef')], false],
    ['a listener still being set up', [cond('Accepted', 'True'), cond('Programmed', 'False', 'Pending')], false],
    ['a refused listener', [cond('Accepted', 'False', 'TooManyListeners')], true],
    ['a conflicted listener', [cond('Conflicted', 'True', 'HostnameConflict')], true],
    ['an unresolved reference and nothing else, as Traefik writes it', [cond('ResolvedRefs', 'False', 'InvalidRouteKinds')], true],
    ['a listener with no conditions', [], false],
  ])('%s: failing = %s', (_name, conditions, failing) => {
    expect(isListenerFailing({ conditions })).toBe(failing)
  })

  // The list has no room for a note, so an old report must not reach it as a verdict.
  it('reads reports about an older spec as pending, in either direction', () => {
    const at = (kind: string, observedGeneration: number, status: 'True' | 'False') => {
      const conditions = [{ ...cond('Accepted', status, 'Whatever'), observedGeneration }, { ...cond('Programmed', status, 'Whatever'), observedGeneration }]
      const entry = { name: 'https', ancestorRef: { name: 'gw' }, conditions }
      return { ...object(kind, { listeners: [{ name: 'https', protocol: 'HTTPS', port: 443 }] }, { conditions, listeners: [entry], ancestors: [entry] }), metadata: { name: 'x', generation: 2 } }
    }
    for (const status of ['True', 'False'] as const) {
      expect(getListenerSetStatus(at('ListenerSet', 1, status))).toMatchObject({ text: 'Pending', level: 'unknown', reason: expect.stringContaining('generation 1, now 2') })
      expect(getBackendTLSPolicyStatus(at('BackendTLSPolicy', 1, status))).toMatchObject({ text: 'Pending', level: 'unknown', reason: expect.stringContaining('generation 1, now 2') })
    }
    expect(getGatewayApiColumnValue(at('ListenerSet', 1, 'False'), 'listeners')).toBe('HTTPS:443')
    expect(getGatewayApiColumnValue(at('ListenerSet', 2, 'False'), 'listeners')).toBe('1 failing · HTTPS:443')
    expect(getListenerSetStatus(at('ListenerSet', 2, 'True')).text).toBe('Programmed')
    expect(getBackendTLSPolicyStatus(at('BackendTLSPolicy', 2, 'False')).text).toBe('Whatever')
  })

  // An entry can outlive its controller, so one old report must not keep the policy pending for good.
  it.each([
    ['accepted, old accepted', 'Accepted (1/2)', 'unknown', '1 of 2 reports is from before the last edit'],
    ['accepted, old refused', 'Accepted (1/2)', 'unknown', '1 of 2 reports is from before the last edit'],
    ['accepted, old accepted, old refused', 'Accepted (1/3)', 'unknown', '2 of 3 reports are from before the last edit'],
    ['accepted, accepted, old refused', 'Accepted (2/3)', 'unknown', '1 of 3 reports is from before the last edit'],
    ['refused, old accepted', 'Invalid (1/2)', 'unhealthy', 'why'],
    ['refusedUnexplained, old accepted', 'PendingApproval (1/2)', 'unhealthy', ''],
    ['waiting, old accepted', 'Pending (1/2)', 'degraded', 'why'],
    ['old accepted, old refused', 'Pending (2/2)', 'unknown', 'Reported for an earlier version of this object (generation 1, now 2).'],
  ])('reads the reports "%s" as %s', (reports, text, level, reason) => {
    const conditions: Record<string, any> = { accepted: cond('Accepted', 'True'), refused: cond('Accepted', 'False', 'Invalid', 'why'), refusedUnexplained: cond('Accepted', 'False', 'PendingApproval'), waiting: cond('Accepted', 'False', 'Pending', 'why') }
    const ancestors = reports.split(', ').map((report, i) => ({
      ancestorRef: { name: `gw-${i}` }, conditions: [{ ...conditions[report.replace('old ', '')], observedGeneration: report.startsWith('old ') ? 1 : 2 }],
    }))
    expect(getBackendTLSPolicyStatus({ ...object('BackendTLSPolicy', {}, { ancestors }), metadata: { name: 'x', generation: 2 } })).toMatchObject({ text, level, reason })
  })

  it('says that the verdict is old when only another condition is current', () => {
    const conditions = [{ ...cond('Accepted', 'True'), observedGeneration: 1 }, { ...cond('ResolvedRefs', 'True'), observedGeneration: 2 }]
    expect(getBackendTLSPolicyStatus({ ...object('BackendTLSPolicy', {}, { ancestors: [{ ancestorRef: { name: 'gw' }, conditions }] }), metadata: { name: 'x', generation: 2 } }))
      .toMatchObject({ text: 'Pending', level: 'degraded', reason: 'Reported for an earlier version of this object (generation 1, now 2).' })
  })

  it('gives the cause and leaves out "see other conditions"', () => {
    expect(listenerProblems(noCertificate)).toEqual([{ type: 'ResolvedRefs', reason: 'InvalidCertificateRef', message: 'Secret shop/store-tls does not exist.' }])
  })

  it('uses Programmed when nothing else explains the failure', () => {
    expect(listenerProblems({ conditions: [cond('Accepted', 'True'), cond('Programmed', 'False', 'Invalid', 'no data plane')] }))
      .toEqual([{ type: 'Programmed', reason: 'Invalid', message: 'no data plane' }])
  })

  it('shows a conflict repeated in three conditions once', () => {
    const message = 'All listeners for a given port must use a compatible protocol'
    expect(listenerProblems({ conditions: [cond('Accepted', 'False', 'PortConflict', message), cond('Programmed', 'False', 'PortConflict', message), cond('Conflicted', 'True', 'PortConflict', message)] }))
      .toEqual([{ type: 'Conflicted', reason: 'PortConflict', message }])
  })
})

describe('ListenerSet status', () => {
  it.each([
    ['refused', [cond('Accepted', 'False', 'NotAllowed', 'no'), cond('Programmed', 'False', 'NotAllowed')], { text: 'Not Accepted', level: 'unhealthy', reason: 'NotAllowed: no' }],
    ['untouched since creation', [cond('Accepted', 'Unknown', 'Pending', 'Waiting for controller')], { text: 'Pending', level: 'unknown', reason: 'Waiting for controller' }],
    ['without conditions', undefined, { text: 'Not reported', level: 'unknown' }],
    ['accepted but not programmed', [cond('Accepted', 'True'), cond('Programmed', 'False', 'Invalid', 'bad')], { text: 'Not Programmed', level: 'degraded', reason: 'Invalid: bad' }],
    ['accepted, with nothing said about programming', [cond('Accepted', 'True')], { text: 'Accepted', level: 'degraded' }],
  ])('%s', (_name, conditions, expected) => {
    expect(getListenerSetStatus(object('ListenerSet', {}, { conditions }))).toMatchObject(expected)
  })
})

describe('policy failures', () => {
  const ancestor = (name: string, ...conditions: any[]) => ({ ancestorRef: { kind: 'Gateway', name, namespace: 'shop' }, controllerName: 'example.com/c', conditions })

  it('groups one failure reported by several Gateways, whichever condition comes first', () => {
    const message = 'Configmap billing-ca not found.'
    const accepted = cond('Accepted', 'False', 'NoValidCACertificate', message)
    const refs = cond('ResolvedRefs', 'False', 'InvalidCACertificateRef', message)
    expect(policyFailures({ status: { ancestors: [ancestor('front-door', refs, accepted), ancestor('admin', accepted, refs)] } }))
      .toEqual([{ type: 'Accepted', reason: 'NoValidCACertificate', message, ancestors: ['shop/front-door', 'shop/admin'] }])
  })

  it('keeps different failures apart and ignores a policy still settling', () => {
    expect(policyFailures({
      status: {
        ancestors: [
          ancestor('a', cond('Accepted', 'False', 'Conflicted')),
          ancestor('b', cond('Accepted', 'False', 'Invalid')),
          ancestor('c', cond('Accepted', 'False', 'Pending')),
        ],
      },
    }).map(f => [f.reason, f.ancestors])).toEqual([['Conflicted', ['shop/a']], ['Invalid', ['shop/b']]])
  })

  it('reads a policy nobody reported on as not reported', () => {
    expect(getBackendTLSPolicyStatus(object('BackendTLSPolicy', {}))).toMatchObject({ text: 'Not reported', level: 'unknown' })
  })
})

describe('list columns', () => {
  it('shows a ListenerSet', () => {
    const spec = { parentRef: { name: 'front-door', namespace: 'edge' }, listeners: [{ name: 'http', port: 80, protocol: 'HTTP' }, { name: 'https', port: 443, protocol: 'HTTPS' }] }
    const set = object('ListenerSet', spec, { listeners: [working, noCertificate] })
    expect(getGatewayApiColumnValue(set, 'gateway')).toBe('edge/front-door')
    expect(getGatewayApiColumnValue(set, 'listeners')).toBe('1 failing · HTTP:80, HTTPS:443')
    expect(getGatewayApiColumnValue(set, 'routes')).toBe('1')
    const untouched = object('ListenerSet', { ...spec, parentRef: { name: 'front-door' } })
    expect(getGatewayApiColumnValue(untouched, 'gateway')).toBe('front-door')
    expect(getGatewayApiColumnValue(untouched, 'routes')).toBe('-')
  })

  it.each([
    [{ wellKnownCACertificates: 'System' }, 'System trust store'],
    [{ wellKnownCACertificates: 'example.com/corporate-ca' }, 'example.com/corporate-ca'],
    [{ caCertificateRefs: [{ group: '', kind: 'ConfigMap', name: 'ca' }] }, 'ConfigMap/ca'],
    [{ caCertificateRefs: [{ group: '', kind: 'ConfigMap', name: 'ca' }, { group: '', kind: 'Secret', name: 'b' }] }, 'ConfigMap/ca +1'],
    [{}, 'Not set'],
  ])('shows the trusted CA %j as %s', (validation, expected) => {
    expect(getGatewayApiColumnValue(object('BackendTLSPolicy', { validation }), 'ca')).toBe(expected)
  })

  it('shows policy targets with the Service port name', () => {
    const targetRefs = [{ group: '', kind: 'Service', name: 'checkout', sectionName: 'https' }, { group: '', kind: 'Service', name: 'cart' }, { group: 'example.com', kind: 'Backend', name: 'ext' }]
    expect(getGatewayApiColumnValue(object('BackendTLSPolicy', { targetRefs }), 'targets')).toBe('checkout:https, cart, Backend.example.com/ext')
  })

  it('says "any" for a grant target without a name', () => {
    const grant = object('ReferenceGrant', {
      from: [{ group: GROUP, kind: 'HTTPRoute', namespace: 'web' }],
      to: [{ group: '', kind: 'Service' }, { group: '', kind: 'Secret', name: 'api-cert' }],
    }, undefined, `${GROUP}/v1beta1`)
    expect(getGatewayApiColumnValue(grant, 'from')).toBe('HTTPRoute in web')
    expect(getGatewayApiColumnValue(grant, 'to')).toBe('any Service, Secret/api-cert')
  })

  it('shows the group of a grant entry when it is not the one the kind belongs to', () => {
    const swapped = object('ReferenceGrant', {
      from: [{ group: '', kind: 'HTTPRoute', namespace: 'web' }, { group: 'example.com', kind: 'Edge', namespace: 'web' }],
      to: [{ group: GROUP, kind: 'Service' }, { group: 'core', kind: 'Secret', name: 'api-cert' }],
    })
    expect(getGatewayApiColumnValue(swapped, 'from')).toBe('HTTPRoute (core group) in web, Edge.example.com in web')
    expect(getGatewayApiColumnValue(swapped, 'to')).toBe(`any Service.${GROUP}, Secret.core/api-cert`)
  })

  it("sends the reader of a v1alpha2 BackendTLSPolicy to the YAML, where the values are", () => {
    const spec = { targetRef: { group: '', kind: 'Service', name: 'checkout' }, tls: { hostname: 'api.example.com', wellKnownCACerts: 'System' } }
    const cells = (apiVersion: string) => ['targets', 'hostname', 'ca', 'status'].map(c => getGatewayApiColumnValue(object('BackendTLSPolicy', spec, undefined, apiVersion), c))
    expect(cells(`${GROUP}/v1alpha2`)).toEqual(['See YAML', 'See YAML', 'See YAML', 'Not reported'])
    expect(cells(`${GROUP}/v1`)).toEqual(['-', '-', '-', 'Not reported'])
  })

  it('answers only for the exact group and kinds', () => {
    expect(getGatewayApiColumnValue(object('ListenerSet', {}, undefined, 'example.com/v1'), 'gateway')).toBeUndefined()
    expect(getGatewayApiColumnValue(object('XListenerSet', {}, undefined, 'gateway.networking.x-k8s.io/v1alpha1'), 'gateway')).toBeUndefined()
    expect(getGatewayApiColumnValue(object('Gateway', {}), 'listeners')).toBeUndefined()
  })

  it.each([undefined, {}, { targetRef: { kind: 'Service', name: 'old' } }])('survives the sparse spec %j', spec => {
    const columns = { ListenerSet: ['status', 'gateway', 'listeners', 'routes'], BackendTLSPolicy: ['status', 'targets', 'hostname', 'ca'], ReferenceGrant: ['from', 'to'] }
    for (const [kind, keys] of Object.entries(columns)) {
      for (const key of keys) expect(getCellFilterValue(object(kind, spec), key, kind), `${kind} ${key}`).toMatch(/^(-|Not set|Not reported)$/)
    }
  })
})
