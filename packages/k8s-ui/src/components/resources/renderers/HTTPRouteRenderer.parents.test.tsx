// @vitest-environment jsdom
import { renderToString } from 'react-dom/server'
import { describe, expect, it } from 'vitest'
import { HTTPRouteRenderer } from './HTTPRouteRenderer'

const cond = (type: string, status: string, reason = type, message = '') => ({ type, status, reason, message })
const route = (parents: any[], hostnames: string[] = []) => ({
  metadata: { namespace: 'shop', name: 'web' },
  spec: { hostnames, parentRefs: parents.map(p => p.parentRef), rules: [{ backendRefs: [{ name: 'web', port: 80 }] }] },
  status: { parents },
})
const ok = (name: string, sectionName: string) => ({ parentRef: { name, sectionName }, conditions: [cond('Accepted', 'True'), cond('ResolvedRefs', 'True')] })
const html = (data: any, parentGateways?: any) =>
  new DOMParser().parseFromString(renderToString(<HTTPRouteRenderer data={data} parentGateways={parentGateways} />), 'text/html').body.textContent ?? ''

describe('HTTPRouteRenderer parents', () => {
  it('shows each parent\'s own conditions in its card', () => {
    const out = html(route([
      ok('edge', 'http'),
      { parentRef: { name: 'internal', sectionName: 'https' }, conditions: [cond('Accepted', 'True'), cond('ResolvedRefs', 'False', 'BackendNotFound', 'service shop/api not found'), cond('PartiallyInvalid', 'True', 'UnsupportedValue')] },
    ]))
    expect(out).toContain('BackendNotFound')
    expect(out).toContain('service shop/api not found')
    // One card per parent, each with its complete set, including passing ones.
    expect(out.match(/Conditions \(\d\)( · \d failing)?/g)).toEqual(['Conditions (2)', 'Conditions (3) · 2 failing'])
  })

  it('names the hostnames a route without its own is served on', () => {
    const gateways = [{ namespace: 'shop', name: 'edge', status: 'loaded', gateway: { metadata: { namespace: 'shop', name: 'edge' }, spec: { listeners: [{ name: 'https', protocol: 'HTTPS', port: 443, hostname: 'shop.example.com' }] } } }]
    const out = html(route([ok('edge', 'https')]), gateways)
    expect(out).toContain('Serves')
    expect(out).toContain('shop.example.com')
    expect(out).toContain('HostnamesNot set')
    expect(html(route([ok('edge', 'https')], ['shop.example.com']), gateways)).not.toContain('Serves')
    // Without the Gateway there is no Serves row, so the spec's own meaning stays.
    expect(html(route([ok('edge', 'https')]))).toContain('HostnamesAny')
  })
})
