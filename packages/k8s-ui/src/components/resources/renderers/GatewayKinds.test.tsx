// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { ConditionsSection } from '../../ui/drawer-components'
import { BackendTLSPolicyRenderer } from './BackendTLSPolicyRenderer'
import { GatewayRenderer } from './GatewayRenderer'
import { ListenerSetRenderer } from './ListenerSetRenderer'
import { ReferenceGrantRenderer } from './ReferenceGrantRenderer'

const GROUP = 'gateway.networking.k8s.io'
const cond = (type: string, status: string, reason = type, message = '', observedGeneration = 1) => ({ type, status, reason, message, observedGeneration })

let root: ReturnType<typeof createRoot>
let host: HTMLDivElement
const onNavigate = vi.fn()
beforeEach(() => {
  Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })
  host = document.createElement('div'); document.body.append(host); root = createRoot(host); onNavigate.mockClear()
})
afterEach(() => { act(() => root.unmount()); host.remove() })
const render = (node: React.ReactNode) => { act(() => root.render(node)); return host.textContent || '' }
const button = (name: string) => [...host.querySelectorAll('button')].find(b => b.getAttribute('aria-label')?.endsWith(name) || b.textContent === name)
const follow = (name: string) => { expect(button(name), `link to ${name}`).toBeDefined(); act(() => button(name)!.click()); return onNavigate.mock.lastCall![0] }

const http = { name: 'http', port: 80, protocol: 'HTTP' }
const https = { name: 'https', port: 443, protocol: 'HTTPS', tls: { certificateRefs: [{ name: 'store-tls', namespace: 'certs' }] } }
const workingStatus = { name: 'http', attachedRoutes: 2, conditions: [cond('Accepted', 'True'), cond('Programmed', 'True')] }
const deadStatus = {
  name: 'https', attachedRoutes: 0, conditions: [
    cond('Accepted', 'True'), cond('ResolvedRefs', 'False', 'InvalidCertificateRef', 'Secret certs/store-tls does not exist.'),
    cond('Programmed', 'False', 'ListenersNotValid', 'see other Conditions'),
  ],
}

