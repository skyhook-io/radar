// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { VirtuosoMockContext } from 'react-virtuoso'
import { afterEach, expect, it, vi } from 'vitest'
import { ResourcesView } from './ResourcesView'
import { KeyboardShortcutProvider } from '../../hooks/useKeyboardShortcuts'
import type { APIResource } from '../../types'

;(globalThis as any).IS_REACT_ACT_ENVIRONMENT = true
window.matchMedia = vi.fn().mockReturnValue({ matches: false, addEventListener: vi.fn(), removeEventListener: vi.fn() })
Element.prototype.scrollIntoView = vi.fn()
let root: ReturnType<typeof createRoot>
let host: HTMLDivElement
afterEach(() => { act(() => root?.unmount()); host?.remove(); localStorage.clear() })

async function table(group: string, plural: string, kind: string, body: any) {
  host = document.createElement('div'); document.body.append(host); root = createRoot(host)
  const resource: APIResource = { group, version: 'v1', kind, name: plural, namespaced: true, isCrd: true, verbs: ['get', 'list'] }
  const data = { apiVersion: `${group}/v1`, kind, metadata: { name: 'x', namespace: 'test' }, ...body }
  await act(async () => root.render(<VirtuosoMockContext.Provider value={{ viewportHeight: 600, itemHeight: 48 }}><KeyboardShortcutProvider><ResourcesView namespaces={['test']} apiResources={[resource]} resourceCounts={{ [kind]: 1 }} selectedKindQuery={{ isLoading: false, data: [data], resourceName: plural, group }} locationPathname={`/resources/${plural}`} locationSearch={`?apiGroup=${group}`} onNavigate={() => {}} /></KeyboardShortcutProvider></VirtuosoMockContext.Provider>))
  return host.querySelector('table')?.textContent ?? ''
}

const GATEWAY_API = 'gateway.networking.k8s.io'
const listenerSet = {
  spec: { parentRef: { name: 'front-door' }, listeners: [{ name: 'http', port: 80, protocol: 'HTTP' }] },
  status: {
    conditions: [{ type: 'Accepted', status: 'True' }, { type: 'Programmed', status: 'True' }],
    listeners: [{ name: 'http', attachedRoutes: 3, conditions: [{ type: 'Programmed', status: 'False', reason: 'Invalid' }] }],
  },
}

it.each([
  ['listenersets', 'ListenerSet', listenerSet, ['Programmed', 'front-door', '1 failing', 'HTTP:80', '3']],
  ['gateways', 'Gateway', listenerSet, ['Programmed', '1 failing', 'HTTP:80', '3']],
  ['backendtlspolicies', 'BackendTLSPolicy', { spec: { targetRefs: [{ group: '', kind: 'Service', name: 'checkout', sectionName: 'https' }], validation: { hostname: 'api.example.com', wellKnownCACertificates: 'System' } } }, ['Not reported', 'checkout:https', 'api.example.com', 'System']],
  ['referencegrants', 'ReferenceGrant', { spec: { from: [{ group: GATEWAY_API, kind: 'HTTPRoute', namespace: 'web' }], to: [{ group: '', kind: 'Service' }] } }, ['HTTPRoute in web', 'any Service']],
])('fills the %s table', async (plural, kind, body, cells) => {
  const text = await table(GATEWAY_API, plural, kind, body)
  for (const cell of cells) expect(text).toContain(cell)
})

it('leaves a foreign listenersets CRD without the Gateway columns', async () => {
  const text = await table('example.io', 'listenersets', 'ListenerSet', listenerSet)
  expect(text).toContain('Status')
  expect(text).not.toContain('Gateway')
  expect(text).not.toContain('front-door')
})
