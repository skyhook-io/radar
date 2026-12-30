// @vitest-environment jsdom
import { VirtuosoMockContext } from 'react-virtuoso'
import { act, type ComponentProps } from 'react'
import { createRoot } from 'react-dom/client'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { ResourcesView } from './ResourcesView'
import { ResourceActionsBar } from '../shared/ResourceActionsBar'
import { KeyboardShortcutProvider } from '../../hooks/useKeyboardShortcuts'
import type { APIResource } from '../../types'

;(globalThis as any).IS_REACT_ACT_ENVIRONMENT = true
window.matchMedia = vi.fn((query: string) => ({ matches: query.includes('reduced-motion'), addEventListener: vi.fn(), removeEventListener: vi.fn() })) as unknown as typeof window.matchMedia
Element.prototype.scrollIntoView = vi.fn()
const pods: APIResource = { group: '', version: 'v1', kind: 'Pod', name: 'pods', namespaced: true, isCrd: false, verbs: ['get', 'list'] }
const pod = { apiVersion: 'v1', kind: 'Pod', metadata: { name: 'example', namespace: 'test', uid: 'pod-id' }, spec: { containers: [{ name: 'app', image: 'example' }] }, status: { phase: 'Running' } }
let root: ReturnType<typeof createRoot>
let host: HTMLDivElement

afterEach(() => { act(() => root?.unmount()); host?.remove(); vi.restoreAllMocks(); localStorage.clear() })

describe('custom resource kind view', () => {
  it('keeps sidebar navigation while disabling table keys and column settings, then restores the table on null', () => {
    host = document.createElement('div'); document.body.append(host); root = createRoot(host)
    const selected = vi.fn()
    const storageRead = vi.spyOn(Storage.prototype, 'getItem')
    const storageWrite = vi.spyOn(Storage.prototype, 'setItem')
    const render = (custom: boolean | undefined) => act(() => root.render(<KeyboardShortcutProvider><ResourcesView
      namespaces={['test']}
      apiResources={[pods]}
      resourceCounts={{ Pod: 1 }}
      selectedKindQuery={{ isLoading: false, data: [pod], resourceName: 'pods', group: '' }}
      locationPathname="/resources/pods"
      locationSearch=""
      onNavigate={() => {}}
      onResourceClick={selected}
      renderKindView={kind => custom === undefined ? false : custom ? <div data-testid="kind-view">Custom {kind.kind}</div> : null}
    /></KeyboardShortcutProvider>))
    render(true)
    expect(host.querySelector('[data-testid="kind-view"]')?.textContent).toBe('Custom Pod')
    expect(host.querySelectorAll('table')).toHaveLength(0)
    expect(host.textContent).toContain('Workloads')
    act(() => document.body.dispatchEvent(new KeyboardEvent('keydown', { key: 'j', bubbles: true })))
    act(() => document.body.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true })))
    expect(selected).not.toHaveBeenCalled()
    expect(storageRead.mock.calls.some(([key]) => String(key).startsWith('radar-columns-'))).toBe(false)
    expect(storageWrite.mock.calls.some(([key]) => String(key).startsWith('radar-columns-'))).toBe(false)
    render(false)
    expect(host.querySelector('[data-testid="kind-view"]')).toBeNull()
    expect(host.querySelector('table')).not.toBeNull()
    expect(storageRead.mock.calls.some(([key]) => key === 'radar-columns-pods')).toBe(true)
    act(() => document.body.dispatchEvent(new KeyboardEvent('keydown', { key: 'j', bubbles: true })))
    act(() => document.body.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true })))
    expect(selected).toHaveBeenCalledWith(expect.objectContaining({ kind: 'pods', namespace: 'test', name: 'example' }))
    render(undefined)
    expect(host.querySelector('table')).not.toBeNull()
  })
})