describe('listener cards on a Gateway', () => {
  const gateway = { metadata: { name: 'gw', namespace: 'shop' }, spec: { listeners: [http, https] }, status: { listeners: [workingStatus, deadStatus] } }

  it('says why a listener is dead, though the controller accepted it', () => {
    const text = render(<GatewayRenderer data={gateway} onNavigate={onNavigate} />)
    expect(text).toContain('Listeners (2) · 1 failing')
    expect(text).toContain('InvalidCertificateRef: Secret certs/store-tls does not exist.')
    expect(text).not.toContain('see other Conditions')
    expect([...host.querySelectorAll('[role="img"]')].map(e => e.getAttribute('aria-label'))).toEqual(['Accepted', 'Failing'])
    expect(text).toContain('Attached Routes: 2')
    expect(follow('certs/store-tls')).toEqual({ kind: 'Secret', group: '', namespace: 'certs', name: 'store-tls' })
    expect(text).toContain('1 of 2 listeners failinghttps: InvalidCertificateRef')
  })

  it.each([
    [undefined, undefined, 'None allowed (default)'],
    [undefined, 1, 'None allowed (default)'],
    [{ namespaces: { from: 'None' } }, 0, 'None allowed'],
    [{ namespaces: { from: 'Same' } }, 2, 'Allowed from: same namespace, 2 attached; their listeners are on their own pages'],
    [{ namespaces: { from: 'Selector', selector: { matchLabels: { team: 'shop' } } } }, 0, 'Allowed from: selected namespacesNamespaces must match: team=shop'],
  ])('says which ListenerSets it allows: %j', (allowedListeners, attachedListenerSets, expected) => {
    const text = render(<GatewayRenderer data={{ ...gateway, spec: { listeners: [http], allowedListeners }, status: { listeners: [workingStatus], attachedListenerSets } }} />)
    expect(text).toContain(`ListenerSets${expected}`)
    expect(text.includes('attached')).toBe(expected.includes('attached'))
  })

  it('shows one banner when the failing listeners are why the Gateway failed', () => {
    const invalid = ['Accepted', 'Programmed'].map(type => cond(type, 'False', 'ListenersNotValid', 'No Accepted Listeners'))
    const page = (conditions: any[]) => render(<GatewayRenderer data={{ ...gateway, spec: { listeners: [https] }, status: { conditions, listeners: [deadStatus] } }} />)
    const text = page(invalid)
    expect(text).toContain('1 of 1 listeners failinghttps: InvalidCertificateRef')
    expect(text).not.toContain('Gateway Not Accepted')
    expect(text).not.toContain('Gateway Not Programmed')
    expect(text).not.toContain('as a whole')
    expect(page([cond('Programmed', 'False', 'AddressNotAssigned', 'no address')])).toContain('Gateway Not ProgrammedAddressNotAssigned: no address')
  })

  it('says when one bad listener made the controller refuse the whole Gateway', () => {
    const page = (accepted: any) => render(<GatewayRenderer data={{ ...gateway, kind: 'Gateway', spec: { listeners: [http, https] }, status: { conditions: [accepted], listeners: [workingStatus, deadStatus] } }} />)
    expect(page(cond('Accepted', 'False', 'ListenersNotValid', 'All Listeners must be valid'))).toContain('did not accept the Gateway as a whole')
    expect(page(cond('Accepted', 'True'))).not.toContain('as a whole')
  })

  it("doesn't count a listener failure reported for an older spec, and says what it was", () => {
    const page = (generation: number) => render(<GatewayRenderer data={{ ...gateway, metadata: { ...gateway.metadata, generation }, spec: { listeners: [http, https] }, status: { listeners: [workingStatus, deadStatus] } }} />)
    const text = page(2)
    expect(text).not.toContain('failing')
    expect(text).toContain('InvalidCertificateRef: Secret certs/store-tls does not exist.Reported for an earlier version of this object (generation 1, now 2).')
    expect([...host.querySelectorAll('[role="img"]')].map(e => e.getAttribute('aria-label'))).toEqual(Array(2).fill('No report on the latest change yet'))
    expect(page(1)).not.toContain('Reported for an earlier version')
  })

  // Istio keeps the ResolvedRefs it wrote before when it reports a conflict.
  it.each([
    ['there is a conflict', [cond('Conflicted', 'True', 'HostnameConflict', 'Same hostname as admin.', 2)], 'HostnameConflict: Same hostname as admin.', 'status-red'],
    ['one certificate of two is bad', [cond('Accepted', 'True', 'Accepted', '', 2), cond('ResolvedRefs', 'False', 'PartiallyInvalidCertificateRef', 'Secret certs/old-tls does not exist.', 2)], 'PartiallyInvalidCertificateRef: Secret certs/old-tls does not exist.', 'status-green'],
    ['that it works', [cond('Accepted', 'True', 'Accepted', '', 2), cond('Programmed', 'True', 'Programmed', '', 2)], '', 'status-green'],
  ])('leaves out an older cause when the current report says %s', (_name, current, problem, mark) => {
    const old = [cond('Conflicted', 'True', 'PortConflict', 'Port 443 is taken.'), ...deadStatus.conditions].filter(c => !current.some(n => n.type === c.type))
    const page = (conditions: any[]) => render(<GatewayRenderer data={{ ...gateway, metadata: { ...gateway.metadata, generation: 2 }, spec: { listeners: [https] }, status: { listeners: [{ ...deadStatus, conditions }] } }} />)
    const text = page([...current, ...old])
    expect(text).toContain(problem)
    expect(text).not.toContain('Port 443 is taken.')
    expect(text).not.toContain('store-tls does not exist')
    expect(text).not.toContain('Reported for an earlier version')
    expect(host.querySelector('[role="img"]')!.className).toContain(mark)
  })

  it('gives no tick to a listener accepted only for an older spec, though another condition is current', () => {
    render(<GatewayRenderer data={{ ...gateway, metadata: { ...gateway.metadata, generation: 2 }, spec: { listeners: [http] }, status: { listeners: [{ ...workingStatus, conditions: [cond('Accepted', 'True'), cond('Programmed', 'True', 'Programmed', '', 2)] }] } }} />)
    expect(host.querySelector('[role="img"]')!.getAttribute('aria-label')).toBe('Not accepted yet')
  })

  it('names the namespaces and route kinds a listener allows', () => {
    const allowedRoutes = { namespaces: { from: 'Selector', selector: { matchLabels: { team: 'shop' } } }, kinds: [{ kind: 'HTTPRoute' }, { kind: 'GRPCRoute' }] }
    const text = render(<GatewayRenderer data={{ ...gateway, spec: { listeners: [{ ...http, allowedRoutes }] } }} />)
    expect(text).toContain('Selected namespaces team=shop, only HTTPRoute, GRPCRoute')
  })

  it('shows no failure on a healthy Gateway', () => {
    const text = render(<GatewayRenderer data={{ ...gateway, spec: { listeners: [http] }, status: { listeners: [workingStatus] } }} />)
    expect(text).toContain('Listeners (1)')
    expect(text).not.toContain('failing')
  })
})

