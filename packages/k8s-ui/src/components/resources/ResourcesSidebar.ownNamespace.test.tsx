// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { VirtuosoMockContext } from 'react-virtuoso'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { KeyboardShortcutProvider } from '../../hooks/useKeyboardShortcuts'
import type { APIResource } from '../../types'
import type { ResourceReadCoverage } from '../../types/resource-coverage'
import { ResourcesView } from './ResourcesView'

;(globalThis as any).IS_REACT_ACT_ENVIRONMENT = true
window.matchMedia = vi.fn().mockReturnValue({ matches: false, addEventListener: vi.fn(), removeEventListener: vi.fn() })
Element.prototype.scrollIntoView = vi.fn()

const kind = (name: string, kind: string): APIResource => ({ group: '', version: 'v1', kind, name, namespaced: true, isCrd: false, verbs: ['get', 'list', 'watch'] })
const gaps = (...codes: string[]): ResourceReadCoverage => ({ status: 'partial', scope: { type: 'all_namespaces' }, gaps: codes.map((code) => ({ code })) as ResourceReadCoverage['gaps'] })
const own = gaps('radar_namespace_protected')

let root: ReturnType<typeof createRoot> | undefined
let host: HTMLDivElement | undefined
afterEach(() => { act(() => root?.unmount()); host?.remove(); root = undefined; localStorage.clear() })

/** The sidebar's Configuration total and its Secret count. */
function counts(open: 'secrets' | 'configmaps', props: object, listCoverage: ResourceReadCoverage = own) {
  const items = Array.from({ length: open === 'secrets' ? 7 : 5 }, (_, i) => ({ apiVersion: 'v1', kind: open === 'secrets' ? 'Secret' : 'ConfigMap', metadata: { name: `x${i}`, namespace: 'a', uid: `x${i}` } }))
  host = document.createElement('div'); document.body.append(host); root = createRoot(host)
  act(() => root!.render(<VirtuosoMockContext.Provider value={{ viewportHeight: 600, itemHeight: 40 }}><KeyboardShortcutProvider><ResourcesView
    namespaces={[]}
    apiResources={[kind('secrets', 'Secret'), kind('configmaps', 'ConfigMap'), kind('limitranges', 'LimitRange'), kind('pods', 'Pod')]}
    // The open list's own count replaces the polled one.
    resourceCounts={{ Secret: open === 'secrets' ? 99 : 7, ConfigMap: 5, Pod: 3 }}
    resourceCoverage={{ Secret: own }}
    selectedKindQuery={{ isLoading: false, data: items, resourceName: open, group: '', ...(open === 'secrets' ? { coverage: listCoverage } : {}) }}
    locationPathname={`/resources/${open}`}
    locationSearch=""
    onNavigate={() => {}}
    {...props}
  /></KeyboardShortcutProvider></VirtuosoMockContext.Provider>))
  const button = (label: string) => [...host!.querySelectorAll('button')].find((b) => b.textContent?.startsWith(label))!
  const secrets = button('Secret').textContent!.slice('Secret'.length)
  // A category shows its total while collapsed, and which ones are outlives a test.
  act(() => button('Configuration').click())
  const total = button('Configuration').textContent!.slice('Configuration'.length)
  act(() => button('Configuration').click())
  return { total, secrets }
}

describe('sidebar counts when Secrets in Radar’s own namespace went uncounted', () => {
  const sure = { onlyProtectedSecretsUnread: true }
  for (const [name, props, list, total, secrets] of [
    ['and nothing else did', sure, own, '12', '7'],
    ['and an older or unsure Radar doesn’t vouch for the rest', {}, own, '≥12', '≥7'],
    ['and another kind was refused', { ...sure, resourceForbidden: ['LimitRange'] }, own, '≥12', '7'],
    ['and another kind was partly counted', { ...sure, resourceCoverage: { Secret: own, LimitRange: gaps('user_forbidden') } }, own, '≥12', '7'],
    ['and another kind has no count', { ...sure, resourceUnavailable: ['LimitRange'] }, own, '≥12', '7'],
  ] as const) {
    for (const open of ['configmaps', 'secrets'] as const) {
      it(`shows ${total} ${name}, with ${open} open`, () => {
        const shown = counts(open, props, list)
        expect(shown.secrets).toBe(secrets)
        expect(shown.total).toBe(total)
      })
    }
  }

  it('explains a marked Secret count on hover, and not an exact one', () => {
    vi.useFakeTimers()
    try {
      for (const [props, explained] of [[sure, false], [{}, true]] as const) {
        counts('configmaps', props)
        const badge = [...host!.querySelectorAll('button')].find((b) => b.textContent?.startsWith('Secret'))!.querySelector('.font-mono')!
        act(() => { badge.dispatchEvent(new MouseEvent('mouseover', { bubbles: true })); vi.advanceTimersByTime(1000) })
        expect(document.body.textContent!.includes('more may exist outside them')).toBe(explained)
        act(() => root!.unmount()); host!.remove()
      }
    } finally {
      vi.useRealTimers()
    }
  })

  it('keeps Secret in the sidebar when the only Secrets are Radar’s own', () => {
    expect(counts('configmaps', { ...sure, resourceCounts: { Secret: 0, ConfigMap: 5 } })).toEqual({ total: '5', secrets: '0' })
  })

  it('keeps saying permissions are missing when only Radar’s own namespace is picked', () => {
    const shown = counts('configmaps', { ...sure, resourceCounts: { ConfigMap: 5 }, resourceCoverage: {}, resourceForbidden: ['Secret'] })
    expect(shown).toEqual({ total: '5', secrets: '' })
    expect([...host!.querySelectorAll('button')].find((b) => b.textContent?.startsWith('Secret'))!.querySelector('.lucide-shield')).not.toBeNull()
  })

  it('marks only the group Secrets are in', () => {
    counts('configmaps', { ...sure, resourceForbidden: ['ReplicaSet'], apiResources: [kind('secrets', 'Secret'), kind('pods', 'Pod'), { ...kind('replicasets', 'ReplicaSet') }] })
    const workloads = () => [...host!.querySelectorAll('button')].find((b) => b.textContent?.startsWith('Workloads'))!
    act(() => workloads().click())
    expect(workloads().textContent).toBe('Workloads3')
    act(() => workloads().click())
  })

  it('keeps the lower bound while the open Secrets list has another gap', () => {
    const shown = counts('secrets', sure, gaps('radar_namespace_protected', 'user_forbidden'))
    expect(shown.secrets).toBe('≥7')
    expect(shown.total).toBe('≥12')
  })

  it('keeps the lower bound when a partial list doesn’t say what is missing', () => {
    expect(counts('secrets', sure, gaps()).secrets).toBe('≥7')
  })

  it('keeps the lower bound while Radar collects the listed Secrets in only some namespaces', () => {
    expect(counts('secrets', sure, { ...own, narrowedBy: ['namespace_collection'] }).secrets).toBe('≥7')
  })
})
