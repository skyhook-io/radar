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
const widget = (name: string, phase: string) => ({ apiVersion: 'x.io/v1', kind: 'Widget', metadata: { name, namespace: 'a', uid: name }, status: { phase } })
const widgetTable = { kind: 'widgets', group: 'x.io', columns: [{ name: 'Phase', type: 'string' }], cells: { up: ['Running'], down: ['Failed'] } }
const items: Record<string, any[]> = {
  configmaps: [item('ConfigMap', 'one', 'web'), item('ConfigMap', 'two', 'db'), item('ConfigMap', 'three')],
  services: [item('Service', 'svc', 'web')],
  pods: [item('Pod', 'pod-web', 'web'), item('Pod', 'pod-db', 'db')],
  widgets: [widget('up', 'Running'), widget('down', 'Failed')],
}

let root: ReturnType<typeof createRoot> | undefined
let host: HTMLDivElement | undefined
afterEach(() => {
  act(() => root?.unmount()); host?.remove(); root = undefined; host = undefined
  localStorage.clear(); window.history.replaceState(null, '', '/')
})

let inAct = false
function open(filters: string, plural = 'configmaps') {
  const search = new URLSearchParams({ ...(plural === 'widgets' && { apiGroup: 'x.io' }), ...(filters && { filters }) })
  window.history.replaceState(null, '', `/resources/${plural}?${search}`)
  render()
}
// The host renders whatever the address bar says, as the app's router does.
function render() {
  const { pathname, search } = window.location
  const plural = pathname.split('/').pop()!
  const group = plural === 'widgets' ? 'x.io' : ''
  if (!root) { host = document.createElement('div'); document.body.append(host); root = createRoot(host) }
  const draw = () => root!.render(
    <VirtuosoMockContext.Provider value={{ viewportHeight: 600, itemHeight: 40 }}><KeyboardShortcutProvider><ResourcesView
      namespaces={[]}
      apiResources={[kind('ConfigMap', 'configmaps'), kind('Service', 'services'), { ...kind('Widget', 'widgets'), group: 'x.io', isCrd: true }]}
      resourceCounts={{ ConfigMap: 3, Service: 1 }}
      selectedKindQuery={{ isLoading: false, data: items[plural], resourceName: plural, group }}
      printerTable={plural === 'widgets' ? widgetTable : null}
      locationPathname={pathname}
      locationSearch={search}
      onNavigate={(path: string) => { window.history.replaceState(null, '', path); render() }}
    /></KeyboardShortcutProvider></VirtuosoMockContext.Provider>,
  )
  if (inAct) draw()
  else { inAct = true; try { act(draw) } finally { inAct = false } }
}
const rows = () => [...host!.querySelectorAll('tbody td[data-column-key="name"]')].map(td => items.configmaps.concat(items.services, items.widgets).find(i => td.textContent?.includes(i.metadata.name))?.metadata.name)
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
  const saved = { visible: ['name', 'age'], widths: { name: 333 }, custom: [], pinned: ['name'] }
  localStorage.setItem('radar-columns-configmaps', JSON.stringify({ ...saved, known: ['name', 'namespace', 'keys', 'size', 'age'], hidden: [], widthsVersion: 2, kept: [] }))
  open(serializeColumnFilters({ 'label:team': ['web'] }))
  expect(headers()).toContain('label:team')
  click(button('Label team: web')!)
  expect(rows()).toHaveLength(3)
  expect(headers()).toEqual(['name', 'age'])
  expect(JSON.parse(settings()!)).toMatchObject(saved)
  expect(settings()).not.toContain('label:team')
})

it('puts the column after the name and any pinned columns, and leaves it there once kept', () => {
  // The other cluster's printer column stands for any pin this list can't show.
  const saved = { visible: ['name', 'namespace', 'keys', 'size', 'age', 'printer:Phase'], widths: {}, custom: [], pinned: ['name', 'size', 'printer:Phase'], known: ['name', 'namespace', 'keys', 'size', 'age'], hidden: [], widthsVersion: 2, kept: [] }
  localStorage.setItem('radar-columns-configmaps', JSON.stringify(saved))
  open(serializeColumnFilters({ 'label:team': ['web'] }))
  expect(headers()).toEqual(['name', 'size', 'namespace', 'label:team', 'keys', 'age'])
  click(host!.querySelector('button[aria-label="Configure columns"]')!)
  click(button('Keep column')!)
  expect(headers()).toEqual(['name', 'size', 'namespace', 'label:team', 'keys', 'age'])
  open('')
  expect(headers()).toEqual(['name', 'size', 'namespace', 'label:team', 'keys', 'age'])
  expect(JSON.parse(settings()!).pinned).toEqual(['name', 'size', 'printer:Phase'])
})