it('closes bulk dialogs when the same kind switches to a custom view and keeps the inspected resource', async () => {
  host = document.createElement('div'); document.body.append(host); root = createRoot(host)
  const selected = vi.fn()
  const remove = vi.fn()
  const render = (custom: boolean) => act(() => root.render(<KeyboardShortcutProvider><ResourcesView
    namespaces={['test']}
    apiResources={[pods]}
    resourceCounts={{ Pod: 1 }}
    selectedKindQuery={{ isLoading: false, data: [pod], resourceName: 'pods', group: '' }}
    selectedResource={{ kind: 'pods', group: '', namespace: 'test', name: 'example' }}
    locationPathname="/resources/pods"
    locationSearch=""
    onNavigate={() => {}}
    onResourceClick={selected}
    onBulkDelete={remove}
    renderKindView={() => custom ? <div data-testid="custom">Custom</div> : null}
  /></KeyboardShortcutProvider>))
  render(false)
  act(() => document.body.dispatchEvent(new KeyboardEvent('keydown', { key: 'b', bubbles: true })))
  act(() => host.querySelector<HTMLInputElement>('input[title="Select all"]')!.click())
  expect(host.textContent).toContain('1 selected')
  act(() => [...host.querySelectorAll('button')].find(b => b.textContent?.trim() === 'Delete')!.click())
  expect(document.querySelector('[role="dialog"]')?.textContent).toContain('Delete 1 Pod?')
  render(true)
  await act(async () => { await new Promise(resolve => setTimeout(resolve, 300)) })
  expect(host.querySelector('[data-testid="custom"]')).not.toBeNull()
  expect(document.querySelector('[role="dialog"]')).toBeNull()
  render(false)
  expect(host.textContent).not.toContain('1 selected')
  expect(host.querySelector<HTMLInputElement>('input[title="Select all"]')!.checked).toBe(false)
  expect(document.querySelector('[role="dialog"]')).toBeNull()
  act(() => host.querySelector<SVGElement>('button .lucide-git-compare')!.closest<HTMLButtonElement>('button')!.click())
  act(() => document.body.dispatchEvent(new KeyboardEvent('keydown', { key: 'j', bubbles: true })))
  act(() => document.body.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true })))
  expect(host.querySelector('[aria-label="Compare resources tray"]')?.textContent).toContain('example')
  render(true)
  render(false)
  expect(host.querySelector('[aria-label="Compare resources tray"]')).toBeNull()
  expect(remove).not.toHaveBeenCalled()
  expect(selected).not.toHaveBeenCalled()
})

it('keeps sidebar kind shortcuts active while a custom view is shown', () => {
  host = document.createElement('div'); document.body.append(host); root = createRoot(host)
  const deployments: APIResource = { group: 'apps', version: 'v1', kind: 'Deployment', name: 'deployments', namespaced: true, isCrd: false, verbs: ['get', 'list'] }
  act(() => root.render(<KeyboardShortcutProvider><ResourcesView
    namespaces={['test']}
    apiResources={[pods, deployments]}
    resourceCounts={{ Pod: 1, Deployment: 1 }}
    locationPathname="/resources/pods"
    locationSearch=""
    onNavigate={() => {}}
    renderKindView={kind => <div data-testid="kind-view">Custom {kind.kind}</div>}
  /></KeyboardShortcutProvider>))
  expect(host.querySelector('[data-testid="kind-view"]')?.textContent).toBe('Custom Pod')
  act(() => document.body.dispatchEvent(new KeyboardEvent('keydown', { key: ']', bubbles: true })))
  expect(host.querySelector('[data-testid="kind-view"]')?.textContent).not.toBe('Custom Pod')
  act(() => document.body.dispatchEvent(new KeyboardEvent('keydown', { key: '[', bubbles: true })))
  expect(host.querySelector('[data-testid="kind-view"]')?.textContent).toBe('Custom Pod')
})

it('skips hidden-table sort and filter aggregation for a loaded list, then resumes them with the table', () => {
  host = document.createElement('div'); document.body.append(host); root = createRoot(host)
  const getSortValue = vi.fn((resource: typeof pod) => resource.metadata.name)
  const getFilterValue = vi.fn((resource: typeof pod) => resource.metadata.name)
  const extraColumns = [{ key: 'fixture-rank', label: 'Fixture rank', render: () => null, getSortValue, getFilterValue }]
  const list = [pod, { ...pod, metadata: { ...pod.metadata, name: 'another', uid: 'another-id' } }]
  localStorage.setItem('radar-sort-pods', JSON.stringify({ column: 'fixture-rank', direction: 'asc' }))
  const render = (custom: boolean, data = list) => act(() => root.render(<KeyboardShortcutProvider><ResourcesView
    namespaces={['test']}
    apiResources={[pods]}
    resourceCounts={{ Pod: data.length }}
    selectedKindQuery={{ isLoading: false, data, resourceName: 'pods', group: '' }}
    locationPathname="/resources/pods"
    locationSearch=""
    onNavigate={() => {}}
    extraLeadingColumns={extraColumns}
    renderKindView={() => custom ? <div data-testid="kind-view">Custom</div> : null}
  /></KeyboardShortcutProvider>))
  render(true)
  expect(getSortValue).not.toHaveBeenCalled()
  expect(getFilterValue).not.toHaveBeenCalled()
  render(false)
  expect(getSortValue).toHaveBeenCalled()
  expect(getFilterValue).toHaveBeenCalled()
  getSortValue.mockClear(); getFilterValue.mockClear()
  render(true, [...list])
  expect(getSortValue).not.toHaveBeenCalled()
  expect(getFilterValue).not.toHaveBeenCalled()
  render(false)
  expect(getSortValue).toHaveBeenCalled()
  expect(getFilterValue).toHaveBeenCalled()
})

const deployments: APIResource = { group: 'apps', version: 'v1', kind: 'Deployment', name: 'deployments', namespaced: true, isCrd: false, verbs: ['get', 'list'] }
const widgets: APIResource = { group: 'example.com', version: 'v1', kind: 'Widget', name: 'widgets', namespaced: true, isCrd: true, verbs: ['get', 'list'] }

