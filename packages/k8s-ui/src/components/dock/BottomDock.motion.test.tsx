// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { expect, it } from 'vitest'
import { BottomDock } from './BottomDock'
import { DockProvider, useDock, useDockInsetTransition, type DockContextValue } from './DockContext'
Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })

it('appears at full height, and eases only together with what makes room for it', async () => {
  let dock!: DockContextValue
  let inset = ''
  function Host() { dock = useDock(); inset = useDockInsetTransition('bottom'); return null }
  const host = document.createElement('div'); document.body.appendChild(host); const root = createRoot(host)
  await act(async () => root.render(<DockProvider><Host /><BottomDock renderTabContent={() => null} /></DockProvider>))
  const transition = () => [...host.querySelectorAll<HTMLElement>('div')].find(el => el.style.transition.includes('left'))!.style.transition
  try {
    act(() => { dock.addTab({ type: 'logs', title: 'web' }) })
    expect(transition()).not.toContain('height')
    expect(inset).toBe('bottom 0ms')
    await act(async () => { await new Promise(resolve => setTimeout(resolve, 60)) })
    expect(transition()).toContain('height 150ms')
    expect(inset).toContain('bottom 150ms')
  } finally { await act(async () => root.unmount()); host.remove() }
})
