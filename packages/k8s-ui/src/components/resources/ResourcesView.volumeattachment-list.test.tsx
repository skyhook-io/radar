// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { ResourcesView, isColumnSortable } from './ResourcesView'
import { KeyboardShortcutProvider } from '../../hooks/useKeyboardShortcuts'
import type { APIResource } from '../../types'

;(globalThis as any).IS_REACT_ACT_ENVIRONMENT = true
window.matchMedia = vi.fn().mockReturnValue({ matches: false, addEventListener: vi.fn(), removeEventListener: vi.fn() })
Element.prototype.scrollIntoView = vi.fn()

const group = 'storage.k8s.io'
const kind: APIResource = { group, version: 'v1', kind: 'VolumeAttachment', name: 'volumeattachments', namespaced: false, isCrd: false, verbs: ['get', 'list'] }
const attachment = (name: string, volume: string, node: string) => ({
  apiVersion: `${group}/v1`, kind: 'VolumeAttachment', metadata: { name, uid: name },
  spec: { attacher: 'ebs.csi.aws.com', nodeName: node, source: { persistentVolumeName: volume } },
  status: { attached: true },
})
// The skipped one sorts first, so opening the first row proves the filter ran.
const skipped = attachment('csi-a-skip', 'pv-1', 'node-1')
const kept = attachment('csi-b-keep', 'pv-2', 'node-2')

let root: ReturnType<typeof createRoot>
let host: HTMLDivElement
afterEach(() => { act(() => root?.unmount()); host?.remove(); localStorage.clear(); window.history.replaceState(null, '', '/') })

function show(data: any[], search = '', regex = false) {
  const selected = vi.fn()
  const locationSearch = `?apiGroup=${group}&search=${encodeURIComponent(search)}${regex ? '&regex=true' : ''}`
  window.history.replaceState(null, '', `/resources/volumeattachments${locationSearch}`)
  host = document.createElement('div'); document.body.append(host); root = createRoot(host)
  act(() => root.render(<KeyboardShortcutProvider><ResourcesView
    namespaces={[]}
    apiResources={[kind]}
    resourceCounts={{ VolumeAttachment: data.length }}
    selectedKindQuery={{ isLoading: false, data, resourceName: 'volumeattachments', group }}
    locationPathname="/resources/volumeattachments"
    locationSearch={locationSearch}
    onNavigate={() => {}}
    onResourceClick={selected}
  /></KeyboardShortcutProvider>))
  const press = (key: string) => act(() => document.body.dispatchEvent(new KeyboardEvent('keydown', { key, bubbles: true })))
  return { names: () => data.map(() => { press('j'); press('Enter'); return selected.mock.lastCall?.[0].name }) }
}

const firstMatch = (search: string, regex = false) => show([kept, skipped], search, regex).names()[0]

describe('VolumeAttachment list search', () => {
  it('finds an attachment by its volume', () => {
    expect(firstMatch('pv-2')).toBe(kept.metadata.name)
  })
  it('finds an attachment by its node', () => {
    expect(firstMatch('node-2')).toBe(kept.metadata.name)
  })
  it('keeps regex on names, so a pattern can leave an attachment out', () => {
    expect(firstMatch('^(?!csi-a-skip$).+$', true)).toBe(kept.metadata.name)
  })
})

describe('VolumeAttachment list order', () => {
  const failure = { message: 'not found' }
  const rows = [
    { ...attachment('a', 'pv-3', 'node-2'), status: { attached: true } },
    { ...attachment('b', 'pv-1', 'node-3'), status: { attached: false } },
    { ...attachment('c', 'pv-4', 'node-1'), status: { attached: true, attachError: failure } },
    { ...attachment('d', 'pv-2', 'node-4'), status: { attached: false, attachError: failure } },
    { ...attachment('e', 'pv-5', 'node-5'), metadata: { name: 'e', uid: 'e', deletionTimestamp: '2026-12-23T07:05:00Z', finalizers: ['external-attacher/ebs-csi-aws-com'] }, status: { attached: true, detachError: failure } },
  ]
  const sortedBy = (column: string) => {
    const list = show(rows)
    act(() => host.querySelector<HTMLElement>(`th[data-column-key="${column}"]`)!.click())
    return list.names().join('')
  }
  it('puts what needs a look first when sorted by status', () => {
    expect(sortedBy('status')).toBe('decba')
  })
  it('sorts by volume and by node', () => {
    expect(sortedBy('volume')).toBe('bdace')
    act(() => root.unmount()); host.remove(); localStorage.clear()
    expect(sortedBy('node')).toBe('cabde')
  })
  it('leaves the volume and node columns of other lists unsortable', () => {
    expect(['volume', 'node'].filter(key => isColumnSortable({ key, label: key }))).toEqual([])
  })
})