it.each(['Classifier', 'ManagementClusterClassifier'])('shows late %s counts and updates them on refresh', kind => {
  const group = 'lib.projectsveltos.io'
  const name = kind.toLowerCase() + 's'
  const resource = { ...widgets, group, kind, name, namespaced: false }
  const item = { apiVersion: group + '/v1beta1', kind, metadata: { name: 'second', uid: 'second-id' },
    spec: { classifierLabels: [{ key: 'tier', value: 'blue' }] } }
  host = document.createElement('div')
  document.body.append(host)
  root = createRoot(host)
  const render = (count?: number, failed = false) => act(() => root.render(<KeyboardShortcutProvider>
    <VirtuosoMockContext.Provider value={{ viewportHeight: 500, itemHeight: 36 }}>
      <ResourcesView
        namespaces={[]}
        apiResources={[resource]}
        resourceCounts={{ [kind]: 1 }}
        selectedKindQuery={{
          isLoading: count === undefined, resourceName: name, group,
          data: count === undefined ? [] : [item],
          sveltosClassifications: count === undefined ? undefined : { 'second-id': { matched: count, problems: count, failed, incomplete: count === 2 } },
        }}
        locationPathname={`/resources/${name}`}
        locationSearch={`?apiGroup=${group}`}
        onNavigate={() => {}}
        onResourceClick={() => {}}
      />
    </VirtuosoMockContext.Provider>
  </KeyboardShortcutProvider>))
  render()
  render(3)
  expect(host.textContent).toContain('Matches')
  expect(host.textContent).toContain('Needs attention')
  const cells = () => Array.from(host.querySelectorAll('td'), cell => cell.textContent)
  expect(cells().filter(value => value === '3')).toHaveLength(2)
  render(2)
  expect(cells().filter(value => value?.trim() === '2 in view')).toHaveLength(2)
  if (kind === 'ManagementClusterClassifier') {
    render(0, true)
    expect(cells()).toContain('Failed 0')
    render(3, true)
    expect(cells()).toContain('Failed 3')
  }
})

const checkboxKey = 'radar-resource-checkboxes'
const key = (value: string) => act(() => document.body.dispatchEvent(new KeyboardEvent('keydown', { key: value, bubbles: true })))
const press = (target: Element, value: string) => act(() => { target.dispatchEvent(new KeyboardEvent('keydown', { key: value, bubbles: true })) })
const required = <T extends Element>(selector: string, parent: ParentNode = host): T => {
  const element = parent.querySelector<T>(selector)
  if (!element) throw new Error(`Missing element: ${selector}`)
  return element
}
const clickButton = (label: string, parent: ParentNode = host) => {
  const button = [...parent.querySelectorAll('button')].find(candidate => candidate.textContent?.trim() === label)
  if (!button) throw new Error(`Missing button: ${label}`)
  act(() => button.click())
}
const renderBulkTable = (initialKind = pods, bulkEnabled = true) => {
  const selected = vi.fn()
  const restart = vi.fn<NonNullable<ComponentProps<typeof ResourcesView>['onBulkRestart']>>()
  const remove = vi.fn<NonNullable<ComponentProps<typeof ResourcesView>['onBulkDelete']>>()
  host = document.createElement('div'); document.body.append(host); root = createRoot(host)
  const render = (kind = initialKind, items = [pod]) => act(() => root.render(<VirtuosoMockContext.Provider value={{ viewportHeight: 1000, itemHeight: 36 }}><KeyboardShortcutProvider><ResourcesView
    namespaces={['test']}
    apiResources={[pods, deployments, widgets]}
    resourceCounts={{ [kind.kind]: items.length }}
    selectedKindQuery={{ isLoading: false, data: items, resourceName: kind.name, group: kind.group }}
    locationPathname={`/resources/${kind.name}`}
    locationSearch={kind.group ? `?apiGroup=${kind.group}` : ''}
    onNavigate={() => {}}
    onResourceClick={selected}
    onBulkDelete={bulkEnabled ? remove : undefined}
    onBulkRestart={bulkEnabled ? restart : undefined}
  /></KeyboardShortcutProvider></VirtuosoMockContext.Provider>))
  render()
  return { selected, remove, restart, render }
}

const alwaysShow = 'button[aria-label="Always show selection checkboxes"]'
const pinned = () => host.querySelector(alwaysShow)?.getAttribute('aria-pressed')

it.each([pods, deployments, widgets])('shows $kind checkboxes on hover by default, and always once asked', kind => {
  renderBulkTable(kind)
  const box = () => required<HTMLInputElement>('input[aria-label="Select test/example"]')
  expect(box().className).toContain('opacity-0')
  expect(box().className).toContain('group-hover/row:opacity-100')
  expect(box().className).toContain('focus-visible:opacity-100')
  expect(box().className).toContain('any-pointer-coarse:opacity-100')
  act(() => required<HTMLButtonElement>(alwaysShow).click())
  expect(box().className).not.toContain('opacity-0')
  expect(host.textContent).not.toContain('0 selected')
  expect(localStorage.getItem(checkboxKey)).toBe('true')
})

