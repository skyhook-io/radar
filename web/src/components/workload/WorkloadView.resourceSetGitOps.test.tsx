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

it.each([['a Radar that serves it', true], ['an older Radar', false]])('links a ResourceSet to its GitOps page on %s', async (_name, served) => {
  const client = new QueryClient()
  client.setQueryData(['capabilities'], { features: { resourceSetGitOps: served } })
  client.setQueryData(['resource', 'resourcesets', 'shop', 'tenants', 'fluxcd.controlplane.io'], { resource: {
    apiVersion: 'fluxcd.controlplane.io/v1', kind: 'ResourceSet', metadata: { namespace: 'shop', name: 'tenants' }, spec: {}, status: {},
  } })
  const host = document.createElement('div')
  const root = createRoot(host)
  const wasOnline = onlineManager.isOnline()
  onlineManager.setOnline(false)
  try {
    await act(async () => root.render(
      <QueryClientProvider client={client}>
        <MemoryRouter initialEntries={['/workload/resourcesets/shop/tenants?apiGroup=fluxcd.controlplane.io']}>
          <NavCustomizationProvider value={{ embedded: true }}>
            <ConnectionProvider><ToastProvider><DockProvider><KeyboardShortcutProvider>
              <WorkloadView kind="resourcesets" group="fluxcd.controlplane.io" namespace="shop" name="tenants" expanded onBack={() => {}} />
            </KeyboardShortcutProvider></DockProvider></ToastProvider></ConnectionProvider>
          </NavCustomizationProvider>
        </MemoryRouter>
      </QueryClientProvider>,
    ))
    expect(host.textContent?.includes('Open in GitOps')).toBe(served)
  } finally {
    act(() => root.unmount())
    client.clear()
    onlineManager.setOnline(wasOnline)
  }
})
