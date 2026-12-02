// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { MemoryRouter } from 'react-router-dom'
import { onlineManager, QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { DockProvider, ToastProvider } from '@skyhook-io/k8s-ui'
import { expect, it, vi } from 'vitest'
import { getApiBase } from '../../api/config'
import { ConnectionProvider } from '../../context/ConnectionContext'
import { KeyboardShortcutProvider } from '../../hooks/useKeyboardShortcuts'
import { NavCustomizationProvider } from '../../context/NavCustomization'
import { WorkloadView } from './WorkloadView'

vi.mock('../logs/LogsViewer', () => ({ LogsViewer: () => <div>Pod logs</div> }))

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })

const pool = {
  apiVersion: 'ate.dev/v1alpha1',
  kind: 'WorkerPool',
  metadata: { namespace: 'agents', name: 'pool' },
}
const pod = {
  apiVersion: 'v1',
  kind: 'Pod',
  metadata: { namespace: 'agents', name: 'worker', labels: { 'ate.dev/worker-pool': 'pool' } },
  spec: { containers: [{ name: 'worker' }] },
  status: { phase: 'Succeeded' },
}

it.each([false, true])('renders worker resources for a Radar advertising substrateWorkspace=%s', async (workspace) => {
  const client = new QueryClient()
  client.setQueryData(['capabilities'], { features: {
    substrateHealthMetrics: true,
    ...(workspace ? { substrateWorkspace: true } : {}),
  } })
  client.setQueryData(['prometheus-status'], { connected: true })
  client.setQueryData(['substrate-health', getApiBase(), undefined, 'workerpool', 'agents', 'pool', '1h'], {
    status: 'available', verdict: { state: 'freeActorSlots', facts: [] }, charts: [],
  })
  client.setQueryData(['resource', 'workerpools', 'agents', 'pool', 'ate.dev'], { resource: pool })
  client.setQueryData(['resource', 'pods', 'agents', 'worker', undefined], {
    resource: pod,
    relationships: { pods: [{ kind: 'Pod', namespace: 'agents', name: 'worker' }] },
  })
  const host = document.createElement('div')
  const root = createRoot(host)
  const wasOnline = onlineManager.isOnline()
  onlineManager.setOnline(false)

  async function render(kind: 'workerpools' | 'pods', tab: 'detail' | 'metrics' | 'logs') {
    const group = kind === 'workerpools' ? 'ate.dev' : undefined
    const name = kind === 'workerpools' ? 'pool' : 'worker'
    const path = `/workload/${kind}/agents/${name}${tab === 'detail' ? '' : `?tab=${tab}`}`
    await act(async () => root.render(
      <QueryClientProvider client={client}>
        <MemoryRouter key={path} initialEntries={[path]}>
          <NavCustomizationProvider value={{ embedded: true }}>
            <ConnectionProvider><ToastProvider><DockProvider><KeyboardShortcutProvider>
              <WorkloadView kind={kind} group={group} namespace="agents" name={name} expanded onBack={() => {}} />
            </KeyboardShortcutProvider></DockProvider></ToastProvider></ConnectionProvider>
          </NavCustomizationProvider>
        </MemoryRouter>
      </QueryClientProvider>,
    ))
  }

  try {
    await render('workerpools', 'detail')
    expect(Boolean(host.querySelector('[aria-label="Agent Substrate capacity"]'))).toBe(!workspace)
    expect(host.textContent?.includes('Placement capacity')).toBe(workspace)

    await render('pods', 'detail')
    expect(host.textContent?.includes('Pod logs, metrics and restarts cover the shared worker process.')).toBe(workspace)
    expect(host.textContent?.includes('Substrate places actors on this Pod in turn')).toBe(!workspace)

    for (const tab of ['metrics', 'logs'] as const) {
      await render('pods', tab)
      expect(host.querySelector('[role="tab"][aria-selected="true"]')?.textContent?.toLowerCase()).toBe(tab)
      expect(host.textContent?.includes(`These ${tab} cover the shared worker Pod`)).toBe(workspace)
      expect(host.textContent?.includes('View assigned actors')).toBe(workspace)
    }
  } finally {
    act(() => root.unmount())
    client.clear()
    onlineManager.setOnline(wasOnline)
  }
})
