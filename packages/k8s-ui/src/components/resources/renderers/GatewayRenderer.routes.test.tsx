// @vitest-environment jsdom
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { GatewayRenderer } from './GatewayRenderer'
import type { GatewayRouteStatus } from '../../../utils/gateway-references'

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })

const gateway = {
  metadata: { namespace: 'infra', name: 'edge' },
  spec: { gatewayClassName: 'traefik', listeners: [{ name: 'http', protocol: 'HTTP', port: 8000 }, { name: 'https', protocol: 'HTTPS', port: 8443 }] },
  status: { listeners: [
    { name: 'http', attachedRoutes: 0, conditions: [{ type: 'Accepted', status: 'True' }] },
    { name: 'https', attachedRoutes: 1, conditions: [{ type: 'Accepted', status: 'True' }, { type: 'ResolvedRefs', status: 'False', reason: 'InvalidCertificateRef', message: 'secret infra/edge-tls not found' }] },
  ] },
}
const ref = (name: string) => ({ kind: 'HTTPRoute', group: 'gateway.networking.k8s.io', namespace: 'shop', name })

let container: HTMLDivElement
let root: Root
beforeEach(() => { container = document.createElement('div'); document.body.appendChild(container); root = createRoot(container) })
afterEach(() => { act(() => root.unmount()); container.remove() })

const card = (listener: string) => [...container.querySelectorAll('.card-inner-lg')].find(c => c.textContent?.startsWith(listener))

describe('GatewayRenderer routes per listener', () => {
  it('lists each listener\'s routes with their state and reason, and the listener\'s own failure', () => {
    const statuses: GatewayRouteStatus[] = [
      { route: ref('web'), listener: 'https', state: 'accepted' },
      { route: ref('admin'), listener: 'https', state: 'rejected', reason: 'NotAllowedByListeners', message: 'namespace not allowed' },
    ]
    const onNavigate = vi.fn()
    act(() => root.render(<GatewayRenderer data={gateway} onNavigate={onNavigate} routeStatuses={statuses} />))
    const https = card('https')!.textContent!
    expect(https).toContain('ResolvedRefs InvalidCertificateRef')
    expect(https).toContain('secret infra/edge-tls not found')
    expect(https).toContain('AcceptedHTTPRoute shop/web')
    expect(https).toContain('RejectedHTTPRoute shop/admin')
    expect(https).toContain('NotAllowedByListeners: namespace not allowed')
    expect(card('http')!.textContent).not.toContain('HTTPRoute')
    const link = [...container.querySelectorAll('button')].find(b => b.textContent === 'HTTPRoute shop/admin')!
    act(() => link.click())
    expect(onNavigate).toHaveBeenCalledWith(ref('admin'))
  })

  it('shows routes that name no listener in their own section', () => {
    act(() => root.render(<GatewayRenderer data={gateway} routeStatuses={[{ route: ref('any'), state: 'unreported' }]} />))
    expect(container.textContent).toContain('Routes on any listener')
    expect(container.textContent).toContain('No statusHTTPRoute shop/any')
  })

  it('keeps the counts only when the host read no routes', () => {
    act(() => root.render(<GatewayRenderer data={gateway} />))
    expect(container.textContent).not.toContain('Routes on any listener')
    expect(container.textContent).toContain('Attached Routes: 1')
  })
  it('puts a port-only route on every listener on that port, and a missing listener in its own section', () => {
    act(() => root.render(<GatewayRenderer data={gateway} routeStatuses={[
      { route: ref('tls'), port: 8443, state: 'accepted' },
      { route: ref('gone'), listener: 'grpc', state: 'rejected', reason: 'NoMatchingParent' },
    ]} />))
    expect(card('https')!.textContent).toContain('HTTPRoute shop/tls')
    expect(card('http')!.textContent).not.toContain('HTTPRoute shop/tls')
    expect(container.textContent).not.toContain('Routes on any listener')
    expect(container.textContent).toContain('Routes naming a missing listener')
    expect(container.textContent).toContain('HTTPRoute shop/gonelistener grpcNoMatchingParent')
  })

  it('says when some routes could not be read', () => {
    act(() => root.render(<GatewayRenderer data={gateway} routeStatuses={[]} routeReadFailures={2} />))
    expect(container.textContent).toContain('2 routes naming this Gateway could not be read')
  })
})
