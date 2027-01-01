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
const pods: APIResource = { group: '', version: 'v1', kind: 'Pod', name: 'pods', namespaced: true, isCrd: false, verbs: ['get', 'list'] }
const pod = (name: string, namespace: string) => ({ apiVersion: 'v1', kind: 'Pod', metadata: { name, namespace, uid: `${namespace}/${name}` }, spec: { containers: [{ name: 'app', image: 'example' }] }, status: { phase: 'Running' } })
let root: ReturnType<typeof createRoot>
let host: HTMLDivElement

afterEach(() => { act(() => root?.unmount()); host?.remove(); localStorage.clear(); window.history.replaceState(null, '', '/') })

function renderList(searchCarriedOver: boolean) {
  const save = vi.fn()
  const pendingSearch: { current: string | null } = { current: null }
  window.history.replaceState(null, '', '/resources/pods?search=api')
  host = document.createElement('div'); document.body.append(host); root = createRoot(host)
  act(() => root.render(<VirtuosoMockContext.Provider value={{ viewportHeight: 600, itemHeight: 40 }}><KeyboardShortcutProvider><ResourcesView
    namespaces={[]}
    apiResources={[pods]}
    resourceCounts={{ Pod: 3 }}
    selectedKindQuery={{ isLoading: false, data: [pod('api-0', 'shop'), pod('api-1', 'other'), pod('db-0', 'shop')], resourceName: 'pods', group: '' }}
    locationPathname="/resources/pods"
    locationSearch="?search=api"
    onNavigate={() => {}}
    rememberedKindSearch={() => 'filters=namespace%3Ashop'}
    onKindFiltersChange={save}
    searchCarriedOver={searchCarriedOver}
    pendingSearchRef={pendingSearch}
  /></KeyboardShortcutProvider></VirtuosoMockContext.Provider>))
  const names = [...host.querySelectorAll('td[data-column-key="name"]')].map((cell) => cell.textContent)
  return { names, save, pendingSearch }
}

it("restores the new cluster's filters beside a carried-over search, without saving them again", () => {
  const { names, save } = renderList(true)
  expect(names).toEqual(['api-0'])
  expect(save).not.toHaveBeenCalled()
})

it('shows a link with a search as it is', () => {
  expect(renderList(false).names).toEqual(['api-0', 'api-1'])
})

it('tells the host the search text the URL does not have yet, and nothing otherwise', () => {
  vi.useFakeTimers()
  try {
    const { pendingSearch } = renderList(false)
    const input = host.querySelector<HTMLInputElement>('input[placeholder^="Search..."]')!
    const type = (value: string) => act(() => {
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value')!.set!.call(input, value)
      input.dispatchEvent(new Event('input', { bubbles: true }))
    })
    expect(pendingSearch.current).toBeNull()
    type('api-1')
    expect(pendingSearch.current).toBe('api-1')
    act(() => vi.advanceTimersByTime(300))
    expect(pendingSearch.current).toBeNull()
    type('api-0')
    act(() => root.unmount())
    expect(pendingSearch.current).toBeNull()
  } finally {
    vi.useRealTimers()
  }
})
