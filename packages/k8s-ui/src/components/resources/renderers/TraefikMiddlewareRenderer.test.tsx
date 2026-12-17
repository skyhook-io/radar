// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { describe, expect, it, vi } from 'vitest'
import { renderToString } from 'react-dom/server'
import { TraefikMiddlewareRenderer } from './TraefikMiddlewareRenderer'

const data = { apiVersion: 'traefik.io/v1alpha1', kind: 'Middleware', metadata: { name: 'redirect', namespace: 'shop' }, spec: { redirectScheme: { scheme: 'https' } } }
const render = (usedBy?: any, gatewayRoutes?: any) => renderToString(<TraefikMiddlewareRenderer data={data} usedBy={usedBy} gatewayRoutes={gatewayRoutes} />).replace(/<!-- -->/g, '')

describe('TraefikMiddlewareRenderer used by', () => {
  it('lists the routes using the middleware once each', () => {
    const html = render({ routes: [{ namespace: 'shop', name: 'ui' }, { namespace: 'shop', name: 'ui' }, { namespace: 'shop', name: 'api' }], truncated: false, partial: false })
    expect(html).toContain('Used by 2 routes')
    expect(html).toContain('api')
  })
  it('never reads partial coverage as unused', () => {
    const html = render({ routes: [], truncated: false, partial: true })
    expect(html).not.toContain('No IngressRoute references this Middleware')
    expect(html).toContain('in namespaces you can view')
    expect(render({ routes: [], truncated: false, partial: false })).toContain('No IngressRoute references this Middleware directly')
  })
  it('counts and links Gateway API routes that run it through an ExtensionRef filter', () => {
    const gatewayRoutes = [{ kind: 'HTTPRoute', namespace: 'shop', name: 'web' }]
    const html = render({ routes: [], truncated: false, partial: false }, gatewayRoutes)
    expect(html).toContain('Used by 1 route')
    expect(html).not.toContain('No IngressRoute references this Middleware')
    expect(html).toContain('HTTPRoute shop/web')
    expect(render({ routes: [{ namespace: 'shop', name: 'ui' }], truncated: false, partial: false }, gatewayRoutes)).toContain('Used by 2 routes')
    expect(render({ routes: [], truncated: false, partial: false }, [])).toContain('No IngressRoute or Gateway API route references this Middleware directly')
  })
  it('keeps Gateway API routes when the IngressRoute answer is missing or failed', () => {
    const gatewayRoutes = [{ kind: 'GRPCRoute', namespace: 'shop', name: 'rpc' }]
    for (const usedBy of [undefined, null]) {
      const html = render(usedBy, gatewayRoutes)
      expect(html).toContain('GRPCRoute shop/rpc')
      expect(html).toContain('Used by at least 1 route')
    }
    expect(render(null, gatewayRoutes)).toContain('Could not read which IngressRoutes use this Middleware')
  })
  it('reads the count as a lower bound while Gateway API routes are unread', () => {
    const html = render({ routes: [{ namespace: 'shop', name: 'ui' }], truncated: false, partial: false }, null)
    expect(html).toContain('Used by at least 1 route')
    expect(render({ routes: [], truncated: false, partial: false }, null)).not.toContain('references this Middleware directly')
  })
  it('says chains and provider references are not counted', () => {
    expect(render({ routes: [], truncated: false, partial: false })).toContain('chain Middlewares')
    expect(render({ routes: [], truncated: false, partial: false })).toContain('legacy traefik.containo.us route counts toward a traefik.io Middleware')
  })
  it('links a route under its own API group', () => {
    Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })
    const onNavigate = vi.fn()
    const el = document.createElement('div')
    const root = createRoot(el)
    act(() => root.render(<TraefikMiddlewareRenderer data={data} onNavigate={onNavigate} usedBy={{ routes: [{ group: 'traefik.containo.us', namespace: 'shop', name: 'old' }], truncated: false, partial: false }} />))
    const link = [...el.querySelectorAll('button')].find((b) => b.textContent === 'shop/old')
    act(() => link?.click())
    expect(onNavigate).toHaveBeenCalledWith(expect.objectContaining({ kind: 'ingressroutes', group: 'traefik.containo.us', name: 'old' }))
    act(() => root.unmount())
  })
  it('shows a failed load as an alert', () => {
    const html = render(null)
    expect(html).toContain('Could not read which IngressRoutes use this Middleware')
    expect(html).toContain('bg-amber-50')
  })
  it('keeps the drawer unchanged without the prop', () => {
    expect(render(undefined)).not.toContain('Used by')
  })
})
