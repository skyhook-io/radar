// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { VirtuosoMockContext } from 'react-virtuoso'
import { afterEach, expect, it, vi } from 'vitest'
import { ResourcesView } from './ResourcesView'
import { serializeColumnFilters } from './resource-utils'
import { KeyboardShortcutProvider } from '../../hooks/useKeyboardShortcuts'
import type { APIResource } from '../../types'

;(globalThis as any).IS_REACT_ACT_ENVIRONMENT = true
window.matchMedia = vi.fn().mockReturnValue({ matches: false, addEventListener: vi.fn(), removeEventListener: vi.fn() })
Element.prototype.scrollIntoView = vi.fn()

const kind = (Kind: string, name: string): APIResource => ({ group: '', version: 'v1', kind: Kind, name, namespaced: true, isCrd: false, verbs: ['get', 'list'] })
const item = (Kind: string, name: string, team?: string) => ({
  apiVersion: 'v1', kind: Kind,
  metadata: { name, namespace: 'a', uid: name, labels: team ? { team } : {}, annotations: { 'x.io/tier': team === 'web' ? 'gold' : 'tin' } },
  spec: {}, data: {},
})
const items: Record<string, any[]> = {
  configmaps: [item('ConfigMap', 'one', 'web'), item('ConfigMap', 'two', 'db'), item('ConfigMap', 'three')],
  services: [item('Service', 'svc', 'web')],
}

let root: ReturnType<typeof createRoot> | undefined
let host: HTMLDivElement | undefined
afterEach(() => {
  act(() => root?.unmount()); host?.remove(); root = undefined; host = undefined
  localStorage.clear(); window.history.replaceState(null, '', '/')
})

let inAct = false
function open(filters: string, plural = 'configmaps') {
  window.history.replaceState(null, '', `/resources/${plural}${filters ? `?${new URLSearchParams({ filters })}` : ''}`)
  render()
}
// The host renders whatever the address bar says, as the app's router does.
function render() {
  const { pathname, search } = window.location
  const plural = pathname.split('/').pop()!
  if (!root) { host = document.createElement('div'); document.body.append(host); root = createRoot(host) }
  const draw = () => root!.render(
    <VirtuosoMockContext.Provider value={{ viewportHeight: 600, itemHeight: 40 }}><KeyboardShortcutProvider><ResourcesView
      namespaces={[]}
      apiResources={[kind('ConfigMap', 'configmaps'), kind('Service', 'services')]}
      resourceCounts={{ ConfigMap: 3, Service: 1 }}
      selectedKindQuery={{ isLoading: false, data: items[plural], resourceName: plural, group: '' }}
      locationPathname={pathname}
      locationSearch={search}
      onNavigate={(path: string) => { window.history.replaceState(null, '', path); render() }}
    /></KeyboardShortcutProvider></VirtuosoMockContext.Provider>,
  )
  if (inAct) draw()
  else { inAct = true; try { act(draw) } finally { inAct = false } }
}
const rows = () => [...host!.querySelectorAll('tbody td[data-column-key="name"]')].map(td => items.configmaps.concat(items.services).find(i => td.textContent?.includes(i.metadata.name))?.metadata.name)
const headers = () => [...host!.querySelectorAll<HTMLElement>('thead th[data-column-key]')].map(th => th.dataset.columnKey)
const button = (text: string) => [...document.querySelectorAll('button')].find(b => b.textContent?.includes(text))
const click = (el: HTMLElement) => { inAct = true; try { act(() => el.click()) } finally { inAct = false } }
const settings = () => localStorage.getItem('radar-columns-configmaps')

it.each([
  ['a label, include', { 'label:team': ['web'] }, {}, ['one']],
  ['a label, exclude', { 'label:team': ['web'] }, { 'label:team': true }, ['two', 'three']],
  ['an annotation', { 'annotation:x.io/tier': ['tin'] }, {}, ['two', 'three']],
])('applies a link that filters on a column the reader never added: %s', (_, filters, excludes, expected) => {
  open(serializeColumnFilters(filters as unknown as Record<string, string[]>, excludes as Record<string, boolean>))
  const key = Object.keys(filters)[0]
  expect(rows().sort()).toEqual([...expected].sort())
  expect(headers()).toContain(key)
  expect(settings()).toBeNull()
})

it('drops the column with its filter, and leaves the saved columns alone', () => {
  const saved = JSON.stringify({ visible: ['name', 'age'], widths: {}, known: ['name', 'namespace', 'age'], custom: [], pinned: [], hidden: [] })
  localStorage.setItem('radar-columns-configmaps', saved)
  open(serializeColumnFilters({ 'label:team': ['web'] }))
  expect(headers()).toContain('label:team')
  click(button('Label team: web')!)
  expect(rows()).toHaveLength(3)
  expect(headers()).not.toContain('label:team')
  expect(settings() ?? '').not.toContain('label:team')
})

it('saves the column only when the reader keeps it', () => {
  open(serializeColumnFilters({ 'label:team': ['web'] }))
  click(host!.querySelector('button[aria-label="Configure columns"]')!)
  click(button('Keep column')!)
  expect(JSON.parse(settings()!).custom).toEqual([{ source: 'label', path: 'team' }])
  expect(headers().filter(k => k === 'label:team')).toHaveLength(1)
  expect(button('Keep column')).toBeUndefined()
})

it('follows navigation between filters and kinds', () => {
  open(serializeColumnFilters({ 'label:team': ['web'] }))
  open('', 'services')
  expect(headers()).not.toContain('label:team')
  expect(rows()).toEqual(['svc'])
  open(serializeColumnFilters({ 'label:team': ['db'] }))
  expect(rows()).toEqual(['two'])
  expect(headers()).toContain('label:team')
})

it('sorts by a borrowed column without replacing the saved sort', () => {
  const mine = JSON.stringify({ column: 'name', direction: 'desc' })
  localStorage.setItem('radar-sort-configmaps', mine)
  open(serializeColumnFilters({ 'label:team': ['web', 'db'] }))
  click(host!.querySelector<HTMLElement>('th[data-column-key="label:team"]')!)
  expect(rows()).toEqual(['two', 'one'])
  expect(localStorage.getItem('radar-sort-configmaps')).toBe(mine)
})

it.each([
  ['a column this list lacks, include', 'bogus:x', 'bogus: x (not applied'],
  ['a column this list lacks, exclude', 'bogus:exclude:x', 'bogus: not x (not applied'],
  ['a raw field that is no column', 'kind:Other', 'kind: Other (not applied'],
  ['a cut-off filter', 'label%3Ateam:', 'label:team: (not applied'],
])('says so when a filter can’t be applied: %s', (_, filters, text) => {
  open(filters)
  expect(rows()).toHaveLength(3)
  expect(host!.textContent).toContain(text)
  click(button('not applied')!)
  expect(host!.textContent).not.toContain('not applied')
  expect(window.location.search).not.toContain('filters')
})

it('keeps the unreadable part of a link until it is dismissed or left', () => {
  open('namespace:a|label%3Ateam:')
  click(button('namespace: a')!)
  expect(host!.textContent).toContain('label:team: (not applied')
  expect(new URLSearchParams(window.location.search).get('filters')).toBe('label%3Ateam:')
  open('namespace:a|label%3Ateam:')
  open('namespace:a')
  expect(host!.textContent).not.toContain('not applied')
})
