// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { onlineManager, QueryClient } from '@tanstack/react-query'
import { expect, it, vi } from 'vitest'
import { RadarApp } from './RadarApp'

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })

it('opens the requested Settings pane from an embedded view', async () => {
  const client = new QueryClient()
  const host = document.createElement('div')
  const root = createRoot(host)
  const wasOnline = onlineManager.isOnline()
  onlineManager.setOnline(false)
  vi.stubGlobal('matchMedia', () => ({ matches: false, addEventListener() {}, removeEventListener() {} }))
  vi.stubGlobal('EventSource', class extends EventTarget { close() {} })
  vi.stubGlobal('fetch', vi.fn(async () => Response.json({ file: {}, effective: {}, configManagement: 'cloud' })))
  try {
    await act(async () => root.render(<RadarApp router="memory" navSlots={{ embedded: true }} queryClient={client} />))
    for (const [section, label] of [['prometheus', 'Metrics'], ['argocd', 'Argo CD'], ['ai', 'AI investigations']]) {
      await act(async () => {
        window.dispatchEvent(new CustomEvent('radar:open-settings', { detail: { section } }))
      })
      expect([...document.querySelectorAll('[role="tab"][aria-selected="true"]')].map((tab) => tab.textContent)).toContain(label)
    }
  } finally {
    act(() => root.unmount())
    client.clear()
    onlineManager.setOnline(wasOnline)
    vi.unstubAllGlobals()
  }
})