it('shows every checkbox once a row is selected, and keeps the selection when they are set to always show', () => {
  const { render, selected } = renderBulkTable()
  render(pods, [pod, { ...pod, metadata: { ...pod.metadata, name: 'second', uid: 'second-id' } }])
  act(() => required<HTMLInputElement>('input[aria-label="Select test/example"]').click())
  expect(selected).not.toHaveBeenCalled()
  expect(host.textContent).toContain('1 selected')
  expect(required('input[aria-label="Select test/second"]').className).not.toContain('opacity-0')
  key('b')
  expect(host.textContent).toContain('1 selected')
})

it('floats the selection bar without taking room from the table', () => {
  renderBulkTable()
  const spacer = () => required<HTMLTableCellElement>('tfoot td').style.height
  const before = spacer()
  act(() => required<HTMLInputElement>('input[aria-label="Select test/example"]').click())
  const bar = required('[role="region"][aria-label="Selected rows"]')
  expect(bar.textContent).toContain('1 selected')
  expect(bar.parentElement?.className).toContain('absolute')
  expect(bar.parentElement?.parentElement?.className).toContain('h-0')
  expect(spacer()).toBe(before)
})

it('selects the highlighted row from the keyboard', () => {
  renderBulkTable()
  key('x')
  expect(host.textContent).not.toContain('1 selected')
  key('j')
  expect(required('input[aria-label="Select test/example"]').className).not.toContain('opacity-0')
  key('x')
  expect(host.textContent).toContain('1 selected')
  key('x')
  expect(host.textContent).not.toContain('1 selected')
})

const named = (name: string) => ({ ...pod, metadata: { ...pod.metadata, name, uid: `${name}-uid` } })

it('labels the header checkbox by what a click does', () => {
  const { render } = renderBulkTable()
  render(pods, [named('one'), named('two')])
  act(() => required<HTMLInputElement>('input[aria-label="Select test/one"]').click())
  act(() => required<HTMLInputElement>('input[title="Select all"]').click())
  expect(host.textContent).toContain('2 selected')
  act(() => required<HTMLInputElement>('input[title="Deselect all"]').click())
  expect(host.textContent).not.toContain('selected')
})

it('marks the highlighted row when it is already selected', () => {
  const { render } = renderBulkTable()
  render(pods, [named('one'), named('two')])
  act(() => required<HTMLInputElement>('input[title="Select all"]').click())
  key('j')
  const cell = (name: string) => required(`input[aria-label="Select test/${name}"]`).closest('td')!
  expect(cell('one').className).toContain('selection-ring')
  expect(cell('two').className).not.toContain('selection-ring')
})

it('does not change the selection from the keyboard behind an open confirmation', () => {
  const { render, remove } = renderBulkTable()
  render(pods, [named('one'), named('two')])
  act(() => required<HTMLInputElement>('input[aria-label="Select test/one"]').click())
  key('j'); key('j')
  clickButton('Delete')
  const dialog = required<HTMLElement>('[role="dialog"]', document)
  press(dialog, 'x'); press(dialog, ']')
  expect(dialog.textContent).toContain('Delete 1 Pod?')
  clickButton('Delete 1 resource', dialog)
  expect(remove.mock.calls[0][0].map(item => item.name)).toEqual(['one'])
  key('x')
  expect(host.textContent).toContain('2 selected')
})

it('keeps the table keys working after a row is ticked with the mouse', () => {
  const { render } = renderBulkTable()
  render(pods, [named('one'), named('two')])
  const one = required<HTMLInputElement>('input[aria-label="Select test/one"]')
  act(() => one.click())
  press(one, 'j'); press(one, 'j'); press(one, 'x')
  expect(host.textContent).toContain('2 selected')
})

it('lets Enter press the focused selection bar button instead of opening the highlighted row', () => {
  const { selected } = renderBulkTable()
  key('j'); key('x')
  press(required('[aria-label="Clear selection"]'), 'Enter')
  expect(selected).not.toHaveBeenCalled()
  key('Enter')
  expect(selected).toHaveBeenCalledOnce()
})

it('never lets a hidden selected row join an open confirmation', () => {
  const { render, remove } = renderBulkTable()
  const onNode = (name: string, nodeName: string) => ({ ...named(name), spec: { ...pod.spec, nodeName } })
  render(pods, [onNode('one', 'east'), onNode('two', 'west')])
  act(() => required<HTMLInputElement>('input[title="Select all"]').click())
  act(() => required<HTMLButtonElement>('button[aria-label="Filter by Node"]').click())
  act(() => required<HTMLElement>('button span[title="east"]').click())
  expect(host.textContent).toContain('1 selected')
  clickButton('Delete')
  render(pods, [onNode('one', 'east'), onNode('two', 'east')])
  const dialog = required<HTMLElement>('[role="dialog"]', document)
  expect(dialog.textContent).toContain('Delete 1 Pod?')
  clickButton('Delete 1 resource', dialog)
  expect(remove.mock.calls[0][0].map(item => item.name)).toEqual(['one'])
})

