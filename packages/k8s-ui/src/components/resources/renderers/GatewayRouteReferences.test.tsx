// @vitest-environment jsdom
import { renderToStaticMarkup } from 'react-dom/server'
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { describe, expect, it, vi } from 'vitest'
import { HTTPRouteRenderer } from './HTTPRouteRenderer'
import { GRPCRouteRenderer } from './GRPCRouteRenderer'
import { SimpleRouteRenderer } from './SimpleRouteRenderer'

const backend = { name: 'custom-backend', kind: 'Widget', group: 'relationships.radar.test', namespace: 'backends' }
const parent = { name: 'mesh-parent', kind: 'Service', group: '', namespace: 'mesh' }

function routeData(kind: string) {
  return {
    metadata: { name: 'route', namespace: 'app' },
    status: { parents: [{ parentRef: parent, conditions: [{ type: 'Accepted', status: 'False', reason: 'Rejected' }] }] },
    spec: {
      parentRefs: [parent],
      rules: [{
        backendRefs: [backend, { name: 'default-service', port: 8080 }],
        ...(kind === 'HTTPRoute' ? { filters: [{ type: 'RequestMirror', requestMirror: { backendRef: { ...backend, name: 'mirror' } } }] } : {}),
      }],
    },
  }
}

describe('Gateway route reference navigation', () => {
  it.each(['HTTPRoute', 'GRPCRoute', 'TCPRoute', 'TLSRoute'] as const)('preserves backend and parent identities in %s', async kind => {
    Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })
    const container = document.createElement('div')
    const root = createRoot(container)
    const onNavigate = vi.fn()
    const data = routeData(kind)
    const click = async (name: string) => {
      const button = [...container.querySelectorAll('button')].find(button => button.textContent?.includes(name))
      expect(button, `button ${name}`).toBeDefined()
      await act(async () => button!.click())
    }
    try {
      await act(async () => root.render(
        kind === 'HTTPRoute' ? <HTTPRouteRenderer data={data} onNavigate={onNavigate} />
          : kind === 'GRPCRoute' ? <GRPCRouteRenderer data={data} onNavigate={onNavigate} />
          : <SimpleRouteRenderer kind={kind} data={data} onNavigate={onNavigate} />,
      ))
      expect(container.textContent).toContain('Parents')
      expect(container.textContent).toContain('Parent "mesh-parent"')
      expect(container.textContent).not.toContain('Gateway "mesh-parent"')

      await click('custom-backend')
      expect(onNavigate).toHaveBeenLastCalledWith(backend)
      await click('default-service')
      expect(onNavigate).toHaveBeenLastCalledWith({ kind: 'Service', group: '', namespace: 'app', name: 'default-service' })
      await click('mesh-parent')
      expect(onNavigate).toHaveBeenLastCalledWith(parent)
      if (kind === 'HTTPRoute') {
        await click('mirror')
        expect(onNavigate).toHaveBeenLastCalledWith({ ...backend, name: 'mirror' })
      }
    } finally {
      await act(async () => root.unmount())
      Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: false })
    }
  })
})

describe('Gateway rule settings', () => {
  const text = (Renderer: typeof GRPCRouteRenderer, rule: object) =>
    renderToStaticMarkup(<Renderer data={{ metadata: {}, spec: { rules: [rule] } }} />).replace(/<[^>]+>/g, ' ')

  it('shows per-request limits, retry count, codes and backoff', () => {
    const html = text(HTTPRouteRenderer, {
      timeouts: { request: '0s', backendRequest: '750ms' },
      retry: { codes: [502, 503], attempts: 2, backoff: '50ms' },
    })
    expect(html).toContain('Request timeout: 0s (disabled or maximum)')
    expect(html).toContain('Backend request timeout: 750ms')
    expect(html).toContain('Retries: up to 2 · HTTP 502, 503 · backoff 50ms')
    const disabled = text(HTTPRouteRenderer, { retry: { attempts: 0, codes: [502], backoff: '50ms' } })
    expect(disabled).toContain('Retries: disabled')
    expect(disabled).not.toMatch(/502|50ms/)
    expect(text(HTTPRouteRenderer, { retry: {} })).toContain('Retries: gateway defaults')
    expect(text(HTTPRouteRenderer, { timeouts: { backendRequest: '0ms' } })).toContain('Backend request timeout: 0ms (disabled or maximum)')
  })

  it.each([HTTPRouteRenderer, GRPCRouteRenderer])('keeps session details on the rule in %s', Renderer => {
    expect(text(Renderer, {})).not.toMatch(/Session persistence|timeout:|Retries:/)
    expect(text(Renderer, { sessionPersistence: { sessionName: 'sid', cookieConfig: { lifetimeType: 'Permanent' }, absoluteTimeout: '1h' } }))
      .toContain('Session persistence: Cookie · sid · Permanent · absolute timeout 1h')
    expect(text(Renderer, { sessionPersistence: { type: 'Header', sessionName: 'sticky', idleTimeout: '15m', absoluteTimeout: '1h', cookieConfig: { lifetimeType: 'Permanent' } } }))
      .toContain('Session persistence: Header · sticky · idle timeout 15m · absolute timeout 1h')
    expect(text(Renderer, { sessionPersistence: { type: 'Header', header: { name: 'X-Session' } } }))
      .toContain('Session persistence: Header · X-Session')
    expect(text(Renderer, { sessionPersistence: { cookie: { name: 'cart', path: '/shop' } } }))
      .toContain('Session persistence: Cookie · cart · path /shop')
  })
})
