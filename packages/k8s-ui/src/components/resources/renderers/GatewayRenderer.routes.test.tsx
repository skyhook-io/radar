// @vitest-environment jsdom
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import type { GatewayRoutesSummary, GatewayRouteVerdict } from '../../../types'
import { GatewayRenderer } from './GatewayRenderer'

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })

const gateway = {
  metadata: { namespace: 'infra', name: 'edge', generation: 2 },
  spec: {
    gatewayClassName: 'traefik',
    listeners: [
      { name: 'http', protocol: 'HTTP', port: 8000 },
      { name: 'https', protocol: 'HTTPS', port: 8443 },
      { name: 'https-alt', protocol: 'HTTPS', port: 8443 },
    ],
  },
  status: {
    listeners: [
      { name: 'http', attachedRoutes: 0, conditions: [{ type: 'Accepted', status: 'True', observedGeneration: 2 }] },
      {
        name: 'https',
        attachedRoutes: 1,
        conditions: [
          { type: 'Accepted', status: 'True', observedGeneration: 2 },
          { type: 'ResolvedRefs', status: 'False', reason: 'InvalidCertificateRef', message: 'secret infra/edge-tls not found', observedGeneration: 2 },
          { type: 'Programmed', status: 'False', reason: 'Invalid', observedGeneration: 2 },
        ],
      },
      { name: 'https-alt', attachedRoutes: 0, conditions: [{ type: 'Accepted', status: 'True', observedGeneration: 2 }] },
    ],
  },
}

const ref = (name: string) => ({ kind: 'HTTPRoute', group: 'gateway.networking.k8s.io', namespace: 'shop', name })
const summary = (routes: GatewayRouteVerdict[], extra: Partial<GatewayRoutesSummary> = {}): GatewayRoutesSummary => ({
  routes,
  total: extra.total ?? routes.length,
  ...extra,
})

let container: HTMLDivElement
let root: Root
beforeEach(() => { container = document.createElement('div'); document.body.appendChild(container); root = createRoot(container) })
afterEach(() => { act(() => root.unmount()); container.remove() })

const card = (listener: string) => [...container.querySelectorAll('.card-inner-lg')].find(c => c.textContent?.startsWith(listener))

describe('GatewayRenderer routes per listener', () => {
  it('lists each listener\'s routes failures-first with state, reason and link alongside #3430 listener failures', () => {
    const onNavigate = vi.fn()
    act(() => root.render(
      <GatewayRenderer
        data={gateway}
        onNavigate={onNavigate}
        routesSummary={summary([
          { route: ref('web'), listener: 'https', state: 'accepted' },
          { route: ref('admin'), listener: 'https', state: 'rejected', reason: 'NotAllowedByListeners', message: 'namespace not allowed' },
        ])}
      />,
    ))
    const https = card('https')!.textContent!
    expect(https).toContain('InvalidCertificateRef: secret infra/edge-tls not found')
    expect(https).toContain('Attached Routes (controller): 1')
    expect(https.indexOf('HTTPRoute shop/admin')).toBeLessThan(https.indexOf('HTTPRoute shop/web'))
    expect(https).toContain('NotAllowedByListeners: namespace not allowed')
    expect(card('http')!.textContent).not.toContain('HTTPRoute')
    const link = [...container.querySelectorAll('button')].find(b => b.textContent === 'HTTPRoute shop/admin')!
    act(() => link.click())
    expect(onNavigate).toHaveBeenCalledWith(ref('admin'))
  })

  it('keeps port-only aggregates out of individual listener cards and validates combined listener+port', () => {
    act(() => root.render(
      <GatewayRenderer
        data={gateway}
        routesSummary={summary([
          { route: ref('tls-port'), port: 8443, state: 'accepted' },
          { route: ref('any'), state: 'unreported' },
          { route: ref('wrong-port'), listener: 'https', port: 9999, state: 'rejected', reason: 'NoMatchingParent' },
          { route: ref('gone'), listener: 'grpc', state: 'rejected', reason: 'NoMatchingParent' },
        ])}
      />,
    ))
    expect(card('https')!.textContent).not.toContain('HTTPRoute shop/tls-port')
    expect(card('https-alt')!.textContent).not.toContain('HTTPRoute shop/tls-port')
    expect(card('https')!.textContent).not.toContain('HTTPRoute shop/wrong-port')
    expect(container.textContent).toContain('Routes without a specific listener')
    expect(container.textContent).toContain('HTTPRoute shop/tls-portport 8443')
    expect(container.textContent).toContain('No statusHTTPRoute shop/any')
    expect(container.textContent).toContain('Routes naming a missing listener')
    expect(container.textContent).toContain('HTTPRoute shop/wrong-portlistener https · port 9999')
    expect(container.textContent).toContain('HTTPRoute shop/gonelistener grpc')
  })

  it('caps long route lists per section failures-first and expands on demand', () => {
    const routes: GatewayRouteVerdict[] = [
      ...Array.from({ length: 10 }, (_, i) => ({
        route: ref(`broken-${i}`),
        listener: 'http',
        state: 'rejected' as const,
        reason: 'NotAllowedByListeners',
      })),
      { route: ref('ok-0'), listener: 'http', state: 'accepted' as const },
    ]
    act(() => root.render(<GatewayRenderer data={gateway} routesSummary={summary(routes)} />))
    const http = card('http')!
    expect(http.textContent).toContain('HTTPRoute shop/broken-0')
    expect(http.textContent).toContain('Show 3 more routes')
    expect(http.textContent).not.toContain('HTTPRoute shop/broken-9')
    expect(http.textContent).not.toContain('HTTPRoute shop/ok-0')
    const toggle = [...http.querySelectorAll('button')].find(b => b.textContent?.includes('Show 3 more'))!
    act(() => toggle.click())
    expect(http.textContent).toContain('HTTPRoute shop/broken-9')
    expect(http.textContent).toContain('HTTPRoute shop/ok-0')
  })

  it('keeps controller counts only when no summary is provided (older Radar)', () => {
    act(() => root.render(<GatewayRenderer data={gateway} />))
    expect(container.textContent).not.toContain('Routes without a specific listener')
    expect(container.textContent).toContain('Attached Routes: 1')
  })

  it('shows partial coverage, stale, and read-error banners honestly', () => {
    act(() => root.render(
      <GatewayRenderer
        data={gateway}
        routesSummary={summary([], { total: 120, truncated: true, coverage: { restricted: true, unsyncedKinds: ['HTTPRoute'] } })}
      />,
    ))
    expect(container.textContent).toContain('Route status list is partial')
    expect(container.textContent).toContain('120 direct route attachment verdicts')
    expect(container.textContent).toContain('Limited to namespaces')
    expect(container.textContent).toContain('Still syncing: HTTPRoute')

    act(() => root.render(
      <GatewayRenderer
        data={gateway}
        routesSummary={summary([{ route: ref('web'), listener: 'https', state: 'accepted' }])}
        routesError
        routesStale
      />,
    ))
    expect(container.textContent).toContain('Route statuses may be stale')
    expect(container.textContent).toContain('HTTPRoute shop/web')
    expect(container.textContent).not.toContain('Could not load route statuses')

    act(() => root.render(<GatewayRenderer data={gateway} routesError />))
    expect(container.textContent).toContain('Could not load route statuses')
  })
})
