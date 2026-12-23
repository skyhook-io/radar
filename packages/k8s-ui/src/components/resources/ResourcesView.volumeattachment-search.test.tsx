// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { ResourcesView } from './ResourcesView'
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

function firstMatch(search: string, regex = false): string | undefined {
  const selected = vi.fn()
  const locationSearch = `?apiGroup=${group}&search=${encodeURIComponent(search)}${regex ? '&regex=true' : ''}`
  window.history.replaceState(null, '', `/resources/volumeattachments${locationSearch}`)
  host = document.createElement('div'); document.body.append(host); root = createRoot(host)
  act(() => root.render(<KeyboardShortcutProvider><ResourcesView
    namespaces={[]}
    apiResources={[kind]}
    resourceCounts={{ VolumeAttachment: 2 }}
    selectedKindQuery={{ isLoading: false, data: [kept, skipped], resourceName: 'volumeattachments', group }}
    locationPathname="/resources/volumeattachments"
    locationSearch={locationSearch}
    onNavigate={() => {}}
    onResourceClick={selected}
  /></KeyboardShortcutProvider>))
  act(() => document.body.dispatchEvent(new KeyboardEvent('keydown', { key: 'j', bubbles: true })))
  act(() => document.body.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true })))
  return selected.mock.calls[0]?.[0].name
}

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
