// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { VirtuosoMockContext } from 'react-virtuoso'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { ResourcesView } from './ResourcesView'
import { KeyboardShortcutProvider } from '../../hooks/useKeyboardShortcuts'
import type { APIResource } from '../../types'

;(globalThis as any).IS_REACT_ACT_ENVIRONMENT = true
window.matchMedia = vi.fn().mockReturnValue({ matches: false, addEventListener: vi.fn(), removeEventListener: vi.fn() })
Element.prototype.scrollIntoView = vi.fn()
let root: ReturnType<typeof createRoot> | undefined
let host: HTMLDivElement
afterEach(() => { act(() => root?.unmount()); root = undefined; host?.remove(); onResourceClick.mockClear(); localStorage.clear(); window.history.replaceState(null, '', '/') })

const KINDS = {
  pods: { group: '', version: 'v1', kind: 'Pod', name: 'pods', namespaced: true, isCrd: false, verbs: ['get', 'list'] },
  configmaps: { group: '', version: 'v1', kind: 'ConfigMap', name: 'configmaps', namespaced: true, isCrd: false, verbs: ['get', 'list'] },
  vulnerabilityreports: { group: 'aquasecurity.github.io', version: 'v1alpha1', kind: 'VulnerabilityReport', name: 'vulnerabilityreports', namespaced: true, isCrd: true, verbs: ['get', 'list'] },
} satisfies Record<string, APIResource>

const pod = (name: string, phase = 'Running') => ({ apiVersion: 'v1', kind: 'Pod', metadata: { name, namespace: 'demo' }, spec: { containers: [{ name: 'app', image: 'example' }] }, status: { phase } })
const configMap = (name: string, namespace: string) => ({ apiVersion: 'v1', kind: 'ConfigMap', metadata: { name, namespace }, data: {} })

const onResourceClick = vi.fn()

async function show(kind: keyof typeof KINDS, data: any[], search = '') {
  window.history.replaceState(null, '', `/resources/${kind}${search}`)
  if (!root) {
    host = document.createElement('div')
    document.body.append(host)
    root = createRoot(host)
  }
  await act(async () => root!.render(
    <VirtuosoMockContext.Provider value={{ viewportHeight: 2000, itemHeight: 48 }}>
      <KeyboardShortcutProvider>
        <ResourcesView
          namespaces={[]}
          apiResources={[KINDS[kind]]}
          resourceCounts={{}}
          selectedKindQuery={{ isLoading: false, data, resourceName: kind, group: KINDS[kind].group }}
          locationPathname={`/resources/${kind}`}
          locationSearch={search}
          onResourceClick={onResourceClick}
          onNavigate={() => {}}
        />
      </KeyboardShortcutProvider>
    </VirtuosoMockContext.Provider>,
  ))
}

const press = (key: string) => act(() => { document.body.dispatchEvent(new KeyboardEvent('keydown', { key, bubbles: true })) })
const rowTexts = () => [...host.querySelectorAll('tbody tr')].map((row) => row.textContent ?? '')
const rowNames = () => rowTexts().map((text) => text.match(/web-\d+/)?.[0])

const ordered = Array.from({ length: 12 }, (_, i) => `web-${i}`)
// Two orders the server could send the same 12 pods in.
const reads = [
  [7, 2, 11, 0, 9, 4, 1, 10, 3, 8, 6, 5],
  [3, 10, 5, 8, 0, 6, 2, 11, 9, 1, 7, 4],
].map((order) => order.map((i) => pod(`web-${i}`)))

describe('resource table row order', () => {
  it('lists numbered pods in number order by default, completed ones last', async () => {
    await show('pods', [...reads[0], pod('web-12', 'Succeeded'), pod('web-13')])
    expect(rowNames()).toEqual([...ordered, 'web-13', 'web-12'])
  })

  it.each(['asc', 'desc'] as const)('keeps pods with the same status in name order across refreshes, %s', async (direction) => {
    localStorage.setItem('radar-sort-pods', JSON.stringify({ column: 'status', direction }))
    for (const read of reads) {
      await show('pods', read)
      expect(rowNames()).toEqual(ordered)
    }
  })

  it('keeps objects with the same name in namespace order across refreshes', async () => {
    const namespaces = ['team-1-prod', 'team-2-prod', 'team-10-prod']
    for (const order of [[2, 0, 1], [1, 2, 0]]) {
      await show('configmaps', order.map((i) => configMap('shared', namespaces[i])))
      expect(rowTexts().map((text) => text.match(/team-\d+-prod/)?.[0])).toEqual(namespaces)
    }
  })

  it.each(['asc', 'desc'] as const)('sorts by Name and then namespace, %s', async (direction) => {
    localStorage.setItem('radar-sort-configmaps', JSON.stringify({ column: 'name', direction }))
    const objects = [['app-2', 'team-2-prod'], ['app-2', 'team-10-prod'], ['app-10', 'team-1-prod']]
    const expected = objects.map((object) => object.join(''))
    if (direction === 'desc') expected.reverse()
    for (const order of [[2, 0, 1], [1, 2, 0]]) {
      await show('configmaps', order.map((i) => configMap(objects[i][0], objects[i][1])))
      expect(rowTexts().map((text) => text.match(/app-.*-prod/)?.[0])).toEqual(expected)
    }
  })

  it('keeps searched rows in place across refreshes', async () => {
    localStorage.setItem('radar-sort-pods', JSON.stringify({ column: 'status', direction: 'asc' }))
    for (const read of reads) {
      await show('pods', [...read, pod('api-1')], '?search=web-1')
      expect(rowNames()).toEqual(['web-1', 'web-10', 'web-11'])
    }
  })

  it('does not let name order decide which reports the capped findings search reaches', async () => {
    const report = (index: number, vulnerabilities: object[]) => ({ apiVersion: 'aquasecurity.github.io/v1alpha1', kind: 'VulnerabilityReport', metadata: { name: `web-${index}`, namespace: 'demo' }, report: { vulnerabilities } })
    const others = Array.from({ length: 250 }, () => ({ vulnerabilityID: 'CVE-2026-0001' }))
    const reports = [report(801, [{ vulnerabilityID: 'CVE-2026-9999' }]), ...Array.from({ length: 800 }, (_, i) => report(i, others))]
    await show('vulnerabilityreports', reports, '?apiGroup=aquasecurity.github.io&search=CVE-2026-9999')
    expect(rowNames()).toEqual(['web-801'])
  })

  it('opens the pod that was highlighted before a refresh', async () => {
    localStorage.setItem('radar-sort-pods', JSON.stringify({ column: 'status', direction: 'asc' }))
    await show('pods', reads[0])
    press('j')
    press('j')
    await show('pods', reads[1])
    press('Enter')
    expect(onResourceClick).toHaveBeenCalledExactlyOnceWith({ kind: 'pods', group: '', namespace: 'demo', name: 'web-1' })
  })
})