it('keeps the saved place of columns this list doesn’t offer when a column is kept', () => {
  const visible = ['name', 'namespace', 'keys', 'size', 'age']
  const order = ['printer:First', 'name', 'keys', 'printer:Phase', 'namespace', 'size', 'age']
  localStorage.setItem('radar-columns-configmaps', JSON.stringify({ visible, widths: {}, custom: [], pinned: [], order, known: order, hidden: [], widthsVersion: 2, kept: [] }))
  open(serializeColumnFilters({ 'label:team': ['web'] }))
  const before = headers()
  click(host!.querySelector('button[aria-label="Configure columns"]')!)
  click(button('Keep column')!)
  expect(headers()).toEqual(before)
  expect(JSON.parse(settings()!).order).toEqual(['printer:First', 'name', 'label:team', 'keys', 'printer:Phase', 'namespace', 'size', 'age'])
})

it('shows one column for a key with a line break in it', () => {
  open(serializeColumnFilters({ 'label:team\nannotation:x': ['web'] }))
  expect(host!.textContent).toContain('no row can match')
  open(serializeColumnFilters({ 'label:team\nannotation:x': ['web'] }).replace(':web', ':exclude:web'))
  expect(headers().filter(key => /^(label|annotation):/.test(key!))).toEqual(['label:team\nannotation:x'])
})

it('leaves a kept column where it was on Pods, and saves no other linked column', () => {
  open(serializeColumnFilters({ 'annotation:x.io/tier': ['gold'], 'label:team': ['web'] }), 'pods')
  const before = headers()
  expect(before.slice(0, 4)).toEqual(['name', 'namespace', 'annotation:x.io/tier', 'label:team'])
  click(host!.querySelector('button[aria-label="Configure columns"]')!)
  click([...document.querySelectorAll('button')].filter(b => b.textContent === 'Keep column')[1])
  expect(headers()).toEqual(before)
  const saved = JSON.parse(localStorage.getItem('radar-columns-pods')!)
  expect(saved.order.slice(0, 3)).toEqual(['name', 'namespace', 'label:team'])
  expect(saved.order).toContain('podIP')
  expect(JSON.stringify(saved)).not.toContain('x.io/tier')
  open('', 'pods')
  expect(headers()).toEqual(before.filter(key => key !== 'annotation:x.io/tier'))
})

it('follows the name when the reader has moved another column ahead of it, and keeps their order', () => {
  const order = ['age', 'name', 'namespace', 'keys', 'size']
  localStorage.setItem('radar-columns-configmaps', JSON.stringify({ visible: order, widths: {}, custom: [], pinned: [], order, known: order, hidden: [], widthsVersion: 2, kept: [] }))
  open(serializeColumnFilters({ 'label:team': ['web'] }))
  expect(headers()).toEqual(['age', 'name', 'namespace', 'label:team', 'keys', 'size'])
  click(button('Label team: web')!)
  expect(headers()).toEqual(order)
  expect(JSON.parse(settings()!).order).toEqual(order)
})

it('says in the header why the column is there', () => {
  vi.useFakeTimers()
  try {
    open(serializeColumnFilters({ 'label:team': ['web'] }))
    const label = [...host!.querySelectorAll('th[data-column-key="label:team"] span')].find(el => el.textContent === 'team')!
    act(() => { label.dispatchEvent(new MouseEvent('mouseover', { bubbles: true })) })
    act(() => { vi.advanceTimersByTime(1000) })
    expect(document.querySelector('[role="tooltip"]')?.textContent).toBe('Label: team. Shown while its filter is on. To keep it, open Configure columns.')
  } finally { vi.useRealTimers() }
})