describe('ListenerSet page', () => {
  const BANNERS = ['ListenerSet Not Accepted', 'Waiting for a Controller', 'listeners failing', 'ListenerSet Not Programmed']
  const set = (conditions: any[] | undefined, listeners: any[] = [], extra: any = {}) => ({
    apiVersion: `${GROUP}/v1`, kind: 'ListenerSet', metadata: { name: 'store', namespace: 'shop', generation: 1, ...extra },
    spec: { parentRef: { name: 'front-door', namespace: 'edge' }, listeners: [http, https] }, status: { conditions, listeners },
  })
  const accepted = cond('Accepted', 'True')

  it.each([
    ['refused, in another namespace than the Gateway', set([cond('Accepted', 'False', 'NotAllowed', 'not allowed by Gateway'), cond('Programmed', 'False', 'NotAllowed')], [deadStatus]), 0, ['NotAllowed: not allowed by Gateway', 'must be All, or Selector with a selector that matches the labels of namespace shop.']],
    ['refused, in the namespace of the Gateway', set([cond('Accepted', 'False', 'NotAllowed')], [], { namespace: 'edge' }), 0, ['Without it, no ListenerSet is allowed. Setting namespaces.from to Same or All allows this one.']],
    ['refused because of its listeners, with the failing one named', set([cond('Accepted', 'False', 'ListenersNotValid', 'No valid listeners'), cond('Programmed', 'False', 'ListenersNotValid')], [deadStatus]), 2, ['https: InvalidCertificateRef']],
    ['not programmed, without a verdict on acceptance', set([cond('Accepted', 'Unknown', 'Pending'), cond('Programmed', 'False', 'AddressNotAssigned', 'no address')]), 3, ['AddressNotAssigned: no address']],
    ['waiting', set([cond('Accepted', 'Unknown', 'Pending'), cond('Programmed', 'Unknown', 'Pending')]), 1, ['Open the Gateway: if it is missing, waiting too or not working, start there and check its GatewayClass.']],
    ['without any status', set(undefined), 1, []],
    ['partly failing', set([accepted, cond('Programmed', 'True')], [workingStatus, deadStatus]), 2, ['1 of 2 listeners failinghttps: InvalidCertificateRef: Secret certs/store-tls does not exist.']],
    ['not programmed, with the failing listener named', set([accepted, cond('Programmed', 'False', 'ListenersNotValid')], [workingStatus, deadStatus]), 2, []],
    ['not programmed because of a listener port', set([accepted, cond('Programmed', 'False', 'PortUnavailable')], [workingStatus, deadStatus]), 2, []],
    ['not programmed', set([accepted, cond('Programmed', 'False', 'AddressNotAssigned', 'no address')], [workingStatus]), 3, ['AddressNotAssigned: no address']],
    ['not programmed for its own reason, with a failing listener too', set([accepted, cond('Programmed', 'False', 'AddressNotAssigned', 'no address')], [workingStatus, deadStatus]), 3, ['AddressNotAssigned: no address', 'Listeners (2) · 1 failing']],
    ['programmed', set([accepted, cond('Programmed', 'True')], [workingStatus]), -1, []],
  ])('%s: shows at most its own banner', (_name, data, banner, texts) => {
    const text = render(<ListenerSetRenderer data={data} onNavigate={onNavigate} />)
    expect(BANNERS.map(b => text.includes(b))).toEqual(BANNERS.map((_, i) => i === banner))
    for (const t of texts) expect(text).toContain(t)
    expect(follow('edge/front-door')).toEqual({ kind: 'Gateway', group: GROUP, namespace: 'edge', name: 'front-door' })
  })

  it('lists the first five failing listeners and counts the rest', () => {
    const names = Array.from({ length: 7 }, (_, i) => `l${i}`)
    const data = set([accepted, cond('Programmed', 'True')], names.map(name => ({ ...deadStatus, name })))
    const text = render(<ListenerSetRenderer data={{ ...data, spec: { listeners: names.map(name => ({ ...https, name })) } }} />)
    expect(host.querySelectorAll('li')).toHaveLength(5)
    expect(text).toContain('+2 more')
  })

  it.each([
    ['working', [accepted, cond('Programmed', 'True')], [workingStatus, deadStatus]],
    ['refused', [cond('Accepted', 'False', 'NotAllowed')], []],
  ])('waits for a new report when the only one, %s, is about an older spec', (_name, conditions, listeners) => {
    const text = render(<ListenerSetRenderer data={set(conditions, listeners, { generation: 2 })} />)
    expect(text).toContain('Waiting for the Controller')
    expect(text).toContain('Reported for an earlier version of this object (generation 1, now 2).')
    expect(BANNERS.filter(b => text.includes(b))).toEqual([])
  })
})

