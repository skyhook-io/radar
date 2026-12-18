// @vitest-environment jsdom
import { act, useEffect, useState } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, beforeEach, describe, expect, it, vi, type MockInstance } from 'vitest'
import type { TimelineEvent } from '../../types'
import { TimelineSwimlanes, type TimeWindow } from './TimelineSwimlanes'
import type { PinnedLaneRef } from '../../utils/resource-hierarchy'

const now = Date.now()
const events: TimelineEvent[] = ['a', 'b', 'c'].map((name, i) => ({
  id: `ev-${name}`, timestamp: new Date(now - (i + 1) * 10 * 60_000).toISOString(), source: 'informer',
  kind: 'Deployment', namespace: 'shop', name, eventType: 'update',
}))

let host: HTMLDivElement
let root: Root
let consoleError: MockInstance<typeof console.error>
let reports: (string | null)[]

// The workload Timeline tab's shape: the host owns the selection, a second
// surface (the event list) changes it, and the compact swimlane mirrors it.
function Host({ compact, initial = null, focusOnMount }: { compact: boolean; initial?: string | null; focusOnMount?: string }) {
  const [selected, setSelected] = useState<string | null>(initial)
  // Like the workload tab opening a reported event: the host's own mount effect
  // runs after the swimlane's, so the swimlane first restores `initial`.
  useEffect(() => { if (focusOnMount) setSelected(focusOnMount) }, [focusOnMount])
  return (
    <>
      {events.map((e) => (
        <button key={e.id} data-list-row={e.id} onClick={() => setSelected(selected === e.id ? null : e.id)} />
      ))}
      <output data-selected={selected ?? ''} />
      <TimelineSwimlanes
        events={events}
        grouping="flat"
        compact={compact}
        selectedEventId={selected}
        onSelectedEventChange={(id) => {
          reports.push(id)
          // Inside act() a report/restore ping-pong never trips React's update
          // depth limit, so without this cap a regression hangs instead of failing.
          if (reports.length > 20) throw new Error(`selection loop: ${reports.slice(-4).join(' -> ')}`)
          setSelected(id)
        }}
      />
    </>
  )
}

const clickListRow = (id: string) => act(() => host.querySelector<HTMLButtonElement>(`[data-list-row="${id}"]`)!.click())
const hostSelection = () => host.querySelector('output')!.getAttribute('data-selected') || null
const highlightedMarkers = () => host.querySelectorAll('[data-selected-event]').length

