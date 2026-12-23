// @vitest-environment jsdom
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import {
  ClusterSwitcher,
  type ClusterSwitcherHandle,
  type ClusterSwitcherItem,
  type ClusterSwitcherProps,
} from './ClusterSwitcher'

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })
let root: Root
let host: HTMLDivElement

const items: ClusterSwitcherItem[] = [
  { id: 'prod', name: 'prod' },
  { id: 'staging', name: 'staging' },
]

beforeEach(() => {
  host = document.createElement('div')
  document.body.appendChild(host)
  root = createRoot(host)
})
afterEach(() => {
  act(() => root.unmount())
  host.remove()
})

function open(
  props: Partial<ClusterSwitcherProps> = {},
  onSelect: (item: ClusterSwitcherItem) => void = vi.fn(),
) {
  const ref = { current: null as ClusterSwitcherHandle | null }
  act(() => root.render(
    <ClusterSwitcher ref={ref} currentId="prod" currentName="prod" items={items} onSelect={onSelect} searchable={false} {...props} />,
  ))
  act(() => ref.current?.open())
}

function row(name: string) {
  return [...host.querySelectorAll<HTMLButtonElement>('button[data-highlighted]')].find(b => b.textContent?.includes(name))!
}

function rows() {
  return [...host.querySelectorAll<HTMLButtonElement>('button[data-highlighted]')]
}

describe('ClusterSwitcher current row', () => {
  it('is inert by default', () => {
    const onSelect = vi.fn()
    open({}, onSelect)
    expect(row('prod').disabled).toBe(true)
    act(() => row('prod').click())
    expect(onSelect).not.toHaveBeenCalled()
  })

  it('can be picked when the host asks for it', () => {
    const onSelect = vi.fn()
    open({ currentSelectable: true }, onSelect)
    expect(row('prod').disabled).toBe(false)
    act(() => row('prod').click())
    expect(onSelect).toHaveBeenCalledWith(expect.objectContaining({ id: 'prod' }))
  })
})

describe('ClusterSwitcher pinned rows', () => {
  const groupedItems: ClusterSwitcherItem[] = [
    { id: 'prod', name: 'prod', group: { key: 'aws', label: 'AWS' } },
    { id: 'staging', name: 'staging', group: { key: 'gcp', label: 'GCP' } },
    { id: 'dev', name: 'dev', group: { key: 'gcp', label: 'GCP' }, pinned: true },
  ]

  it('puts pinned rows in their own first section without repeating them in their group', () => {
    open({ items: groupedItems, onTogglePinned: vi.fn() })
    const order = rows().map(b => b.textContent?.trim())
    expect(order[0]).toContain('dev')
    expect(order[1]).toContain('prod')
    expect(order[2]).toContain('staging')
    expect(order).toHaveLength(3)
    expect(host.textContent).toContain('Pinned')
    expect(host.textContent?.match(/GCP/g)).toHaveLength(1)
  })

  it('labels the Pinned section even when other group headers are off', () => {
    open({ items: groupedItems, onTogglePinned: vi.fn(), showGroupHeaders: false })
    expect(host.textContent).toContain('Pinned')
    expect(host.textContent).not.toContain('AWS')
  })

  it('pins or unpins a row without selecting it or closing the menu', () => {
    const onSelect = vi.fn()
    const onTogglePinned = vi.fn()
    open({ items: groupedItems, onTogglePinned }, onSelect)

    const unpinned = host.querySelector<HTMLButtonElement>('button[aria-label="Pin staging to top"]')!
    expect(unpinned.getAttribute('aria-pressed')).toBe('false')
    act(() => unpinned.click())
    expect(onTogglePinned).toHaveBeenCalledWith(expect.objectContaining({ id: 'staging' }))
    expect(onSelect).not.toHaveBeenCalled()
    expect(row('prod')).toBeTruthy()

    const pinned = host.querySelector<HTMLButtonElement>('button[aria-label="Unpin dev from top"]')!
    expect(pinned.getAttribute('aria-pressed')).toBe('true')
    expect(pinned.querySelector('svg')?.getAttribute('class')).toContain('fill-current')
  })
})