it('keeps an open filter menu open when its last value is unticked', () => {
  open(serializeColumnFilters({ 'label:team': ['web'] }))
  const header = () => host!.querySelector<HTMLElement>('th[data-column-key="label:team"]')!
  click(header().querySelector<HTMLElement>('[data-column-filter-trigger]')!)
  click([...header().querySelectorAll<HTMLElement>('label, button')].find(el => el.textContent?.startsWith('web'))!)
  expect(rows()).toHaveLength(3)
  expect(header().textContent).toContain('Include')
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

it('keeps the saved sort: a borrowed column can’t be sorted until it is kept', () => {
  localStorage.setItem('radar-sort-configmaps', JSON.stringify({ column: 'name', direction: 'desc' }))
  open(serializeColumnFilters({ 'label:team': ['web', 'db'] }))
  click(host!.querySelector<HTMLElement>('th[data-column-key="label:team"]')!)
  expect(rows()).toEqual(['two', 'one'])
  click(button('Label team: web, db')!)
  expect(rows()).toEqual(['two', 'three', 'one'])
})

it('still filters by status where printer columns replaced the Status column', () => {
  open(serializeColumnFilters({ status: ['Running'] }), 'widgets')
  expect(headers()).toContain('printer:Phase')
  expect(headers()).not.toContain('status')
  expect(rows()).toEqual(['up'])
  expect(host!.textContent).not.toMatch(/no row can match|hides nothing here/)
})

it('does not blame a filter when the list itself is empty', () => {
  const { configmaps } = items
  items.configmaps = []
  try {
    open('label%3Ateam:web')
    expect(host!.textContent).toContain('Label team: web')
    expect(host!.textContent).not.toMatch(/no row can match|hides nothing here/)
  } finally { items.configmaps = configmaps }
})

it('shows no rows for that status filter while no row has a status, and says why', () => {
  const widgets = items.widgets
  items.widgets = widgets.map(({ status: _, ...w }) => w)
  try {
    open(serializeColumnFilters({ status: ['Running'] }), 'widgets')
    expect(rows()).toEqual([])
    expect(host!.textContent).toContain('status: Running (no row can match)')
  } finally { items.widgets = widgets }
})

it.each([
  ['a column this list lacks, include', 'bogus:x', 0, 'bogus: x (no row can match)'],
  ['a column this list lacks, exclude', 'bogus:exclude:x', 3, 'bogus: not x (hides nothing here)'],
  ['a label no row has', 'label%3Aowner:me', 0, 'Label owner: me (no row can match)'],
  ['a column that can’t be filtered', 'name:foo', 0, 'name: foo (no row can match)'],
  ['a cut-off filter', 'label%3Ateam:', 3, 'label:team: (not applied'],
])('says so when a filter has nothing to work on: %s', (_, filters, count, text) => {
  open(filters)
  expect(rows()).toHaveLength(count)
  expect(host!.textContent).toContain(text)
  click(button(text)!)
  expect(rows()).toHaveLength(3)
  expect(host!.textContent).not.toMatch(/not applied|no row can match|hides nothing here/)
  expect(window.location.search).not.toContain('filters')
})

it.each(['Label team: web', 'Clear filters'])('closes the column’s menu when its filter is cleared with %s', text => {
  open(serializeColumnFilters({ 'label:team': ['web'] }))
  click(host!.querySelector<HTMLElement>('th[data-column-key="label:team"] [data-column-filter-trigger]')!)
  click(button(text)!)
  expect(rows()).toHaveLength(3)
  expect(headers()).not.toContain('label:team')
})

it('leaves another column’s menu open when a filter is cleared', () => {
  open(serializeColumnFilters({ namespace: ['a'], 'label:team': ['web'] }))
  click(host!.querySelector<HTMLElement>('th[data-column-key="label:team"] [data-column-filter-trigger]')!)
  click(button('namespace: a')!)
  expect(host!.querySelector('th[data-column-key="label:team"]')!.textContent).toContain('Include')
})

it('closes any open menu from the × on a column header', () => {
  open(serializeColumnFilters({ 'annotation:x.io/tier': ['gold'], 'label:team': ['web'] }))
  const header = (key: string) => host!.querySelector(`th[data-column-key="${key}"]`)!
  click(header('label:team').querySelector<HTMLElement>('[data-column-filter-trigger]')!)
  expect(header('label:team').textContent).toContain('Include')
  click(header('annotation:x.io/tier').querySelector<HTMLElement>('[title="Clear filter"]')!)
  expect(header('label:team').textContent).not.toContain('Include')
})

it.each([
  ['bogus:x', 'This list has nothing to filter on for “bogus”, so no row matches.'],
  ['bogus:exclude:x', 'This list has nothing to filter on for “bogus”, so this hides nothing.'],
])('gives the reason in the chip’s tooltip: %s', (filters, reason) => {
  vi.useFakeTimers()
  try {
    open(filters)
    document.body.dispatchEvent(new KeyboardEvent('keydown', { key: 'Tab', bubbles: true }))
    act(() => { button('bogus')!.dispatchEvent(new MouseEvent('mouseover', { bubbles: true })) })
    act(() => { vi.advanceTimersByTime(1000) })
    expect(document.querySelector('[role="tooltip"]')?.textContent).toBe(reason)
  } finally { vi.useRealTimers() }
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

it('leaves the unreadable part of a link behind when the reader picks another kind', () => {
  open('label%3Ateam:')
  expect(host!.textContent).toContain('label:team: (not applied')
  click([...host!.querySelectorAll<HTMLElement>('button, a')].find(el => el.textContent?.startsWith('Service'))!)
  expect(window.location.pathname).toBe('/resources/services')
  expect(window.location.search).not.toContain('filters')
  expect(rows()).toEqual(['svc'])
  expect(host!.textContent).not.toContain('not applied')
})