beforeEach(() => {
  ;(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true
  reports = []
  consoleError = vi.spyOn(console, 'error')
  globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver
  Element.prototype.scrollIntoView = vi.fn()
  host = document.createElement('div')
  document.body.appendChild(host)
  root = createRoot(host)
})

afterEach(() => {
  act(() => root.unmount())
  host.remove()
  consoleError.mockRestore()
})

it.each([true, false])('follows each new selection from another surface without bouncing back (compact=%s)', (compact) => {
  act(() => root.render(<Host compact={compact} />))

  for (const id of ['ev-a', 'ev-b', 'ev-c', 'ev-a']) {
    clickListRow(id)
    expect(hostSelection()).toBe(id)
    expect(highlightedMarkers()).toBe(1)
  }
  expect(reports).toEqual([])
  expect(consoleError).not.toHaveBeenCalled()
})

it('closes when the other surface clears the selection, and reopens', () => {
  act(() => root.render(<Host compact />))

  clickListRow('ev-b')
  clickListRow('ev-b')
  expect(hostSelection()).toBeNull()
  expect(highlightedMarkers()).toBe(0)

  clickListRow('ev-b')
  expect(hostSelection()).toBe('ev-b')
  expect(highlightedMarkers()).toBe(1)
  expect(consoleError).not.toHaveBeenCalled()
})

it('still reports a marker click and its close to the host', () => {
  act(() => root.render(<Host compact={false} />))
  const marker = () => host.querySelector<HTMLButtonElement>('button[aria-label^="● Modified"]')!

  act(() => marker().click())
  const opened = hostSelection()
  expect(opened).not.toBeNull()
  expect(reports).toEqual([opened])

  act(() => marker().click())
  expect(hostSelection()).toBeNull()
  expect(reports).toEqual([opened, null])
  expect(consoleError).not.toHaveBeenCalled()
})

// Events are 10, 20 and 30 minutes old; a marker's accessible name ends with its age.
const markerFor = (id: string) => {
  const age = `${(events.findIndex((e) => e.id === id) + 1) * 10}m ago`
  return [...host.querySelectorAll<HTMLButtonElement>('button[aria-label^="● Modified"]')].find((b) => b.getAttribute('aria-label')!.includes(age))!
}
const highlightedIs = (id: string) => markerFor(id).closest('[data-selected-event]') != null || markerFor(id).hasAttribute('data-selected-event')

it('follows the list back to an event it showed before a marker click', () => {
  act(() => root.render(<Host compact />))

  clickListRow('ev-a')
  act(() => markerFor('ev-b').click())
  expect(hostSelection()).toBe('ev-b')

  clickListRow('ev-a')
  expect(hostSelection()).toBe('ev-a')
  expect(highlightedIs('ev-a')).toBe(true)
  expect(highlightedIs('ev-b')).toBe(false)
})

it('opens a selection whose event arrives after loading, even with another event open', () => {
  const render = (selected: string, shown: TimelineEvent[], isLoading: boolean) =>
    act(() => root.render(
      <TimelineSwimlanes events={shown} isLoading={isLoading} grouping="flat" compact selectedEventId={selected} onSelectedEventChange={(id) => reports.push(id)} />,
    ))

  render('ev-a', events.slice(0, 2), false)
  expect(highlightedIs('ev-a')).toBe(true)

  render('ev-c', events.slice(0, 2), true)
  render('ev-c', events, false)
  expect(highlightedIs('ev-c')).toBe(true)
  expect(highlightedIs('ev-a')).toBe(false)
  expect(reports).toEqual([])
})

it('follows a host that switches the selection while the swimlane is still restoring the old one', () => {
  act(() => root.render(<Host compact initial="ev-a" focusOnMount="ev-b" />))

  expect(hostSelection()).toBe('ev-b')
  expect(highlightedIs('ev-b')).toBe(true)
  expect(highlightedIs('ev-a')).toBe(false)
  expect(consoleError).not.toHaveBeenCalled()
})

const renderControlled = (selected: string | null, shown: TimelineEvent[], isLoading = false) =>
  act(() => root.render(
    <TimelineSwimlanes events={shown} isLoading={isLoading} grouping="flat" selectedEventId={selected} onSelectedEventChange={(id) => reports.push(id)} />,
  ))

it('keeps a linked event that is still loading, then opens it', () => {
  renderControlled('ev-b', [], true)
  expect(reports).toEqual([])

  renderControlled('ev-b', events)
  expect(highlightedIs('ev-b')).toBe(true)
  expect(reports).toEqual([])
})

it('reports a linked event that is on no row once loading has settled, once', () => {
  renderControlled('gone', events)
  renderControlled('gone', events)
  expect(reports).toEqual([null])
})

it('reopens an event the user closed when it is selected again', () => {
  act(() => root.render(<Host compact={false} />))

  act(() => markerFor('ev-b').click())
  act(() => markerFor('ev-b').click())
  expect(hostSelection()).toBeNull()
  expect(highlightedMarkers()).toBe(0)

  clickListRow('ev-b')
  expect(hostSelection()).toBe('ev-b')
  expect(highlightedIs('ev-b')).toBe(true)
})

describe('the drawer rail', () => {
  const t = (minutesAgo: number) => new Date(now - minutesAgo * 60_000).toISOString()
  const mk = (id: string, minutesAgo: number, eventType: TimelineEvent['eventType'] = 'update'): TimelineEvent => ({
    id, timestamp: t(minutesAgo), source: 'informer', kind: 'Deployment', namespace: 'shop', name: 'web', eventType,
  })
  const railRows = () => [...host.querySelectorAll<HTMLButtonElement>('ul[aria-label="Drawer events"] button')]

  function RailHost({ shown }: { shown: TimelineEvent[] }) {
    const [selected, setSelected] = useState<string | null>(null)
    return (
      <>
        <output data-selected={selected ?? ''} />
        <TimelineSwimlanes events={shown} grouping="flat" selectedEventId={selected} onSelectedEventChange={(id) => { reports.push(id); setSelected(id) }} />
      </>
    )
  }

  it('switches cluster members without closing or reshaping the drawer', () => {
    const cluster = [mk('c-1', 30, 'add'), mk('c-2', 30.1), mk('c-3', 30.2, 'delete')]
    act(() => root.render(<RailHost shown={cluster} />))

    act(() => host.querySelector<HTMLButtonElement>('button[aria-label="Open 3 clustered events"]')!.click())
    expect(hostSelection()).toBe('c-3')
    expect(railRows()).toHaveLength(3)

    act(() => railRows().find((b) => b.getAttribute('aria-current') === 'false')!.click())
    const picked = hostSelection()
    expect(picked).not.toBe('c-3')
    expect(railRows()).toHaveLength(3)
    expect(railRows().find((b) => b.getAttribute('aria-current') === 'true')).toBeDefined()
    expect(host.querySelectorAll('[data-selected-event]')).toHaveLength(1)
    expect(consoleError).not.toHaveBeenCalled()
  })

  it('keeps a single event\'s rail when a ±15-min neighbour is picked in it', () => {
    const shown = [mk('origin', 60), { ...mk('nearby', 55), name: 'api' }]
    act(() => root.render(<RailHost shown={shown} />))

    act(() => host.querySelector<HTMLButtonElement>('button[aria-label^="● Modified · 1h"]')!.click())
    expect(hostSelection()).toBe('origin')
    expect(railRows()).toHaveLength(2)

    act(() => railRows()[1].click())
    expect(hostSelection()).toBe('nearby')
    expect(railRows()).toHaveLength(2)
    expect(railRows()[1].getAttribute('aria-current')).toBe('true')
    expect(consoleError).not.toHaveBeenCalled()
  })
})

describe('an open drawer while the view changes', () => {
  const at = (minutesAgo: number) => new Date(now - minutesAgo * 60_000).toISOString()
  const cluster: TimelineEvent[] = [
    { id: 'c-1', timestamp: at(30), source: 'informer', kind: 'Deployment', namespace: 'shop', name: 'web', eventType: 'add' },
    { id: 'c-2', timestamp: at(30.1), source: 'informer', kind: 'Deployment', namespace: 'shop', name: 'web', eventType: 'update' },
    { id: 'c-3', timestamp: at(30.2), source: 'informer', kind: 'Deployment', namespace: 'shop', name: 'web', eventType: 'delete' },
    { id: 'other', timestamp: at(90), source: 'informer', kind: 'Deployment', namespace: 'shop', name: 'api', eventType: 'update' },
  ]
  const wide: TimeWindow = { fromMs: now - 2 * 60 * 60_000, toMs: now }
  const narrow: TimeWindow = { fromMs: now - 31 * 60_000, toMs: now - 29 * 60_000 }
  const away: TimeWindow = { fromMs: now - 3 * 60 * 60_000, toMs: now - 2 * 60 * 60_000 }
  const pin: PinnedLaneRef = { id: 'Deployment/shop/web', kind: 'Deployment', namespace: 'shop', name: 'web' }
  const railRows = () => [...host.querySelectorAll<HTMLButtonElement>('ul[aria-label="Drawer events"] button')]

  function ViewHost({ view, pinned }: { view: TimeWindow; pinned?: PinnedLaneRef[] }) {
    const [selected, setSelected] = useState<string | null>(null)
    return (
      <>
        <output data-selected={selected ?? ''} />
        <TimelineSwimlanes
          events={cluster} grouping="flat" viewWindow={view} onViewWindowChange={() => {}} nowMs={now}
          pinnedLanes={pinned} onTogglePin={() => {}}
          selectedEventId={selected} onSelectedEventChange={(id) => { reports.push(id); setSelected(id) }}
        />
      </>
    )
  }
  const openPill = () => act(() => host.querySelector<HTMLButtonElement>('button[aria-label="Open 3 clustered events"]')!.click())
  const current = () => railRows().findIndex((b) => b.getAttribute('aria-current') === 'true')
  // A single event's rail also lists its ±15-min neighbours, so a drawer that
  // reopened on one member could still show three rows. Selecting the second
  // member and checking it stays second tells the cluster rail apart.
  const openSecondMember = () => {
    openPill()
    act(() => railRows()[1].click())
    expect(current()).toBe(1)
    return hostSelection()
  }

  it('keeps its members when a zoom splits the cluster, and when a pan moves it out of view', () => {
    act(() => root.render(<ViewHost view={wide} />))
    const picked = openSecondMember()

    act(() => root.render(<ViewHost view={narrow} />))
    expect(host.querySelector('button[aria-label="Open 3 clustered events"]')).toBeNull()
    expect(railRows()).toHaveLength(3)
    expect(current()).toBe(1)
    expect(hostSelection()).toBe(picked)

    act(() => root.render(<ViewHost view={away} />))
    expect(railRows()).toHaveLength(3)
    expect(current()).toBe(1)
    expect(hostSelection()).toBe(picked)
    expect(reports).toEqual(['c-3', picked])
    expect(consoleError).not.toHaveBeenCalled()
  })

  it('keeps its members when the lane is pinned', () => {
    act(() => root.render(<ViewHost view={wide} />))
    const picked = openSecondMember()
    act(() => root.render(<ViewHost view={narrow} pinned={[pin]} />))
    expect(railRows()).toHaveLength(3)
    expect(current()).toBe(1)
    expect(hostSelection()).toBe(picked)
    expect(reports).toEqual(['c-3', picked])
  })

  it('without a host callback: opens, switches members, closes, and toggles from the pill', () => {
    act(() => root.render(<TimelineSwimlanes events={cluster} grouping="flat" viewWindow={wide} onViewWindowChange={() => {}} nowMs={now} />))

    openPill()
    expect(railRows()).toHaveLength(3)
    expect(current()).toBe(0)

    act(() => railRows()[2].click())
    expect(railRows()).toHaveLength(3)
    expect(current()).toBe(2)

    act(() => root.render(<TimelineSwimlanes events={cluster} grouping="flat" viewWindow={narrow} onViewWindowChange={() => {}} nowMs={now} />))
    expect(railRows()).toHaveLength(3)
    expect(current()).toBe(2)

    act(() => host.querySelector<HTMLButtonElement>('button[aria-label="Close"]')!.click())
    expect(railRows()).toHaveLength(0)

    act(() => root.render(<TimelineSwimlanes events={cluster} grouping="flat" viewWindow={wide} onViewWindowChange={() => {}} nowMs={now} />))
    openPill()
    expect(railRows()).toHaveLength(3)
    openPill()
    expect(railRows()).toHaveLength(0)
    expect(consoleError).not.toHaveBeenCalled()
  })
})