it('lists an exact filter match first, however many longer values contain it', () => {
  const { render } = renderBulkTable()
  const onNode = (nodeName: string, i: number) => ({ ...pod, metadata: { ...pod.metadata, name: `${nodeName}-${i}`, uid: `${nodeName}-${i}` }, spec: { ...pod.spec, nodeName } })
  const busy = Array.from({ length: 101 }, (_, i) => `pool-${i}`).flatMap(node => [onNode(node, 0), onNode(node, 1)])
  render(pods, [...busy, onNode('pool', 0)])
  act(() => required<HTMLButtonElement>('button[aria-label="Filter by Node"]').click())
  const search = required<HTMLInputElement>('input[placeholder="Search 102 values"]')
  act(() => {
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value')!.set!.call(search, 'pool')
    search.dispatchEvent(new Event('input', { bubbles: true }))
  })
  const listed = [...host.querySelectorAll('button span[title^="pool"]')].map(value => value.textContent)
  expect(listed).toHaveLength(100)
  expect(listed[0]).toBe('pool')
})

it('leaves x to the page where rows cannot be selected', () => {
  const claimsX = () => {
    const event = new KeyboardEvent('keydown', { key: 'x', bubbles: true, cancelable: true })
    act(() => { document.body.dispatchEvent(event) })
    return event.defaultPrevented
  }
  renderBulkTable(pods, false)
  key('j')
  expect(claimsX()).toBe(false)
  act(() => root.unmount()); host.remove()

  renderBulkTable()
  key('j')
  expect(claimsX()).toBe(true)
  act(() => required<HTMLButtonElement>('button:has(.lucide-git-compare)').click())
  expect(claimsX()).toBe(false)
})

it('remembers both visibility choices across remounts without remembering selected rows', () => {
  renderBulkTable()
  key('b')
  act(() => required<HTMLInputElement>('input[title="Select all"]').click())
  expect(host.textContent).toContain('1 selected')
  act(() => root.unmount()); host.remove()
  renderBulkTable(deployments)
  expect(pinned()).toBe('true')
  expect(host.textContent).not.toContain('1 selected')
  key('b')
  expect(localStorage.getItem(checkboxKey)).toBe('false')
  act(() => root.unmount()); host.remove()
  renderBulkTable()
  expect(pinned()).toBe('false')
})

const owned = (name: string, kind?: string, apiVersion = 'apps/v1') => ({
  ...pod,
  metadata: { ...pod.metadata, name, uid: `${name}-uid`, ownerReferences: kind ? [{ apiVersion, kind, name: 'owner', uid: 'owner-uid', controller: true }] : undefined },
})
const dialog = () => required<HTMLElement>('[role="dialog"]', document)

it('restarts only the Pods a controller replaces, and says which are left alone', () => {
  const { render, restart } = renderBulkTable()
  render(pods, [owned('web', 'StatefulSet'), owned('bare')])
  act(() => required<HTMLInputElement>('input[title="Select all"]').click())
  clickButton('Restart')
  expect(dialog().textContent).toContain('Restart 1 Pod?')
  expect(dialog().textContent).toContain('PodDisruptionBudgets are not checked.')
  expect(dialog().textContent).toContain('1 Pod left alone')
  expect(dialog().textContent).toContain('test/bareNo controller, so nothing would bring it back.')
  clickButton('Restart 1 Pod', dialog())
  expect(restart).toHaveBeenCalledTimes(1)
  expect(restart.mock.calls[0][0]).toEqual([{ kind: 'pods', group: '', namespace: 'test', name: 'web', uid: 'web-uid' }])
})

it('keeps only the refused Pods selected after a partial restart', () => {
  const { render, restart } = renderBulkTable()
  render(pods, [owned('web', 'StatefulSet'), owned('db', 'StatefulSet')])
  act(() => required<HTMLInputElement>('input[title="Select all"]').click())
  clickButton('Restart')
  clickButton('Restart 2 Pods', dialog())
  act(() => restart.mock.calls[0][1]?.onSuccess?.([{ namespace: 'test', name: 'db', uid: 'db-uid' }]))
  expect(host.textContent).toContain('1 selected')
  expect(required<HTMLInputElement>('input[aria-label="Select test/db"]').checked).toBe(true)
  expect(required<HTMLInputElement>('input[aria-label="Select test/web"]').checked).toBe(false)
})

