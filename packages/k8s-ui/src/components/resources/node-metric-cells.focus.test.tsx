// @vitest-environment jsdom
import { act, type ReactNode } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import type { TopNodeMetrics } from '../../types'
import { NodeRequestedCell, NodeUsageCell, readNode, type NodeMetricsState } from './node-metric-cells'

vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)

const node = { name: 'n', cpu: 1e9, cpuAllocatable: 4e9, cpuRequest: 3e9, memory: 0, memoryAllocatable: 0, memoryRequest: 0, podCount: 1 } as TopNodeMetrics
const sums = (certainty: 'exact' | 'lower_bound') => ({ sums: { certainty, podCoverage: { status: 'complete', scope: { type: 'namespaces' }, narrowedBy: ['user_access'], read: { type: 'namespaces' }, gaps: [] } } }) as unknown as NodeMetricsState
const format = (n: number) => `${n / 1e6}m`

let root: Root
let host: HTMLDivElement
beforeEach(() => {
  vi.useFakeTimers()
  host = document.body.appendChild(document.createElement('div'))
  root = createRoot(host)
})
afterEach(() => {
  act(() => root.unmount())
  host.remove()
  vi.useRealTimers()
})

function opensOnFocus(cell: ReactNode, byKeyboard: boolean) {
  act(() => root.render(cell))
  const trigger = host.querySelector<HTMLElement>('[role=note]')!
  const matches = trigger.matches.bind(trigger)
  trigger.matches = ((selector: string) => (selector === ':focus-visible' ? byKeyboard : matches(selector))) as typeof trigger.matches
  act(() => trigger.focus())
  act(() => { vi.advanceTimersByTime(1000) })
  return document.querySelector('[role=tooltip]') !== null
}

const cells: [string, ReactNode][] = [
  ['usage bar', <NodeUsageCell label="CPU" reading={readNode(node, 'cpu', sums('exact'))} format={format} />],
  ['requested', <NodeRequestedCell label="CPU" reading={readNode(node, 'cpu', sums('exact'))} format={format} />],
  ['at least', <NodeRequestedCell label="CPU" reading={readNode(node, 'cpu', sums('lower_bound'))} format={format} />],
  ['unknown', <NodeRequestedCell label="CPU" reading={readNode(undefined, 'cpu', { failure: 'Not loaded.' })} format={format} />],
  ['none in scope', <NodeRequestedCell label="CPU" reading={readNode({ ...node, cpuRequest: 0 }, 'cpu', sums('lower_bound'))} format={format} />],
]

it.each(cells)('%s: the keyboard opens the tooltip', (_, cell) => expect(opensOnFocus(cell, true)).toBe(true))
it.each(cells)('%s: focus from a click does not', (_, cell) => expect(opensOnFocus(cell, false)).toBe(false))