describe('BackendTLSPolicy page', () => {
  const service = { group: '', kind: 'Service', name: 'checkout' }
  const policy = (validation: any, ancestors?: any[], spec: any = {}) => ({
    apiVersion: `${GROUP}/v1`, kind: 'BackendTLSPolicy', metadata: { name: 'p', namespace: 'shop', generation: 2 },
    spec: { targetRefs: [{ ...service, sectionName: 'https' }], validation, ...spec }, status: ancestors && { ancestors },
  })
  const ancestor = (ancestorRef: any, ...conditions: any[]) => ({ ancestorRef, controllerName: 'example.com/controller', conditions })
  const gateway = (name: string, namespace?: string) => ({ group: GROUP, kind: 'Gateway', name, namespace })

  it('shows what is checked, without a status', () => {
    const text = render(<BackendTLSPolicyRenderer data={policy({ hostname: 'api.example.com', wellKnownCACertificates: 'System' })} onNavigate={onNavigate} />)
    expect(text).toContain('No Status Reported')
    expect(text).toContain('Certificate Must Matchapi.example.com')
    expect(text).toContain('System trust store')
    expect(text).toContain('port https')
    expect(follow('shop/checkout')).toEqual({ ...service, namespace: 'shop' })
  })

  it('lists alternative names in place of the server name', () => {
    const subjectAltNames = [{ type: 'Hostname', hostname: 'alt.example.com' }, { type: 'URI', uri: 'spiffe://example.com/x' }]
    const text = render(<BackendTLSPolicyRenderer data={policy({ hostname: 'api.example.com', subjectAltNames }, undefined, { targetRefs: [service], options: { 'example.com/min-tls': '1.3' } })} />)
    expect(text).toContain('Certificate Must Matchany ofalt.example.comhostnamespiffe://example.com/xURI')
    expect(text).toContain('all ports')
    expect(text).toContain('Trusted CANot set')
    expect(text).toContain('example.com/min-tls=1.3')
  })

  it('names every Gateway with the same failure once, and what it means', () => {
    const message = 'ConfigMap shop/ca not found'
    const failed = [cond('Accepted', 'False', 'NoValidCACertificate', message, 2), cond('ResolvedRefs', 'False', 'InvalidCACertificateRef', message, 2)]
    const text = render(<BackendTLSPolicyRenderer data={policy({ caCertificateRefs: [{ group: '', kind: 'ConfigMap', name: 'ca' }] }, [ancestor(gateway('front-door', 'shop'), ...failed), ancestor(gateway('admin', 'edge'), ...failed)])} onNavigate={onNavigate} />)
    expect(text).toContain(`Policy Not Acceptedshop/front-door, edge/admin: NoValidCACertificate: ${message}`)
    expect(text).toContain('through shop/front-door, edge/admin to fail with a 5xx response')
    expect(text).not.toContain('Reported for an earlier version')
    expect(follow('shop/ca')).toEqual({ kind: 'ConfigMap', group: '', namespace: 'shop', name: 'ca' })
    expect(follow('edge/admin')).toMatchObject({ kind: 'Gateway', namespace: 'edge', name: 'admin' })
  })

  it('says how many ancestors refused it, and which controller when two report on one Gateway', () => {
    const front = gateway('front-door', 'shop')
    const refused = { ...ancestor(front, cond('Accepted', 'False', 'Conflicted', '', 2)), controllerName: 'example.com/other' }
    const unresolved = ancestor(gateway('admin', 'edge'), cond('Accepted', 'True'), cond('ResolvedRefs', 'False', 'InvalidKind', '', 2))
    const text = render(<BackendTLSPolicyRenderer data={policy({}, [ancestor(front, cond('Accepted', 'True')), refused, unresolved])} />)
    expect(text).toContain('Policy Not Applied (2 of 3 reports)')
    expect(text).toContain('shop/front-door (example.com/other): Conflicted')
    expect(text).toContain('edge/admin: InvalidKind')
  })

  it('expects failed requests only through the Gateway that refused the CA', () => {
    const text = render(<BackendTLSPolicyRenderer data={policy({}, [
      ancestor(gateway('front-door', 'shop'), cond('Accepted', 'True', 'Accepted', '', 2)),
      ancestor(gateway('admin', 'edge'), cond('Accepted', 'False', 'NoValidCACertificate', '', 2)),
    ])} />)
    expect(text).toContain('Policy Not Accepted (1 of 2 reports)')
    expect(text).toContain('through edge/admin to fail with a 5xx response')
  })

  it('says an accepted policy was not tested, and only then', () => {
    const accepted = ancestor(gateway('front-door', 'shop'), cond('Accepted', 'True', 'Accepted', '', 2))
    expect(render(<BackendTLSPolicyRenderer data={policy({}, [accepted])} />)).toContain("It doesn't test the connection.")
    expect(render(<BackendTLSPolicyRenderer data={policy({}, [accepted, ancestor(gateway('admin', 'edge'), cond('Accepted', 'False', 'Invalid', '', 2))])} />)).not.toContain("It doesn't test the connection.")
  })

  it('mentions the ConfigMap key only when the policy uses a ConfigMap', () => {
    const failed = ancestor(gateway('front-door', 'shop'), cond('Accepted', 'False', 'NoValidCACertificate', '', 2))
    expect(render(<BackendTLSPolicyRenderer data={policy({ caCertificateRefs: [{ group: '', kind: 'ConfigMap', name: 'ca' }] }, [failed])} />)).toContain('ca.crt')
    const text = render(<BackendTLSPolicyRenderer data={policy({ wellKnownCACertificates: 'System' }, [failed])} />)
    expect(text).not.toContain('ca.crt')
    expect(text).toContain('fail with a 5xx response')
  })

  it('explains a conflict, unless the report is about an older spec', () => {
    const page = (generation: number) => render(<BackendTLSPolicyRenderer data={policy({}, [ancestor(gateway('front-door', 'shop'), cond('Accepted', 'False', 'Conflicted', '', generation))])} />)
    expect(page(2)).toContain('takes precedence')
    const text = page(1)
    expect(text).toContain('Waiting for the Controller')
    expect(text).toContain('Reported for an earlier version of this object (generation 1, now 2).')
    expect(text).not.toContain('Policy Not Accepted')
    expect(text).not.toContain('takes precedence')
    expect(text).toContain('check that a route uses one of the targets as a backend')
  })

  it("doesn't call a current failure old because another report is", () => {
    const text = render(<BackendTLSPolicyRenderer data={policy({}, [ancestor(gateway('front-door', 'shop'), cond('Accepted', 'False', 'Invalid', '', 2)), ancestor(gateway('admin', 'edge'), cond('Accepted', 'True'))])} />)
    expect(text.match(/Reported for an earlier version/g)).toHaveLength(1)
    expect(text.indexOf('Reported for an earlier version')).toBeGreaterThan(text.indexOf('Policy Status (2)'))
  })

  // Istio, NGINX Gateway Fabric and Traefik keep the entries of other controllers, so one can outlive its own.
  it.each(['True', 'False'])('says how many reports are old when only some are, whatever they said (Accepted=%s)', oldStatus => {
    const text = render(<BackendTLSPolicyRenderer data={policy({}, [ancestor(gateway('front-door', 'shop'), cond('Accepted', 'True', 'Accepted', '', 2)), ancestor(gateway('admin', 'edge'), cond('Accepted', oldStatus, 'Whatever'))])} />)
    expect(text).toContain('1 of 2 reports is from before the last edit')
    expect(text).not.toContain('Waiting for the Controller')
    expect(text.match(/Reported for an earlier version/g)).toHaveLength(1)
  })

  it.each(['True', 'Unknown'])('names the old condition of a report that is otherwise current (Accepted=%s)', status => {
    const text = render(<BackendTLSPolicyRenderer data={policy({}, [ancestor(gateway('front-door', 'shop'), cond('Accepted', status, 'Accepted', '', 2), cond('ResolvedRefs', 'True'))])} />)
    expect(text).not.toContain('Waiting for the Controller')
    expect(text).toContain('ResolvedRefs: Reported for an earlier version of this object (generation 1, now 2).')
  })

  // Istio reports the target Service and Gateways without a namespace; Envoy
  // Gateway copies the route's parentRef, which usually omits it too.
  it('links the target Service, but not a Gateway whose namespace was not reported', () => {
    const text = render(<BackendTLSPolicyRenderer data={policy({}, [ancestor(service, cond('Accepted', 'True')), ancestor(gateway('front-door'), cond('Accepted', 'True')), ancestor({ ...gateway('store'), kind: 'ListenerSet', sectionName: 'http' }, cond('Accepted', 'True'))])} onNavigate={onNavigate} />)
    expect(button('shop/checkout')).toBeDefined()
    expect(button('front-door')).toBeUndefined()
    expect(button('store')).toBeUndefined()
    expect(text).toContain('Gateway front-doornot linked')
    expect(text.match(/didn't report its namespace/g)).toHaveLength(2)
    expect(text).toContain('listener http')
  })

  it('links a ClusterTrustBundle without a namespace', () => {
    render(<BackendTLSPolicyRenderer data={policy({ caCertificateRefs: [{ group: 'certificates.k8s.io', kind: 'ClusterTrustBundle', name: 'corp' }] })} onNavigate={onNavigate} />)
    expect(follow('corp').namespace).toBe('')
  })
})

describe('ReferenceGrant page', () => {
  it('spells out what an unnamed target means and shows groups as written', () => {
    const text = render(<ReferenceGrantRenderer onNavigate={onNavigate} data={{
      metadata: { name: 'g', namespace: 'shop' },
      spec: {
        from: [{ group: GROUP, kind: 'HTTPRoute', namespace: 'web' }],
        to: [{ group: '', kind: 'Service' }, { group: '', kind: 'Secret', name: 'web-cert' }, { group: 'core', kind: 'Secret', name: 'api-cert' }],
      },
    }} />)
    expect(text).toContain('From (1)')
    expect(text).toContain('In namespace shop:Any Service in this namespaceAPI group "" (core)')
    expect(text).toContain('API group core')
    expect(text).toContain('has no status')
    expect(follow('web')).toMatchObject({ kind: 'Namespace', name: 'web' })
    expect(button('shop/web-cert')).toBeDefined()
    expect(button('shop/api-cert')).toBeUndefined()
  })
})

describe('sparse objects', () => {
  it.each([undefined, {}, { targetRef: { kind: 'Service', name: 'old' } }])('renders spec %j', spec => {
    for (const Page of [ListenerSetRenderer, BackendTLSPolicyRenderer, ReferenceGrantRenderer]) {
      expect(render(<Page data={{ metadata: { name: 'x', namespace: 'shop' }, spec }} />)).not.toBe('')
    }
  })
})

it('gives no age to a condition the CRD dated 1970', () => {
  const pending = { ...cond('Accepted', 'Unknown', 'Pending', 'Waiting for controller'), lastTransitionTime: '1970-01-01T00:00:00Z' }
  expect(render(<ConditionsSection conditions={[pending]} />)).toBe('Conditions (1)AcceptedPendingWaiting for controller')
})