it('keeps rows selected while a restart was running', () => {
  const { render, restart } = renderBulkTable()
  render(pods, [owned('web', 'StatefulSet'), owned('db', 'StatefulSet'), owned('bare')])
  act(() => required<HTMLInputElement>('input[aria-label="Select test/web"]').click())
  act(() => required<HTMLInputElement>('input[aria-label="Select test/bare"]').click())
  clickButton('Restart')
  clickButton('Restart 1 Pod', dialog())
  act(() => required<HTMLInputElement>('input[aria-label="Select test/db"]').click())
  act(() => restart.mock.calls[0][1]?.onSuccess?.([]))
  const checked = (name: string) => required<HTMLInputElement>(`input[aria-label="Select test/${name}"]`).checked
  expect([checked('web'), checked('bare'), checked('db')]).toEqual([false, false, true])
})

it('closes the restart confirmation at once, and a late answer leaves a newer one open', () => {
  const { render, restart } = renderBulkTable()
  render(pods, [owned('web', 'StatefulSet'), owned('db', 'StatefulSet')])
  act(() => required<HTMLInputElement>('input[aria-label="Select test/web"]').click())
  clickButton('Restart')
  clickButton('Restart 1 Pod', dialog())
  expect(document.querySelector('[role="dialog"]')).toBeNull()
  act(() => required<HTMLInputElement>('input[aria-label="Select test/db"]').click())
  clickButton('Restart')
  act(() => restart.mock.calls[0][1]?.onSuccess?.([]))
  expect(dialog().textContent).toContain('PodDisruptionBudgets are not checked.')
  expect(dialog().textContent).toContain('Restart 2 Pods?')
})

it('offers nothing to confirm when no selected Pod would come back', () => {
  const { render } = renderBulkTable()
  render(pods, [owned('bare')])
  act(() => required<HTMLInputElement>('input[title="Select all"]').click())
  clickButton('Restart')
  expect(dialog().textContent).toContain('Nothing to restart')
  const confirm = [...dialog().querySelectorAll('button')].find(b => b.textContent === 'Restart 0 Pods')
  expect(confirm?.disabled).toBe(true)
})

it('never adds a Job that finishes while the confirmation is open', () => {
  const jobs: APIResource = { ...pods, group: 'batch', kind: 'Job', name: 'jobs' }
  const { render, restart } = renderBulkTable(jobs)
  const job = (name: string, finished: boolean) => ({ ...owned(name), apiVersion: 'batch/v1', kind: 'Job', spec: {}, status: { conditions: finished ? [{ type: 'Complete', status: 'True' }] : [] } }) as never
  render(jobs, [job('done', true), job('busy', false)])
  act(() => required<HTMLInputElement>('input[title="Select all"]').click())
  clickButton('Re-run')
  render(jobs, [job('done', true), job('busy', true)])
  expect(dialog().textContent).toContain('Re-run 1 Job?')
  clickButton('Re-run 1 Job', dialog())
  expect(restart.mock.calls[0][0].map(item => item.name)).toEqual(['done'])
})

it('re-runs built-in Jobs, not Jobs of another API group', () => {
  const jobs: APIResource = { ...pods, group: 'batch', kind: 'Job', name: 'jobs' }
  const { render, restart } = renderBulkTable(jobs)
  const done = { ...owned('nightly-1', 'CronJob', 'batch/v1'), apiVersion: 'batch/v1', kind: 'Job', spec: {}, status: { conditions: [{ type: 'Complete', status: 'True' }] } }
  render(jobs, [done as never])
  act(() => required<HTMLInputElement>('input[title="Select all"]').click())
  clickButton('Re-run')
  expect(dialog().textContent).toContain('1 came from a CronJob.')
  expect(dialog().textContent).toContain('older runs and their logs may be removed')
  expect(dialog().textContent).not.toContain('The original stays')
  clickButton('Re-run 1 Job', dialog())
  expect(restart.mock.calls[0][0]).toEqual([{ kind: 'jobs', group: 'batch', namespace: 'test', name: 'nightly-1', uid: 'nightly-1-uid' }])

  act(() => root.unmount()); host.remove()
  renderBulkTable({ ...jobs, group: 'batch.volcano.sh', isCrd: true })
  act(() => required<HTMLInputElement>('input[title="Select all"]').click())
  expect([...host.querySelectorAll('button')].some(b => ['Re-run', 'Restart'].includes(b.textContent ?? ''))).toBe(false)
})

it('keeps keyboard activation for inspection while checkboxes select', () => {
  const { selected } = renderBulkTable()
  key('b')
  act(() => required<HTMLInputElement>('input[title="Select all"]').click())
  expect(selected).not.toHaveBeenCalled()
  expect(host.textContent).toContain('1 selected')
  key('j'); key('Enter')
  expect(selected).toHaveBeenCalledTimes(1)
  expect(host.textContent).toContain('1 selected')
  key('Escape')
  expect(host.textContent).not.toContain('1 selected')
  expect(host.querySelector('input[title="Select all"]')).not.toBeNull()
  act(() => required<HTMLInputElement>('input[title="Select all"]').click())
  act(() => required<HTMLButtonElement>('button[aria-label="Clear selection"]').click())
  expect(host.textContent).not.toContain('1 selected')
  expect(localStorage.getItem(checkboxKey)).toBe('true')
})

