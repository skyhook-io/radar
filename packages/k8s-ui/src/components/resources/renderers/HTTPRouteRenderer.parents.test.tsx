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
const html = (data: any, parentGateways?: any) => renderToString(<HTTPRouteRenderer data={data} parentGateways={parentGateways} />).replace(/<[^>]+>/g, '')

describe('HTTPRouteRenderer parents', () => {
  it('shows every parent\'s failing conditions with reason and message', () => {
    const out = html(route([
      ok('edge', 'http'),
      { parentRef: { name: 'internal', sectionName: 'https' }, conditions: [cond('Accepted', 'True'), cond('ResolvedRefs', 'False', 'BackendNotFound', 'service shop/api not found')] },
    ]))
    expect(out).toContain('ResolvedRefs BackendNotFound: service shop/api not found')
    // The bottom Conditions section read only the first parent; with several, the cards carry them.
    expect(out).not.toContain('Conditions (')
  })

  it('keeps the Conditions section for a single parent', () => {
    expect(html(route([ok('edge', 'http')]))).toContain('Conditions (2)')
  })

  it('names the hostnames a route without its own is served on', () => {
    const gateways = [{ namespace: 'shop', name: 'edge', status: 'loaded', gateway: { metadata: { namespace: 'shop', name: 'edge' }, spec: { listeners: [{ name: 'https', protocol: 'HTTPS', port: 443, hostname: 'shop.example.com' }] } } }]
    const out = html(route([ok('edge', 'https')]), gateways)
    expect(out).toContain('Serves')
    expect(out).toContain('shop.example.com')
    expect(html(route([ok('edge', 'https')], ['shop.example.com']), gateways)).not.toContain('Serves')
  })
})
