// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { expect, it } from 'vitest'
import { DockProvider, useDock, useDockInsetTransition, useDockReservedHeight, useOpenTerminal, type DockContextValue } from './DockContext'
Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })

it('reuses normal terminals and separates explicit executables and cluster identities', async () => {
  let dock!: DockContextValue
  let open!: ReturnType<typeof useOpenTerminal>
  function Host() { dock = useDock(); open = useOpenTerminal(); return null }
  const host = document.createElement('div'); document.body.appendChild(host); const root = createRoot(host)
  await act(async () => root.render(<DockProvider><Host /></DockProvider>))
  const base = { namespace: 'app', podName: 'worker', containerName: 'app', containers: ['app'], orgId: 'org', clusterId: 'first' }
  try {
    await act(async () => open(base)); await act(async () => open(base))
    expect(dock.tabs).toHaveLength(1); expect(dock.tabs[0].title).toBe('worker/app')
    await act(async () => open({ ...base, shell: 'psql', title: 'Database', sessionNote: 'Primary' }))
    expect(dock.tabs).toHaveLength(2)
    expect(dock.tabs[1]).toMatchObject({ shell: 'psql', title: 'Database', sessionNote: 'Primary' })
    const commandId = dock.tabs[1].id
    await act(async () => open({ ...base, shell: 'psql', title: 'Database standby', sessionNote: 'Standby' }))
    expect(dock.tabs).toHaveLength(2)
    expect(dock.tabs[1]).toMatchObject({ id: commandId, title: 'Database standby', sessionNote: 'Standby' })
    const defaultId = dock.tabs[0].id
    await act(async () => dock.setTabTitle(defaultId, 'My shell'))
    await act(async () => open(base))
    expect(dock.tabs[0].title).toBe('My shell')
    await act(async () => open({ ...base, clusterId: 'second', shell: 'psql' })); expect(dock.tabs).toHaveLength(3)
    await act(async () => open({ ...base, orgId: 'other' })); expect(dock.tabs).toHaveLength(4)
    const debug = { podUID: 'pod-1', image: 'busybox', connectionId: 'conn-1', apiBase: '/api' }
    await act(async () => open({ ...base, debugSession: debug }))
    await act(async () => open({ ...base, debugSession: { ...debug } }))
    expect(dock.tabs).toHaveLength(5)
    for (const delta of [{ podUID: 'replacement' }, { connectionId: 'conn-2' }, { apiBase: '/other' }]) {
      await act(async () => open({ ...base, debugSession: { ...debug, ...delta } }))
    }
    expect(dock.tabs).toHaveLength(8)
    await act(async () => open({ ...base, podUID: 'original' }))
    await act(async () => open({ ...base, podUID: 'original' }))
    await act(async () => open({ ...base, podUID: 'replacement' }))
    expect(dock.tabs.slice(8).map(t => t.podUID)).toEqual(['original', 'replacement'])
  } finally { await act(async () => root.unmount()); host.remove() }
})

it('opens a fresh Pod terminal once the connection its tab was opened on has changed', async () => {
  let dock!: DockContextValue
  let open!: ReturnType<typeof useOpenTerminal>
  let current = 'conn-1'
  function Host() { dock = useDock(); open = useOpenTerminal(); return null }
  const host = document.createElement('div'); document.body.appendChild(host); const root = createRoot(host)
  await act(async () => root.render(<DockProvider connectionId={() => current}><Host /></DockProvider>))
  const pod = { namespace: 'app', podName: 'worker', podUID: 'uid-1', containerName: 'app', containers: ['app'] }
  try {
    await act(async () => open(pod)); await act(async () => open(pod))
    expect(dock.tabs).toHaveLength(1); expect(dock.tabs[0].connectionId).toBe('conn-1')
    current = 'conn-2'
    await act(async () => open(pod))
    expect(dock.tabs).toHaveLength(2); expect(dock.tabs[1].connectionId).toBe('conn-2')
    expect(dock.activeTabId).toBe(dock.tabs[1].id)
  } finally { await act(async () => root.unmount()); host.remove() }
})

it('reserves room only while the dock is on screen, and moves it on the dock\'s clock', async () => {
  let dock!: DockContextValue
  let inset = 0
  let transition = ''
  function Host() { dock = useDock(); inset = useDockReservedHeight(); transition = useDockInsetTransition('bottom'); return null }
  const host = document.createElement('div'); document.body.appendChild(host); const root = createRoot(host)
  await act(async () => root.render(<DockProvider><Host /></DockProvider>))
  try {
    await act(async () => { dock.addTab({ type: 'logs', title: 'web' }) })
    expect(inset).toBe(0)
    await act(async () => dock.setMounted(true))
    expect(inset).toBe(dock.height)
    expect(transition).toBe('bottom 0ms')
    await act(async () => { await new Promise(resolve => setTimeout(resolve, 60)) })
    expect(transition).toMatch(/^bottom 150ms/)
    await act(async () => dock.setResizing(true))
    expect(transition).toBe('bottom 0ms')
    await act(async () => dock.setResizing(false))
    await act(async () => dock.closeAll())
    expect(inset).toBe(0)
    expect(transition).toBe('bottom 0ms')
  } finally { await act(async () => root.unmount()); host.remove() }
})
