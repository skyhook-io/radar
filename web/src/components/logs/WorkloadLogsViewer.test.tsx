// @vitest-environment jsdom
import { act, useEffect } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { fetchJSON, createWorkloadLogStream } from '../../api/client'
import { WorkloadLogsViewer } from './WorkloadLogsViewer'

const state = vi.hoisted(() => ({ props: undefined as any, mounts: 0 }))
vi.mock('@skyhook-io/k8s-ui', async (original) => ({
  ...await original<typeof import('@skyhook-io/k8s-ui')>(),
  WorkloadLogsViewer: (props: any) => {
    state.props = props
    useEffect(() => { state.mounts++ }, [])
    return <div>viewer</div>
  },
}))
vi.mock('../../api/client', () => ({
  fetchJSON: vi.fn(async () => ({ pods: [], logs: [] })),
  createWorkloadLogStream: vi.fn(() => ({ close: vi.fn() })),
}))
vi.mock('../../api/loki', async (original) => ({
  ...await original<typeof import('../../api/loki')>(),
  useLokiJobRunsReady: () => false,
}))
vi.mock('./WithStoredLogs', () => ({ StoredLogsAction: () => null }))
vi.mock('../../hooks/useDesktopDownload', () => ({ useDesktopDownload: () => undefined }))
vi.mock('../../context/ThemeContext', () => ({ useTheme: () => ({ theme: 'light' }) }))

;(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true

let host: HTMLDivElement
let root: Root
beforeEach(() => {
  state.props = undefined
  state.mounts = 0
  vi.clearAllMocks()
  host = document.createElement('div')
  root = createRoot(host)
})
afterEach(() => act(() => root.unmount()))

it('omits tailLines on JobSet (snapshotOnly) time-range reads, while keeping line counts and regular workload reads unchanged', async () => {
  await act(async () => root.render(<WorkloadLogsViewer kind="jobsets" namespace="ml" name="train" snapshotOnly role="worker" />))
  await state.props.fetchAll({ container: 'app', tailLines: 1000, sinceSeconds: 300 })
  expect(fetchJSON).toHaveBeenLastCalledWith('/jobsets/ml/train/logs?container=app&role=worker&sinceSeconds=300', { signal: undefined })
  await state.props.fetchAll({ container: 'app', tailLines: 500 })
  expect(fetchJSON).toHaveBeenLastCalledWith('/jobsets/ml/train/logs?container=app&role=worker&tailLines=500', { signal: undefined })
  expect(state.props.createStream).toBeUndefined()

  await act(async () => root.render(<WorkloadLogsViewer kind="deployments" namespace="default" name="web" />))
  await state.props.fetchAll({ container: 'app', tailLines: 1000, sinceSeconds: 300 })
  expect(fetchJSON).toHaveBeenLastCalledWith('/workloads/deployments/default/web/logs?container=app&tailLines=1000&sinceSeconds=300', { signal: undefined })
  state.props.createStream({ container: 'app', tailLines: 1000, sinceSeconds: 300 })
  expect(createWorkloadLogStream).toHaveBeenLastCalledWith('deployments', 'default', 'web', { container: 'app', tailLines: 1000, sinceSeconds: 300 })
})

it('remounts the shared viewer when kind, namespace, name or role changes', async () => {
  await act(async () => root.render(<WorkloadLogsViewer kind="deployments" namespace="ns1" name="app" />))
  expect(state.mounts).toBe(1)
  await act(async () => root.render(<WorkloadLogsViewer kind="statefulsets" namespace="ns1" name="app" />))
  expect(state.mounts).toBe(2)
  await act(async () => root.render(<WorkloadLogsViewer kind="statefulsets" namespace="ns2" name="app" />))
  expect(state.mounts).toBe(3)
  await act(async () => root.render(<WorkloadLogsViewer kind="statefulsets" namespace="ns2" name="other" />))
  expect(state.mounts).toBe(4)
  await act(async () => root.render(<WorkloadLogsViewer kind="statefulsets" namespace="ns2" name="other" role="worker" />))
  expect(state.mounts).toBe(5)
})
