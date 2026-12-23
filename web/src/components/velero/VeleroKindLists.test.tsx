// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { afterEach, expect, it, vi } from 'vitest'
import { workspace } from './velero.fixtures'
import { VeleroBackupsKindList, VeleroRestoresKindList, VeleroSchedulesKindList } from './VeleroKindLists'

const LISTS = { Backup: VeleroBackupsKindList, Restore: VeleroRestoresKindList, Schedule: VeleroSchedulesKindList }

const state = vi.hoisted(() => ({ namespaces: [] as string[] }))
vi.mock('../../api/velero', () => ({
  useVeleroWorkspace: () => ({
    data: workspace({
      installations: state.namespaces.map(namespace => ({ namespace, server: { source: 'unread' }, defaultSource: 'unknown' })),
    }),
  }),
  useVeleroRuns: () => ({ data: { runs: [], total: 0, coverage: { state: 'full' } } }),
}))
vi.mock('../../context/ConnectionContext', () => ({ useConnection: () => ({ connection: { context: 'test' } }) }))

afterEach(() => vi.unstubAllGlobals())

it.each<{ kind: keyof typeof LISTS; namespaces: string[]; pick?: string; target?: string }>([
  { kind: 'Backup', namespaces: ['velero'], target: 'velero' },
  { kind: 'Restore', namespaces: ['velero', 'kommander'], pick: 'kommander', target: 'kommander' },
  { kind: 'Backup', namespaces: ['velero', 'kommander'], target: undefined },
  { kind: 'Restore', namespaces: [], target: undefined },
  { kind: 'Schedule', namespaces: ['velero'], target: 'velero' },
  { kind: 'Schedule', namespaces: ['velero', 'kommander'], pick: 'kommander', target: 'kommander' },
])('asks to create a $kind in $target for $namespaces (selection $pick)', ({ kind, namespaces, pick, target }) => {
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
  state.namespaces = namespaces
  const host = document.createElement('div')
  const root = createRoot(host)
  const List = LISTS[kind]
  const create = vi.fn()
  const click = (label: string) => {
    const button = [...host.querySelectorAll('button')].find(b => b.textContent?.trim() === label)
    if (!button) throw new Error(`No button for ${label}`)
    act(() => button.click())
  }
  try {
    act(() => root.render(<List namespaces={['application']} inspected={null} onClearNamespaces={() => {}} onInspect={() => {}} onCreate={create} />))
    if (pick) click(pick)
    click(`Create ${kind.toLowerCase()}`)
    expect(create).toHaveBeenCalledExactlyOnceWith(expect.objectContaining({ kind, group: 'velero.io' }), target)
  } finally {
    act(() => root.unmount())
  }
})
