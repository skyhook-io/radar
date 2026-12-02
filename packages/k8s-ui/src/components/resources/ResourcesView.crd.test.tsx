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
afterEach(() => { act(() => root?.unmount()); host?.remove(); localStorage.clear(); window.history.replaceState(null, '', '/') })

it('shows definition columns and only served versions, marking deprecated ones', async () => {
  host = document.createElement('div'); document.body.append(host); root = createRoot(host)
  const kind: APIResource = { group: 'apiextensions.k8s.io', version: 'v1', kind: 'CustomResourceDefinition', name: 'customresourcedefinitions', namespaced: false, isCrd: false, verbs: ['get', 'list'] }
  const data = { apiVersion: 'apiextensions.k8s.io/v1', kind: 'CustomResourceDefinition', metadata: { name: 'widgets.example.io' }, spec: { group: 'example.io', names: { kind: 'Widget' }, scope: 'Namespaced', versions: [{ name: 'v1', served: true, storage: true }, { name: 'v1beta1', served: true, deprecated: true }, { name: 'v1alpha1', served: false }] }, status: { conditions: [{ type: 'Established', status: 'True' }] } }
  await act(async () => root.render(<VirtuosoMockContext.Provider value={{ viewportHeight: 600, itemHeight: 48 }}><KeyboardShortcutProvider><ResourcesView namespaces={[]} apiResources={[kind]} resourceCounts={{ CustomResourceDefinition: 1 }} selectedKindQuery={{ isLoading: false, data: [data], resourceName: kind.name, group: kind.group }} locationPathname="/resources/customresourcedefinitions" locationSearch="?apiGroup=apiextensions.k8s.io" onNavigate={() => {}} /></KeyboardShortcutProvider></VirtuosoMockContext.Provider>))
  const table = host.querySelector('table')!
  expect(table).not.toBeNull()
  for (const text of ['Name', 'Kind', 'Scope', 'Served Versions', 'Status', 'Age', 'Widget', 'Namespaced', 'deprecated', 'Established']) expect(table.textContent).toContain(text)
  expect(table.textContent).not.toContain('storage')
  expect(table.textContent).not.toContain('v1alpha1')
  expect(Array.from(table.querySelectorAll('th')).map(th => th.textContent).join(',')).not.toContain('Namespace')
})

it('selects the first row with its discovered group on a bare kind route', async () => {
  host = document.createElement('div')
  document.body.append(host)
  root = createRoot(host)
  const kind: APIResource = { group: 'example.io', version: 'v1', kind: 'Widget', name: 'widgets', namespaced: true, isCrd: true, verbs: ['get', 'list'] }
  const data = { apiVersion: 'example.io/v1', kind: 'Widget', metadata: { name: 'first-widget', namespace: 'default' } }
  const onResourceClick = vi.fn()
  const onNavigate = vi.fn()
  window.history.replaceState(null, '', '/resources/widgets?filters=namespace%3Adefault')

  await act(async () => root.render(
    <VirtuosoMockContext.Provider value={{ viewportHeight: 600, itemHeight: 48 }}>
      <KeyboardShortcutProvider>
        <ResourcesView
          namespaces={[]}
          apiResources={[kind]}
          resourceCounts={{ 'example.io/Widget': 1 }}
          selectedKindQuery={{ isLoading: false, data: [data], resourceName: kind.name, group: kind.group }}
          onResourceClick={onResourceClick}
          onNavigate={onNavigate}
        />
      </KeyboardShortcutProvider>
    </VirtuosoMockContext.Provider>,
  ))

  expect(onNavigate).toHaveBeenLastCalledWith('/resources/widgets?filters=namespace%3Adefault&apiGroup=example.io', { replace: true })
  const row = host.querySelector<HTMLTableRowElement>('tbody tr')!
  expect(row.textContent).toContain('first-widget')
  act(() => row.querySelector('td')!.click())
  expect(onResourceClick).toHaveBeenCalledExactlyOnceWith({ kind: 'widgets', group: 'example.io', namespace: 'default', name: 'first-widget' })
})

it('preserves saved kind filters when a bare CRD link carries only a search', async () => {
  host = document.createElement('div')
  document.body.append(host)
  root = createRoot(host)
  const kind: APIResource = { group: 'example.io', version: 'v1', kind: 'Widget', name: 'widgets', namespaced: true, isCrd: true, verbs: ['get', 'list'] }
  const onKindFiltersChange = vi.fn()
  const onNavigate = vi.fn()
  window.history.replaceState(null, '', '/resources/widgets?search=foo')

  await act(async () => root.render(
    <KeyboardShortcutProvider>
      <ResourcesView
        namespaces={[]}
        apiResources={[kind]}
        rememberedKindSearch={({ group }) => group === kind.group ? 'filters=namespace%3Adefault' : undefined}
        onKindFiltersChange={onKindFiltersChange}
        onNavigate={onNavigate}
      />
    </KeyboardShortcutProvider>,
  ))

  expect(onNavigate).toHaveBeenLastCalledWith('/resources/widgets?search=foo&apiGroup=example.io', { replace: true })
  expect(onKindFiltersChange).not.toHaveBeenCalledWith(expect.objectContaining({ name: kind.name, group: kind.group }), '')
})
