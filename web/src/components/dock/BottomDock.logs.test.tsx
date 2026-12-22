// @vitest-environment jsdom
import { act, useEffect } from 'react'
import { createRoot } from 'react-dom/client'
import { expect, it, vi } from 'vitest'
import { DockProvider, useOpenLogs, useOpenWorkloadLogs } from '@skyhook-io/k8s-ui'
import { BottomDock } from './BottomDock'

const state = vi.hoisted(() => ({ links: undefined as { logs: string } | undefined, asked: [] as string[], viewerMounts: 0 }))
vi.mock('../workload/useOpenObserveLinks', () => ({
  useOpenObserveLinks: ({ kind, namespace, name }: { kind: string; namespace: string; name: string }) => {
    state.asked.push(`${kind}/${namespace}/${name}`)
    return { links: state.links, isLoading: false }
  },
}))
function Viewer() {
  useEffect(() => { state.viewerMounts++ }, [])
  return <div data-viewer />
}
vi.mock('./WorkloadLogsTab', () => ({ WorkloadLogsTab: () => <Viewer /> }))
vi.mock('./LogsTab', () => ({ LogsTab: () => <Viewer /> }))
vi.mock('./TerminalTab', () => ({ TerminalTab: () => null }))
vi.mock('./NodeTerminalTab', () => ({ NodeTerminalTab: () => null }))
vi.mock('./LocalTerminalTab', () => ({ LocalTerminalTab: () => null }))
vi.mock('./TrafficFlowListTab', () => ({ TrafficFlowListTab: () => null }))

it.each([
  ['workload', 'deployments/shop/cart'],
  ['pod', 'pods/shop/cart-0'],
])('links %s logs to OpenObserve without remounting the viewer', async (which, target) => {
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
  Object.assign(state, { links: undefined, asked: [], viewerMounts: 0 })
  function Open() {
    const openWorkloadLogs = useOpenWorkloadLogs()
    const openLogs = useOpenLogs()
    return (
      <button onClick={() => which === 'workload'
        ? openWorkloadLogs({ namespace: 'shop', workloadKind: 'deployments', workloadName: 'cart' })
        : openLogs({ namespace: 'shop', podName: 'cart-0', containers: ['app'] })}
      />
    )
  }
  const element = document.createElement('div')
  document.body.appendChild(element)
  const root = createRoot(element)
  const render = () => act(async () => root.render(<DockProvider><Open /><BottomDock viewNamespaces={[]} /></DockProvider>))
  await render()
  await act(async () => element.querySelector('button')!.click())
  expect(element.querySelector('[data-viewer]')).not.toBeNull()
  expect(element.querySelector('a')).toBeNull()

  state.links = { logs: 'https://oo.example/web/logs?x=1' }
  await render()
  expect(element.querySelector('a')?.href).toBe('https://oo.example/web/logs?x=1')
  expect(new Set(state.asked)).toEqual(new Set([target]))
  expect(state.viewerMounts).toBe(1)
  await act(async () => root.unmount())
  element.remove()
})