it('temporarily hides checkboxes for compare and clears selection on kind changes', () => {
  const { render } = renderBulkTable()
  key('b')
  act(() => required<HTMLInputElement>('input[title="Select all"]').click())
  act(() => required<HTMLButtonElement>('button:has(.lucide-git-compare)').click())
  expect(host.querySelector('input[title="Select all"]')).toBeNull()
  key('Escape')
  expect(host.querySelector('input[title="Select all"]')).not.toBeNull()
  expect(host.textContent).not.toContain('1 selected')
  act(() => required<HTMLInputElement>('input[title="Select all"]').click())
  render(deployments)
  expect(host.querySelector('input[title="Select all"]')).not.toBeNull()
  expect(host.textContent).not.toContain('1 selected')
  render(widgets)
  expect(host.querySelector('input[title="Select all"]')).not.toBeNull()
  expect(localStorage.getItem(checkboxKey)).toBe('true')
})

it('can show selection from compare without turning off the saved preference', () => {
  localStorage.setItem(checkboxKey, 'true')
  renderBulkTable()
  act(() => required<HTMLButtonElement>('button:has(.lucide-git-compare)').click())
  key('b')
  expect(host.querySelector('[aria-label="Compare resources tray"]')).toBeNull()
  expect(host.querySelector('input[title="Select all"]')).not.toBeNull()
  expect(localStorage.getItem(checkboxKey)).toBe('true')
})

it('confirms bulk deletion and clears successful selection without hiding checkboxes', () => {
  const { remove } = renderBulkTable()
  key('b')
  act(() => required<HTMLInputElement>('input[title="Select all"]').click())
  clickButton('Delete')
  const dialog = required<HTMLElement>('[role="dialog"]', document)
  expect(dialog.textContent).toContain('Delete 1 Pod?')
  expect(remove).not.toHaveBeenCalled()
  clickButton('Delete 1 resource', dialog)
  expect(remove).toHaveBeenCalledWith([{ kind: 'pods', group: '', namespace: 'test', name: 'example', uid: 'pod-id' }], expect.objectContaining({ force: false }))
  act(() => remove.mock.calls[0]?.[1]?.onSuccess?.())
  expect(host.textContent).not.toContain('1 selected')
  expect(host.querySelector('input[title="Select all"]')).not.toBeNull()
  expect(localStorage.getItem(checkboxKey)).toBe('true')
})

it.each([
  ['Namespace', '', 'namespaces', 'Everything in this namespace is deleted too.'],
  ['CustomResourceDefinition', 'apiextensions.k8s.io', 'customresourcedefinitions', 'Every resource of this kind is deleted too, across the cluster.'],
])('says what else goes when deleting a %s in bulk', (kind, group, name, warning) => {
  const { render } = renderBulkTable()
  render({ ...pods, kind, group, name, namespaced: false }, [{ ...pod, kind }])
  act(() => required<HTMLInputElement>('input[title="Select all"]').click())
  clickButton('Delete')
  expect(required('[role="dialog"]', document).textContent).toContain(warning)
})

it('requires a new bulk confirmation after submission without clearing uncertain selection', async () => {
  const { remove, render } = renderBulkTable()
  const other = { ...pod, metadata: { ...pod.metadata, name: 'remaining', uid: 'remaining-id' } }
  render(pods, [pod, other])
  key('b')
  act(() => required<HTMLInputElement>('input[title="Select all"]').click())
  clickButton('Delete')
  const dialog = required<HTMLElement>('[role="dialog"]', document)
  clickButton('Delete 2 resources', dialog)
  expect(remove).toHaveBeenCalledTimes(1)
  expect(remove.mock.calls[0]?.[0]).toHaveLength(2)
  expect(dialog.closest('[inert]')).not.toBeNull()
  expect(host.textContent).toContain('2 selected')

  render(pods, [other])
  await act(async () => { await new Promise(resolve => setTimeout(resolve, 300)) })
  expect(document.querySelector('[role="dialog"]')).toBeNull()
  expect(host.textContent).toContain('1 selected')
  expect(remove).toHaveBeenCalledTimes(1)
  clickButton('Delete')
  const nextDialog = required<HTMLElement>('[role="dialog"]', document)
  expect(nextDialog.textContent).toContain('Delete 1 Pod?')
  clickButton('Delete 1 resource', nextDialog)
  expect(remove.mock.calls[1]?.[0]).toEqual([{ kind: 'pods', group: '', namespace: 'test', name: 'remaining', uid: 'remaining-id' }])
})

it.each(['false', 'garbage', 'null', '1'])('ignores invalid or disabled visibility value %s', value => {
  localStorage.setItem(checkboxKey, value)
  renderBulkTable()
  expect(pinned()).toBe('false')
})

