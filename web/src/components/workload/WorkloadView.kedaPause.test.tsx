// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { MemoryRouter } from 'react-router-dom'
import { onlineManager, QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { DockProvider, ToastProvider } from '@skyhook-io/k8s-ui'
import { expect, it } from 'vitest'
import { ConnectionProvider } from '../../context/ConnectionContext'
import { KeyboardShortcutProvider } from '../../hooks/useKeyboardShortcuts'
import { NavCustomizationProvider } from '../../context/NavCustomization'
import { WorkloadView } from './WorkloadView'

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })

it.each([
  ['a paused ScaledJob', 'True', true],
  ['a running ScaledJob', 'False', false],
])('explains the pause on the full page of %s', async (_name, paused, shown) => {
  const client = new QueryClient()
  client.setQueryData(['resource', 'scaledjobs', 'shop', 'worker', 'keda.sh'], { resource: {
    apiVersion: 'keda.sh/v1alpha1',
    kind: 'ScaledJob',
    metadata: { namespace: 'shop', name: 'worker', annotations: { 'autoscaling.keda.sh/paused': paused } },
    spec: { jobTargetRef: { template: { spec: { containers: [{ name: 'work', image: 'busybox' }] } } } },
    status: { conditions: [{ type: 'Ready', status: 'True' }, { type: 'Paused', status: paused }] },
  } })
  const host = document.createElement('div')
  const root = createRoot(host)
  const wasOnline = onlineManager.isOnline()
  onlineManager.setOnline(false)
  try {
    await act(async () => root.render(
      <QueryClientProvider client={client}>
        <MemoryRouter initialEntries={['/workload/scaledjobs/shop/worker?apiGroup=keda.sh']}>
          <NavCustomizationProvider value={{ embedded: true }}>
            <ConnectionProvider><ToastProvider><DockProvider><KeyboardShortcutProvider>
              <WorkloadView kind="scaledjobs" group="keda.sh" namespace="shop" name="worker" expanded onBack={() => {}} />
            </KeyboardShortcutProvider></DockProvider></ToastProvider></ConnectionProvider>
          </NavCustomizationProvider>
        </MemoryRouter>
      </QueryClientProvider>,
    ))
    expect(host.textContent).toContain('Trigger & job definition')
    expect(host.textContent?.includes('KEDA starts no new Jobs')).toBe(shown)
  } finally {
    act(() => root.unmount())
    client.clear()
    onlineManager.setOnline(wasOnline)
  }
})
