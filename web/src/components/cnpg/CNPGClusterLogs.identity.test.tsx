// @vitest-environment jsdom
import { act, useEffect } from 'react'
import { createRoot } from 'react-dom/client'
import { MemoryRouter } from 'react-router-dom'
import { expect, it, vi } from 'vitest'
import { CNPGClusterLogs } from './CNPGClusterLogs'

const state = vi.hoisted(() => ({ mounts: 0 }))
vi.mock('@skyhook-io/k8s-ui', async (original) => ({
  ...await original<typeof import('@skyhook-io/k8s-ui')>(),
  WorkloadLogsViewer: () => {
    useEffect(() => { state.mounts++ }, [])
    return <div>viewer</div>
  },
}))
vi.mock('../../api/client', () => ({ fetchJSON: vi.fn(), useCapabilities: () => ({}), useRadarFeature: () => ({ support: 'supported', guard: vi.fn() }) }))
vi.mock('../../hooks/useDesktopDownload', () => ({ useDesktopDownload: () => undefined }))
vi.mock('../../context/ThemeContext', () => ({ useTheme: () => ({ theme: 'light' }) }))
vi.mock('./useCNPGNavigate', () => ({ useCNPGNavigate: () => vi.fn() }))
vi.mock('./useCNPGSidebarWorkspace', () => ({ useCNPGFleet: () => ({ fleet: null }) }))
vi.mock('./CNPGTrends', () => ({ useCNPGIntervalParams: () => null, CNPGIntervalBanner: () => null }))
;(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true

it('starts a fresh viewer for another Cluster, so a Pod picked in the first does not hide the second', async () => {
  const root = createRoot(document.createElement('div'))
  const show = (namespace: string, name: string) => act(async () => root.render(<MemoryRouter><CNPGClusterLogs namespace={namespace} name={name} /></MemoryRouter>))
  await show('db', 'orders')
  await show('db', 'orders')
  expect(state.mounts).toBe(1)
  await show('db', 'payments')
  expect(state.mounts).toBe(2)
  await show('staging', 'payments')
  expect(state.mounts).toBe(3)
  await act(async () => root.unmount())
})