it('keeps toggling usable when browser storage is unavailable', () => {
  vi.spyOn(Storage.prototype, 'getItem').mockImplementation(() => { throw new Error('Storage unavailable') })
  vi.spyOn(Storage.prototype, 'setItem').mockImplementation(() => { throw new Error('Storage unavailable') })
  renderBulkTable()
  expect(pinned()).toBe('false')
  key('b')
  expect(pinned()).toBe('true')
  key('b')
  expect(pinned()).toBe('false')
})

it('does not offer selection without a bulk action callback even with saved visibility', () => {
  localStorage.setItem(checkboxKey, 'true')
  renderBulkTable(pods, false)
  expect(host.querySelector('input[title="Select all"]')).toBeNull()
  expect(host.querySelector('button .lucide-list-checks')).toBeNull()
  key('b')
  expect(host.querySelector('input[title="Select all"]')).toBeNull()
  expect(localStorage.getItem(checkboxKey)).toBe('true')
})

it('closes single-delete confirmation on submission but keeps the inspected resource until known success', () => {
  const remove = vi.fn<NonNullable<ComponentProps<typeof ResourceActionsBar>['onDelete']>>()
  const close = vi.fn()
  host = document.createElement('div'); document.body.append(host); root = createRoot(host)
  act(() => root.render(<ResourceActionsBar
    resource={{ kind: 'pods', namespace: 'test', name: 'example' }}
    data={pod}
    onDelete={remove}
    onClose={close}
  />))
  act(() => required<SVGElement>('svg[class*="trash"]').closest<HTMLButtonElement>('button')!.click())
  const dialog = required<HTMLElement>('[role="dialog"]', document)
  clickButton('Delete', dialog)
  expect(remove).toHaveBeenCalledTimes(1)
  expect(dialog.closest('[inert]')).not.toBeNull()
  expect(close).not.toHaveBeenCalled()
  act(() => remove.mock.calls[0]?.[1]?.onSuccess?.())
  expect(close).toHaveBeenCalledTimes(1)
})

it('preserves rows selected after a bulk delete was submitted', () => {
  const { remove, render } = renderBulkTable()
  key('b')
  act(() => required<HTMLInputElement>('input[title="Select all"]').click())
  clickButton('Delete')
  clickButton('Delete 1 resource', required<HTMLElement>('[role="dialog"]', document))
  const other = { ...pod, metadata: { ...pod.metadata, name: 'remaining', uid: 'remaining-id' } }
  render(pods, [pod, other])
  act(() => required<HTMLInputElement>('input[title="Select all"]').click())
  expect(host.textContent).toContain('2 selected')
  act(() => remove.mock.calls[0]?.[1]?.onSuccess?.())
  expect(host.textContent).toContain('1 selected')
  render(pods, [other])
  expect(host.textContent).toContain('1 selected')
})

it.each(['name', 'uid'])('does not close a newly inspected resource after an earlier delete succeeds (%s)', change => {
  const remove = vi.fn<NonNullable<ComponentProps<typeof ResourceActionsBar>['onDelete']>>()
  const close = vi.fn()
  host = document.createElement('div'); document.body.append(host); root = createRoot(host)
  const render = (name: string, uid: string, deleting = false) => act(() => root.render(<ResourceActionsBar
    resource={{ kind: 'pods', namespace: 'test', name }}
    data={{ ...pod, metadata: { ...pod.metadata, name, uid } }}
    onDelete={remove}
    onClose={close}
    isDeleting={deleting}
  />))
  render('example', 'original')
  act(() => required<HTMLButtonElement>('button[aria-label="Delete resource"]').click())
  clickButton('Delete', required<HTMLElement>('[role="dialog"]', document))
  render(change === 'name' ? 'other' : 'example', 'replacement', true)
  expect(required<HTMLButtonElement>('button[aria-label="Deleting resource"]').disabled).toBe(true)
  act(() => remove.mock.calls[0]?.[1]?.onSuccess?.())
  expect(close).not.toHaveBeenCalled()
})

it('ignores a delete success callback after its action bar is unmounted', () => {
  const remove = vi.fn<NonNullable<ComponentProps<typeof ResourceActionsBar>['onDelete']>>()
  const close = vi.fn()
  host = document.createElement('div'); document.body.append(host); root = createRoot(host)
  act(() => root.render(<ResourceActionsBar resource={{ kind: 'pods', namespace: 'test', name: 'example' }} data={pod} onDelete={remove} onClose={close} />))
  act(() => required<HTMLButtonElement>('button[aria-label="Delete resource"]').click())
  clickButton('Delete', required<HTMLElement>('[role="dialog"]', document))
  act(() => root.render(<div>Another view</div>))
  act(() => remove.mock.calls[0]?.[1]?.onSuccess?.())
  expect(close).not.toHaveBeenCalled()
})
