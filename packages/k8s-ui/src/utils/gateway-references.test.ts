import { describe, expect, it } from 'vitest'
import { gatewayBackendResourceRef, gatewayParentResourceRef, gatewayRouteStatuses } from './gateway-references'

describe('Gateway API references', () => {
  it('applies the distinct backend and parent defaults', () => {
    expect(gatewayBackendResourceRef({ name: 'api' }, 'app')).toEqual({ kind: 'Service', group: '', namespace: 'app', name: 'api' })
    expect(gatewayParentResourceRef({ name: 'edge' }, 'app')).toEqual({ kind: 'Gateway', group: 'gateway.networking.k8s.io', namespace: 'app', name: 'edge' })
  })

  it('preserves custom kinds, exact groups and explicit namespaces', () => {
    expect(gatewayBackendResourceRef({ name: 'api', kind: 'Widget', group: 'custom.example.io', namespace: 'backends' }, 'app'))
      .toEqual({ kind: 'Widget', group: 'custom.example.io', namespace: 'backends', name: 'api' })
    expect(gatewayBackendResourceRef({ name: 'api', kind: 'Service', group: 'serving.knative.dev' }, 'app').group).toBe('serving.knative.dev')
    expect(gatewayParentResourceRef({ name: 'mesh', kind: 'Service', group: '', namespace: 'front' }, 'app'))
      .toEqual({ kind: 'Service', group: '', namespace: 'front', name: 'mesh' })
  })
})

describe('gatewayRouteStatuses', () => {
  const gateway = { metadata: { namespace: 'infra', name: 'edge' } }
  const cond = (type: string, status: string, reason = '', message = '') => ({ type, status, reason, message })
  const route = (name: string, parentRefs: any[], parents: any[], namespace = 'shop') =>
    ({ kind: 'HTTPRoute', metadata: { namespace, name }, spec: { parentRefs }, status: { parents } })
  const edge = (sectionName?: string) => ({ name: 'edge', namespace: 'infra', ...(sectionName ? { sectionName } : {}) })

  it('reports each parentRef naming the Gateway from the route status', () => {
    const got = gatewayRouteStatuses(gateway, [
      route('web', [edge('https')], [{ parentRef: edge('https'), conditions: [cond('Accepted', 'True'), cond('ResolvedRefs', 'True')] }]),
      route('admin', [edge('https')], [{ parentRef: edge('https'), conditions: [cond('Accepted', 'False', 'NotAllowedByListeners', 'namespace not allowed')] }]),
      route('api', [edge()], [{ parentRef: edge(), conditions: [cond('Accepted', 'True'), cond('ResolvedRefs', 'False', 'BackendNotFound', 'service shop/api not found')] }]),
    ])
    expect(got.map(s => [s.route.name, s.listener, s.state, s.reason])).toEqual([
      ['web', 'https', 'accepted', undefined],
      ['admin', 'https', 'rejected', 'NotAllowedByListeners'],
      ['api', undefined, 'unresolved', 'BackendNotFound'],
    ])
    expect(got[1].message).toBe('namespace not allowed')
    expect(got[0].route).toEqual({ kind: 'HTTPRoute', group: 'gateway.networking.k8s.io', namespace: 'shop', name: 'web' })
  })

  it('is unreported when the controller has no status for that parentRef', () => {
    const got = gatewayRouteStatuses(gateway, [
      route('new', [edge('https')], []),
      route('moved', [edge('https')], [{ parentRef: edge('http'), conditions: [cond('Accepted', 'True')] }]),
    ])
    expect(got.map(s => s.state)).toEqual(['unreported', 'unreported'])
  })

  it('ignores parentRefs to other Gateways and defaults the namespace to the route', () => {
    const got = gatewayRouteStatuses(gateway, [
      route('other', [{ name: 'edge' }], [{ parentRef: { name: 'edge' }, conditions: [cond('Accepted', 'True')] }]),
      route('local', [{ name: 'edge', sectionName: 'http' }], [{ parentRef: { name: 'edge', sectionName: 'http' }, conditions: [cond('Accepted', 'True')] }], 'infra'),
    ])
    expect(got.map(s => [s.route.name, s.listener, s.state])).toEqual([['local', 'http', 'accepted']])
  })

  it('reads status parents when the route has no parentRefs in spec', () => {
    const r = { kind: 'GRPCRoute', metadata: { namespace: 'shop', name: 'rpc' }, status: { parents: [{ parentRef: edge('grpc'), conditions: [cond('Accepted', 'True')] }] } }
    expect(gatewayRouteStatuses(gateway, [r]).map(s => [s.route.kind, s.listener, s.state])).toEqual([['GRPCRoute', 'grpc', 'accepted']])
  })
})
